package biz

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"entgo.io/ent/dialect"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
)

type authMembershipKey struct{ userID, projectID int }

type authAuthorizationSnapshot struct {
	keys          map[string]*ent.APIKey
	users         map[int]*ent.User
	members       map[authMembershipKey]struct{}
	portalEnabled bool
}

type authSnapshotSyncer struct {
	primary     *ent.Client
	cacheConfig xcache.Config
	notifier    watcher.Notifier[live.CacheEvent[struct{}]]
	watchStop   func()
	active      atomic.Bool
	value       atomic.Pointer[authAuthorizationSnapshot]
	mu          sync.Mutex
	reloadGate  sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
}

func (s *authSnapshotSyncer) Active() bool { return s != nil && s.active.Load() }

func (s *authSnapshotSyncer) Start(ctx context.Context) error {
	if s == nil || s.primary == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active.Load() {
		return nil
	}
	mode := s.cacheConfig.Mode
	if mode == "" {
		mode = xcache.ModeMemory
	} else if mode == xcache.ModeTwoLevel {
		mode = watcher.ModeRedis
	}
	notifier, err := watcher.NewWatcherFromConfig[live.CacheEvent[struct{}]](watcher.Config{Mode: mode, Redis: s.cacheConfig.Redis}, watcher.WatcherFromConfigOptions{RedisChannel: s.cacheConfig.WatcherChannel("authorization"), Buffer: 32})
	if err != nil {
		return fmt.Errorf("authorization snapshot watcher init: %w", err)
	}
	watchCh, watchStop := notifier.Watch()
	initialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = s.reload(initialCtx)
	cancel()
	if err != nil {
		watchStop()
		return fmt.Errorf("initial auth snapshot load: %w", err)
	}
	s.notifier, s.watchStop = notifier, watchStop
	s.active.Store(true)
	bg, stop := context.WithCancel(context.Background())
	s.cancel = stop
	s.done = make(chan struct{})
	go s.run(bg, s.done, watchCh)
	return nil
}

func (s *authSnapshotSyncer) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel, done, watchStop := s.cancel, s.done, s.watchStop
	s.cancel, s.done, s.watchStop, s.notifier = nil, nil, nil, nil
	s.active.Store(false)
	s.mu.Unlock()
	if watchStop != nil {
		watchStop()
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *authSnapshotSyncer) run(ctx context.Context, done chan struct{}, watchCh <-chan live.CacheEvent[struct{}]) {
	defer func() {
		if r := recover(); r != nil {
			log.Error(context.Background(), "auth snapshot refresh worker panicked", log.Any("panic", r))
		}
		close(done)
	}()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.reloadAndLog(ctx, "periodic")
		case _, ok := <-watchCh:
			if !ok {
				return
			}
			s.reloadAndLog(ctx, "mutation notification")
		}
	}
}

func (s *authSnapshotSyncer) reload(ctx context.Context) error {
	s.reloadGate.Lock()
	defer s.reloadGate.Unlock()
	readCtx := authz.WithSystemBypass(ctx, "auth-snapshot-reload")
	options := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	if s.primary.Driver().Dialect() == dialect.SQLite {
		options.Isolation = sql.LevelSerializable
	}
	tx, err := s.primary.BeginTx(readCtx, options)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	keys, err := client.APIKey.Query().WithProject().All(readCtx)
	if err != nil {
		return err
	}
	users, err := client.User.Query().All(readCtx)
	if err != nil {
		return err
	}
	members, err := client.UserProject.Query().All(readCtx)
	if err != nil {
		return err
	}
	next := &authAuthorizationSnapshot{keys: make(map[string]*ent.APIKey, len(keys)), users: make(map[int]*ent.User, len(users)), members: make(map[authMembershipKey]struct{}, len(members))}
	for _, key := range keys {
		if key.DeletedAt != 0 {
			continue
		}
		next.keys[key.Key] = key
		if key.PortalManaged {
			next.portalEnabled = true
		}
	}
	for _, item := range users {
		next.users[item.ID] = item
		if item.AccessMode == user.AccessModePortal {
			next.portalEnabled = true
		}
	}
	for _, member := range members {
		next.members[authMembershipKey{userID: member.UserID, projectID: member.ProjectID}] = struct{}{}
	}
	s.value.Store(next)
	return nil
}

