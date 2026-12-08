package biz

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
)

type ProjectServiceParams struct {
	fx.In

	CacheConfig xcache.Config
	Ent         *ent.Client
}

type ProjectService struct {
	*AbstractService

	ProjectCache        xcache.Cache[xcache.Entry[ent.Project]]
	projectSnapshot     *live.Cache[map[int]*ent.Project]
	projectNotifier     watcher.Notifier[live.CacheEvent[struct{}]]
	permissionValidator *PermissionValidator
	cacheConfig         xcache.Config
	projectActive       atomic.Bool
	authRefresh         func(context.Context)
}

func NewProjectService(params ProjectServiceParams) *ProjectService {
	s := &ProjectService{AbstractService: &AbstractService{db: params.Ent}, ProjectCache: xcache.NewFromConfigWithDomain[xcache.Entry[ent.Project]](params.CacheConfig, "project"), permissionValidator: NewPermissionValidator(), cacheConfig: params.CacheConfig}
	return s
}

func (s *ProjectService) Start(ctx context.Context) error {
	if s.projectSnapshot != nil {
		return nil
	}
	watcherMode := s.cacheConfig.Mode
	if watcherMode == "" {
		watcherMode = xcache.ModeMemory
	} else if watcherMode == xcache.ModeTwoLevel {
		watcherMode = watcher.ModeRedis
	}
	notifier, err := watcher.NewWatcherFromConfig[live.CacheEvent[struct{}]](watcher.Config{Mode: watcherMode, Redis: s.cacheConfig.Redis}, watcher.WatcherFromConfigOptions{RedisChannel: s.cacheConfig.WatcherChannel("projects"), Buffer: 32})
	if err != nil {
		return fmt.Errorf("project watcher init failed: %w", err)
	}
	s.projectNotifier = notifier
	s.projectSnapshot = live.NewCache(live.Options[map[int]*ent.Project]{Name: "axonhub:projects", InitialValue: map[int]*ent.Project{}, RefreshInterval: 15 * time.Second, RefreshTimeout: 5 * time.Second, RefreshFunc: s.refreshProjectSnapshot, Watcher: notifier})
	if err := s.projectSnapshot.Load(ctx, true); err != nil {
		s.projectSnapshot.Stop()
		s.projectSnapshot = nil
		return fmt.Errorf("project cache initial load failed: %w", err)
	}
	s.projectActive.Store(true)
	return nil
}

func (s *ProjectService) Stop() {
	s.projectActive.Store(false)
	if s.projectSnapshot != nil {
		s.projectSnapshot.Stop()
	}
}

func (s *ProjectService) refreshProjectSnapshot(ctx context.Context, _ map[int]*ent.Project, lastUpdate time.Time) (map[int]*ent.Project, time.Time, bool, error) {
	projects, err := authz.RunWithSystemBypass(ctx, "project-cache-refresh", func(bypassCtx context.Context) ([]*ent.Project, error) {
		return s.entFromContext(bypassCtx).Project.Query().All(bypassCtx)
	})
	if err != nil {
		return nil, lastUpdate, false, err
	}
	snapshot := make(map[int]*ent.Project, len(projects))
	var newest time.Time
	for _, p := range projects {
		snapshot[p.ID] = p
		if p.UpdatedAt.After(newest) {
			newest = p.UpdatedAt
		}
	}
	return snapshot, newest, true, nil
}

func (s *ProjectService) refreshProjectSnapshotNow(ctx context.Context) {
	if s.projectSnapshot == nil || !s.projectActive.Load() {
		return
	}
	s.afterCommit(ctx, s.reloadProjectSnapshotAfterCommit)
}

func (s *ProjectService) reloadProjectSnapshotAfterCommit() {
	ctx := context.Background()
	if s.projectSnapshot == nil || !s.projectActive.Load() {
		return
	}
	if err := s.projectSnapshot.Load(ctx, true); err != nil {
		log.Warn(ctx, "failed to refresh project snapshot after mutation", zap.Error(err))
		return
	}
	if err := s.projectNotifier.Notify(ctx, live.NewForceRefreshEvent[struct{}]()); err != nil {
		log.Warn(ctx, "failed to notify project cache refresh", zap.Error(err))
	}
	if s.authRefresh != nil {
		s.authRefresh(ctx)
	}
}

