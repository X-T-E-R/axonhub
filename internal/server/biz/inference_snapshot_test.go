package biz

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestQuotaDBHangUsesDegradedBackoffWithoutClientCancellation(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx := authz.WithTestBypass(context.Background())
	ctx = ent.NewContext(ctx, client)
	system := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	quota := NewQuotaService(client, system)
	var queryCount atomic.Int64
	client.UsageLog.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			queryCount.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}))
	limit := &objects.APIKeyQuota{Requests: lo.ToPtr(int64(1)), Period: objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}}
	decision, err := quota.CheckAPIKeyQuota(ctx, 44, limit)
	require.NoError(t, err)
	require.True(t, decision.Allowed, "a DB timeout with no cached usage fails open")
	require.Equal(t, int64(1), queryCount.Load())
	started := time.Now()
	decision, err = quota.CheckAPIKeyQuota(ctx, 44, limit)
	require.NoError(t, err)
	require.True(t, decision.Allowed)
	require.Less(t, time.Since(started), 50*time.Millisecond, "degraded backoff skips repeated DB waits")
	require.Equal(t, int64(1), queryCount.Load())
}

func TestNoAuthSnapshotFallbackDoesNotQueryAfterWarmup(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx := authz.WithTestBypass(context.Background())
	ctx = ent.NewContext(ctx, client)
	owner := client.User.Create().SetEmail("noauth-snapshot@example.test").SetPassword("unused").SetIsOwner(true).SaveX(ctx)
	proj := client.Project.Create().SetName("noauth-snapshot-project").SetStatus(project.StatusActive).SaveX(ctx)
	client.APIKey.Create().SetKey(NoAuthAPIKeyValue).SetName(NoAuthAPIKeyName).SetType(apikey.TypeNoauth).SetStatus(apikey.StatusEnabled).SetUser(owner).SetProject(proj).SaveX(ctx)
	config := xcache.Config{Mode: xcache.ModeMemory}
	projectService := NewProjectService(ProjectServiceParams{Ent: client, CacheConfig: config})
	keyService := NewAPIKeyService(APIKeyServiceParams{Ent: client, CacheConfig: config, ProjectService: projectService, KeyPrefix: "ah"})
	defer keyService.Stop()
	auth := NewAuthService(AuthServiceParams{Ent: client, APIKeyService: keyService, SystemService: NewSystemService(SystemServiceParams{Ent: client, CacheConfig: config}), AllowNoAuth: true})
	require.NoError(t, auth.Start(ctx))
	defer auth.Stop()

	var queryCount atomic.Int64
	block := ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			queryCount.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	})
	client.APIKey.Intercept(block)
	client.User.Intercept(block)
	client.UserProject.Intercept(block)
	client.Project.Intercept(block)
	lookupCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := auth.AuthenticateAPIKey(lookupCtx, "invalid-noauth-fallback-key")
	require.ErrorIs(t, err, ErrInvalidAPIKey)
	got, err := auth.AuthenticateNoAuth(lookupCtx)
	require.NoError(t, err)
	require.Equal(t, NoAuthAPIKeyValue, got.Key)
	require.Less(t, time.Since(started), 50*time.Millisecond)
	require.Zero(t, queryCount.Load())
}

func TestModelSnapshotRemovesModelLookupSQLAfterWarmup(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx := authz.WithTestBypass(context.Background())
	ctx = ent.NewContext(ctx, client)
	created, err := client.Model.Create().SetDeveloper("test").SetModelID("model-a").SetType(model.TypeChat).SetName("Model A").SetIcon("icon").SetGroup("test").SetModelCard(&objects.ModelCard{}).SetSettings(&objects.ModelSettings{}).SetStatus(model.StatusEnabled).Save(ctx)
	require.NoError(t, err)

	svc := NewModelService(ModelServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	require.NoError(t, svc.Start(ctx))
	t.Cleanup(svc.Stop)

	var queryCount atomic.Int64
	client.Model.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			queryCount.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}))
	lookupCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	got, err := svc.GetModelByModelID(lookupCtx, created.ModelID, model.StatusEnabled)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)
	_, err = svc.GetModelByModelID(lookupCtx, "channel-only", model.StatusEnabled)
	require.True(t, ent.IsNotFound(err))
	require.Less(t, time.Since(started), 50*time.Millisecond)
	require.Zero(t, queryCount.Load())
}