func (s *authSnapshotSyncer) reloadAndLog(ctx context.Context, source string) {
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.reload(loadCtx); err != nil {
		log.Warn(loadCtx, "auth snapshot reload failed; retaining last-known-good", log.String("source", source), log.Cause(err))
	}
}

func (s *authSnapshotSyncer) refreshNow(ctx context.Context) error {
	if !s.Active() || ent.TxFromContext(ctx) != nil {
		return nil
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.reload(refreshCtx); err != nil {
		return err
	}
	s.mu.Lock()
	notifier := s.notifier
	s.mu.Unlock()
	if notifier != nil {
		if err := notifier.Notify(refreshCtx, live.NewForceRefreshEvent[struct{}]()); err != nil {
			return fmt.Errorf("notify authorization snapshot refresh: %w", err)
		}
	}
	return nil
}

func (snapshot *authAuthorizationSnapshot) lookup(secret string) (*ent.APIKey, error) {
	if snapshot == nil {
		return nil, ErrInvalidAPIKey
	}
	key := snapshot.keys[secret]
	if key == nil || key.Status != apikey.StatusEnabled {
		return nil, ErrInvalidAPIKey
	}
	proj := key.Edges.Project
	if proj == nil || proj.Status != project.StatusActive {
		return nil, ErrInvalidAPIKey
	}
	if key.UserID != 0 {
		owner := snapshot.users[key.UserID]
		if owner == nil {
			if key.PortalManaged {
				return nil, ErrInvalidAPIKey
			}
		} else {
			if owner.AccessMode == user.AccessModePortal && !key.PortalManaged {
				return nil, ErrInvalidAPIKey
			}
			if key.PortalManaged && (owner.Status != user.StatusActivated || owner.IsOwner) {
				return nil, ErrInvalidAPIKey
			}
		}
	}
	if key.PortalManaged {
		if key.Type != apikey.TypePersonal || key.UserID == 0 {
			return nil, ErrInvalidAPIKey
		}
		if _, ok := snapshot.members[authMembershipKey{userID: key.UserID, projectID: key.ProjectID}]; !ok {
			return nil, ErrInvalidAPIKey
		}
		if err := ValidatePortalGroup(proj); err != nil {
			return nil, ErrInvalidAPIKey
		}
	}
	cloned := *key
	cloned.Scopes = append([]string(nil), key.Scopes...)
	cloned.AllowedIps = append([]string(nil), key.AllowedIps...)
	cloned.Profiles = key.Profiles.Clone()
	if proj != nil {
		cloned.Edges.Project = cloneAuthorizationProject(proj)
	}
	return &cloned, nil
}

func cloneAuthorizationProject(proj *ent.Project) *ent.Project {
	copy := *proj
	if proj.Profiles != nil {
		profiles := *proj.Profiles
		profiles.Profiles = make([]objects.ProjectProfile, len(proj.Profiles.Profiles))
		for i, source := range proj.Profiles.Profiles {
			target := source
			target.ChannelIDs = append([]int(nil), source.ChannelIDs...)
			target.ChannelTags = append([]string(nil), source.ChannelTags...)
			if source.ModelIDs != nil {
				ids := append([]string(nil), (*source.ModelIDs)...)
				target.ModelIDs = &ids
			}
			profiles.Profiles[i] = target
		}
		copy.Profiles = &profiles
	}
	return &copy
}

func (s *authSnapshotSyncer) portalIsEnabled() bool {
	if !s.Active() {
		return false
	}
	snapshot := s.value.Load()
	return snapshot != nil && snapshot.portalEnabled
}