// CreateProject creates a new project with owner role and assigns the creator as owner.
// It also creates three default project-level roles: admin, developer, and viewer.
func (s *ProjectService) CreateProject(ctx context.Context, input ent.CreateProjectInput) (*ent.Project, error) {
	currentUser, ok := contexts.GetUser(ctx)
	if !ok || currentUser == nil {
		return nil, fmt.Errorf("user not found in context")
	}

	client := s.entFromContext(ctx)

	// Check for duplicate project name
	exists, err := client.Project.Query().
		Where(project.NameEQ(input.Name)).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to check project name uniqueness: %w", err)
	}

	if exists {
		return nil, xerrors.DuplicateNameError("project", input.Name)
	}

	// Create the project
	createProject := client.Project.Create().
		SetName(input.Name)

	if input.Description != nil {
		createProject.SetDescription(*input.Description)
	}

	proj, err := createProject.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create project: %w", err)
	}

	// Create three default project-level roles
	// Admin role - full permissions
	adminScopes := []string{
		string(scopes.ScopeReadUsers),
		string(scopes.ScopeWriteUsers),
		string(scopes.ScopeReadRoles),
		string(scopes.ScopeWriteRoles),
		string(scopes.ScopeReadAPIKeys),
		string(scopes.ScopeWriteAPIKeys),
		string(scopes.ScopeReadRequests),
		string(scopes.ScopeWriteRequests),
	}

	_, err = client.Role.Create().
		SetName("Admin").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(adminScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create admin role: %w", err)
	}

	// Developer role - read/write channels, read users, read requests
	developerScopes := []string{
		string(scopes.ScopeReadUsers),
		string(scopes.ScopeReadAPIKeys),
		string(scopes.ScopeWriteAPIKeys),
		string(scopes.ScopeReadRequests),
	}

	_, err = client.Role.Create().
		SetName("Developer").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(developerScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create developer role: %w", err)
	}

	// Viewer role - read-only permissions
	viewerScopes := []string{
		string(scopes.ScopeReadUsers),
		string(scopes.ScopeReadRequests),
	}

	_, err = client.Role.Create().
		SetName("Viewer").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(viewerScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create viewer role: %w", err)
	}

	// Assign the creator as project owner
	_, err = client.UserProject.Create().
		SetUserID(currentUser.ID).
		SetProjectID(proj.ID).
		SetIsOwner(true).
		SetScopes([]string{}).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to assign user to project: %w", err)
	}

	s.refreshProjectSnapshotNow(ctx)
	return proj, nil
}

// UpdateProject updates an existing project.
func (s *ProjectService) UpdateProject(ctx context.Context, id int, input ent.UpdateProjectInput) (*ent.Project, error) {
	client := s.entFromContext(ctx)

	mut := client.Project.UpdateOneID(id)
	mut.SetNillableName(input.Name)
	mut.SetNillableDescription(input.Description)

	if input.ClearUsers {
		mut.ClearUsers()
	}

	if input.AddUserIDs != nil {
		mut.AddUserIDs(input.AddUserIDs...)
	}

	if input.RemoveUserIDs != nil {
		mut.RemoveUserIDs(input.RemoveUserIDs...)
	}

	project, err := mut.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project: %w", err)
	}

	// Invalidate cache
	s.invalidateProjectCache(ctx, id)

	return project, nil
}

func (s *ProjectService) GetProjectByID(ctx context.Context, id int) (*ent.Project, error) {
	if s.projectSnapshot != nil && s.projectActive.Load() && ent.TxFromContext(ctx) == nil {
		if proj := s.projectSnapshot.GetData()[id]; proj != nil {
			return proj, nil
		}
		return nil, fmt.Errorf("failed to get project: %w (id: %d)", ErrProjectNotFound, id)
	}
	cacheKey := buildProjectCacheKey(id)
	if entry, err := s.ProjectCache.Get(ctx, cacheKey); err == nil && !entry.IsExpired() && !entry.IsEmpty && entry.Value.ID != 0 {
		return &entry.Value, nil
	}
	proj, err := s.entFromContext(ctx).Project.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get project: %w", err)
	}
	entry := xcache.NewEntry(*proj, 0)
	if err := s.ProjectCache.Set(ctx, cacheKey, *entry); err != nil {
		log.Warn(ctx, "failed to cache project", zap.Error(err))
	}
	return proj, nil
}