func TestAuthSnapshotRemovesAuthorizationSQLAfterWarmup(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx := authz.WithTestBypass(context.Background())
	ctx = ent.NewContext(ctx, client)
	owner := client.User.Create().SetEmail("snapshot@example.test").SetPassword("unused").SetStatus(user.StatusActivated).SaveX(ctx)
	proj := client.Project.Create().SetName("snapshot-auth-project").SetStatus(project.StatusActive).SaveX(ctx)
	key := client.APIKey.Create().SetKey("snapshot-auth-key").SetName("snapshot key").SetType(apikey.TypeUser).SetUser(owner).SetProject(proj).SaveX(ctx)
	auth := NewAuthService(AuthServiceParams{Ent: client})
	require.NoError(t, auth.Start(ctx))
	t.Cleanup(auth.Stop)

	var queryCount atomic.Int64
	block := ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			queryCount.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	})
	client.APIKey.Intercept(block)
	client.User.Intercept(block)
	client.UserProject.Intercept(block)
	client.Project.Intercept(block)
	lookupCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	got, err := auth.AuthenticateAPIKey(lookupCtx, key.Key)
	require.NoError(t, err)
	require.Equal(t, key.ID, got.ID)
	_, err = auth.AuthenticateAPIKey(lookupCtx, "invalid-snapshot-key")
	require.ErrorIs(t, err, ErrInvalidAPIKey)
	require.Less(t, time.Since(started), 50*time.Millisecond)
	require.Zero(t, queryCount.Load())
}

func TestProjectSnapshotRemovesProjectLookupSQLAfterWarmup(t *testing.T) {
	client := enttest.Open(t, dialect.SQLite, "file:ent?mode=memory&_fk=0")
	defer client.Close()
	ctx := authz.WithTestBypass(context.Background())
	ctx = ent.NewContext(ctx, client)
	created, err := client.Project.Create().SetName("snapshot-project").Save(ctx)
	require.NoError(t, err)

	svc := NewProjectService(ProjectServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	require.NoError(t, svc.Start(ctx))
	t.Cleanup(svc.Stop)

	var queryCount atomic.Int64
	client.Project.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
			queryCount.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}))
	lookupCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	got, err := svc.GetProjectByID(lookupCtx, created.ID)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)
	_, err = svc.GetProjectByID(lookupCtx, created.ID+1000)
	require.ErrorIs(t, err, ErrProjectNotFound)
	require.Less(t, time.Since(started), 50*time.Millisecond)
	require.Zero(t, queryCount.Load())
}

func TestDegradedQuotaUsesBaselineAndLocalReservationsWithinWindow(t *testing.T) {
	now := time.Date(2026, time.November, 25, 23, 59, 30, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		period  objects.APIKeyQuotaPeriod
		advance time.Duration
	}{
		{"all-time", objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime}, 0},
		{"rolling", objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypePastDuration, PastDuration: &objects.APIKeyQuotaPastDuration{Value: 1, Unit: objects.APIKeyQuotaPastDurationUnitMinute}}, 61 * time.Second},
		{"calendar", objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeCalendarDuration, CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitDay}}, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window, err := quotaWindow(now, tc.period, time.UTC)
			require.NoError(t, err)
			s := &QuotaService{usageCache: map[string]quotaUsageCacheEntry{"known": {window: window, usage: QuotaUsage{RequestCount: 1}}}}
			q := &objects.APIKeyQuota{Period: tc.period, Requests: lo.ToPtr(int64(2))}
			first, cached := s.degradedQuotaLocked("known", q, window, now)
			require.True(t, cached)
			require.True(t, first.Allowed)
			second, _ := s.degradedQuotaLocked("known", q, window, now)
			require.False(t, second.Allowed)
			require.Contains(t, second.Message, "2/2")
			if tc.advance != 0 {
				next, err := quotaWindow(now.Add(tc.advance), tc.period, time.UTC)
				require.NoError(t, err)
				decision, _ := s.degradedQuotaLocked("known", q, next, now.Add(tc.advance))
				require.True(t, decision.Allowed)
			}
		})
	}
}