// UpdateProjectProfiles updates the profiles of a project.
func (s *ProjectService) UpdateProjectProfiles(ctx context.Context, id int, profiles objects.ProjectProfiles) (*ent.Project, error) {
	normalized, err := validateAndNormalizeProjectProfiles(profiles)
	if err != nil {
		return nil, err
	}

	client := s.entFromContext(ctx)

	proj, err := client.Project.UpdateOneID(id).
		SetProfiles(normalized).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project profiles: %w", err)
	}

	// Invalidate cache
	s.invalidateProjectCache(ctx, id)

	return proj, nil
}

// ValidateProjectProfiles validates that profile names are unique, the active profile exists,
// and profile filters and per-model quotas are valid.
func ValidateProjectProfiles(profiles objects.ProjectProfiles) error {
	_, err := validateAndNormalizeProjectProfiles(profiles)
	return err
}

func validateAndNormalizeProjectProfiles(profiles objects.ProjectProfiles) (*objects.ProjectProfiles, error) {
	normalized := profiles.Clone()
	if normalized == nil {
		normalized = &objects.ProjectProfiles{}
	}

	// Validate that profile names are unique (case-insensitive)
	seen := make(map[string]bool)

	for i := range normalized.Profiles {
		profile := &normalized.Profiles[i]
		nameLower := strings.ToLower(strings.TrimSpace(profile.Name))
		if nameLower == "" {
			return nil, fmt.Errorf("profile name cannot be empty")
		}

		if seen[nameLower] {
			return nil, fmt.Errorf("duplicate profile name: %s", profile.Name)
		}

		seen[nameLower] = true

		if !profile.ChannelTagsMatchMode.IsValid() {
			return nil, fmt.Errorf("profile '%s' channelTagsMatchMode is invalid", profile.Name)
		}

		normalizedQuotas, err := normalizeAndValidateModelQuotas(profile.Name, profile.ModelQuotas, false)
		if err != nil {
			return nil, err
		}
		profile.ModelQuotas = normalizedQuotas
	}

	// Validate that active profile exists in the profiles list (if set)
	if normalized.ActiveProfile != "" {
		found := false

		for _, profile := range normalized.Profiles {
			if profile.Name == normalized.ActiveProfile {
				found = true

				break
			}
		}

		if !found {
			return nil, fmt.Errorf("active profile '%s' does not exist in the profiles list", normalized.ActiveProfile)
		}
	}

	return normalized, nil
}

// UpdateProjectStatus updates the status of a project.
func (s *ProjectService) UpdateProjectStatus(ctx context.Context, id int, status project.Status) (*ent.Project, error) {
	client := s.entFromContext(ctx)

	proj, err := client.Project.UpdateOneID(id).
		SetStatus(status).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project status: %w", err)
	}

	// Invalidate cache
	s.invalidateProjectCache(ctx, id)

	return proj, nil
}

func buildProjectCacheKey(id int) string {
	return fmt.Sprintf("project:%d", id)
}

// invalidateProjectCache removes a project from cache.
func (s *ProjectService) invalidateProjectCache(ctx context.Context, id int) {
	key := buildProjectCacheKey(id)
	s.afterCommit(ctx, func() {
		_ = s.ProjectCache.Delete(context.Background(), key)
		s.refreshProjectSnapshotNow(context.Background())
	})
}

// DeleteProject soft deletes a project and handles all related data.
// This method performs the following operations:
// 1. Validates permissions
// 2. Deletes UserProject relationships
// 3. Deletes project-level roles
// 4. Deletes project API keys
// 5. Soft deletes the project
// 6. Invalidates project cache.
func (s *ProjectService) DeleteProject(ctx context.Context, id int) error {
	// Validate permissions before deleting
	if err := s.permissionValidator.CanDeleteProject(ctx, id); err != nil {
		return fmt.Errorf("permission denied: %w", err)
	}

	err := s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)

		// Get project to verify it exists
		proj, err := client.Project.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to get project: %w", err)
		}

		// 1. Delete UserProject relationships
		_, err = client.UserProject.Delete().
			Where(userproject.ProjectIDEQ(id)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project users: %w", err)
		}

		// 2. Delete project-level roles
		_, err = client.Role.Delete().
			Where(role.ProjectIDEQ(proj.ID)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project roles: %w", err)
		}

		// 3. Delete project API keys
		_, err = client.APIKey.Delete().
			Where(apikey.ProjectIDEQ(proj.ID)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project API keys: %w", err)
		}

		// 4. Soft delete the project
		err = client.Project.DeleteOneID(id).Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project: %w", err)
		}

		return nil
	})
	if err != nil {
		return err
	}
	s.invalidateProjectCache(ctx, id)
	return nil
}
