package biz

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/llm"
)

func newModelQuotaTestClient(t *testing.T) (*ent.Client, context.Context) {
	t.Helper()
	name := strings.NewReplacer("/", "-", " ", "-").Replace(t.Name())
	client := enttest.NewEntClient(t, "sqlite3", fmt.Sprintf("file:model-quota-%s?mode=memory&_fk=0", name))
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	return client, ctx
}

func weeklyQuota(tokens int64) *objects.APIKeyQuota {
	return &objects.APIKeyQuota{
		TotalTokens: lo.ToPtr(tokens),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
			CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
				Unit: objects.APIKeyQuotaCalendarDurationUnitWeek,
			},
		},
	}
}

func rolling7dQuota(tokens int64) *objects.APIKeyQuota {
	return &objects.APIKeyQuota{
		TotalTokens: lo.ToPtr(tokens),
		Period: objects.APIKeyQuotaPeriod{
			Type: objects.APIKeyQuotaPeriodTypePastDuration,
			PastDuration: &objects.APIKeyQuotaPastDuration{
				Value: 7,
				Unit:  objects.APIKeyQuotaPastDurationUnitDay,
			},
		},
	}
}

func TestQuotaWindow_CalendarWeek_ISO_MondayBoundaries(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)

	period := objects.APIKeyQuotaPeriod{
		Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
		CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
			Unit: objects.APIKeyQuotaCalendarDurationUnitWeek,
		},
	}

	tests := []struct {
		name      string
		loc       *time.Location
		now       time.Time
		wantStart time.Time
		wantEnd   time.Time
	}{
		{
			name:      "Monday 00:00:00 UTC starts current week",
			loc:       time.UTC,
			now:       time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), // Monday
			wantStart: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "Wednesday mid-week UTC",
			loc:       time.UTC,
			now:       time.Date(2026, 12, 9, 15, 30, 0, 0, time.UTC), // Wednesday
			wantStart: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "Sunday 23:59:59 rolls back 6 days to Monday",
			loc:       time.UTC,
			now:       time.Date(2026, 12, 13, 23, 59, 59, 0, time.UTC), // Sunday
			wantStart: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "Asia/Shanghai Sunday 23:59:59+08 stays in ending week",
			loc:       shanghai,
			now:       time.Date(2026, 12, 13, 23, 59, 59, 0, shanghai).UTC(),
			wantStart: time.Date(2026, 12, 7, 0, 0, 0, 0, shanghai).UTC(),
			wantEnd:   time.Date(2026, 12, 14, 0, 0, 0, 0, shanghai).UTC(),
		},
		{
			name:      "Asia/Shanghai Monday 00:00:00+08 rolls into new week even though UTC is Sunday 16:00",
			loc:       shanghai,
			now:       time.Date(2026, 12, 14, 0, 0, 0, 0, shanghai).UTC(),
			wantStart: time.Date(2026, 12, 14, 0, 0, 0, 0, shanghai).UTC(),
			wantEnd:   time.Date(2026, 12, 21, 0, 0, 0, 0, shanghai).UTC(),
		},
		{
			name:      "Year boundary Thursday 2026-01-01 rolls back to Monday 2025-12-29",
			loc:       time.UTC,
			now:       time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC),
			wantStart: time.Date(2025, 12, 29, 0, 0, 0, 0, time.UTC),
			wantEnd:   time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "America/Los_Angeles DST spring-forward week uses local midnight",
			loc:       losAngeles,
			now:       time.Date(2026, 3, 8, 20, 0, 0, 0, losAngeles).UTC(), // Sunday of DST switch
			wantStart: time.Date(2026, 3, 2, 0, 0, 0, 0, losAngeles).UTC(),
			wantEnd:   time.Date(2026, 3, 9, 0, 0, 0, 0, losAngeles).UTC(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, err := quotaWindow(tc.now, period, tc.loc)
			require.NoError(t, err)
			require.NotNil(t, w.Start)
			require.NotNil(t, w.End)
			require.False(t, w.EndInclusive)
			require.True(t, w.Start.Equal(tc.wantStart), "got start %s, want %s", w.Start, tc.wantStart)
			require.True(t, w.End.Equal(tc.wantEnd), "got end %s, want %s", w.End, tc.wantEnd)
		})
	}
}

func TestModelQuotaValidation_Matrix(t *testing.T) {
	t.Run("accepts valid exact, glob, week, shadow, boost, tokenWeights and normalizes case dedup", func(t *testing.T) {
		future := time.Now().UTC().Add(24 * time.Hour)
		rules := []objects.APIKeyModelQuota{
			{
				Label:    "  Opus Weekly  ",
				Mode:     objects.APIKeyQuotaModeEnforce,
				ModelIDs: []string{" claude-opus-* ", "CLAUDE-OPUS-*", "claude-sonnet-?"},
				Quota: &objects.APIKeyQuota{
					TotalTokens: lo.ToPtr(int64(50_000_000)),
					TokenWeights: &objects.APIKeyQuotaTokenWeights{
						Input:      lo.ToPtr(1.0),
						Output:     lo.ToPtr(5.0),
						CacheRead:  lo.ToPtr(0.1),
						CacheWrite: lo.ToPtr(0.0),
					},
					Period: objects.APIKeyQuotaPeriod{
						Type: objects.APIKeyQuotaPeriodTypeCalendarDuration,
						CalendarDuration: &objects.APIKeyQuotaCalendarDuration{
							Unit: objects.APIKeyQuotaCalendarDurationUnitWeek,
						},
					},
				},
				Boost: &objects.APIKeyQuotaBoost{
					TotalTokens: lo.ToPtr(int64(10_000_000)),
					ExpiresAt:   &future,
				},
			},
			{
				Label:    "Shadow Probe",
				Mode:     objects.APIKeyQuotaModeShadow,
				ModelIDs: []string{"claude-opus-5-5"},
				Quota:    rolling7dQuota(5_000_000),
			},
			{
				ModelIDs:  []string{"gemini-4-neon"},
				Unlimited: true,
			},
		}

		normalized, err := normalizeAndValidateModelQuotas("default", rules, true)
		require.NoError(t, err)
		require.Len(t, normalized, 3)
		require.Equal(t, "Opus Weekly", normalized[0].Label)
		require.Equal(t, []string{"claude-opus-*", "claude-sonnet-?"}, normalized[0].ModelIDs)
		require.Equal(t, objects.APIKeyQuotaModeEnforce, normalized[0].Mode)
		require.Equal(t, objects.APIKeyQuotaModeShadow, normalized[1].Mode)
		require.True(t, normalized[2].Unlimited)
		require.Equal(t, objects.APIKeyQuotaModeEnforce, normalized[2].Mode, "unlimited rule with omitted mode must normalize to enforce")
	})

	invalidCases := []struct {
		name           string
		allowUnlimited bool
		rules          []objects.APIKeyModelQuota
		errSubstr      string
	}{
		{
			name:           "empty modelIDs",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{Quota: weeklyQuota(100)}},
			errSubstr:      "modelIDs must not be empty",
		},
		{
			name:           "blank model pattern",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"   "}, Quota: weeklyQuota(100)}},
			errSubstr:      "cannot contain empty model ID",
		},
		{
			name:           "bare wildcard disallowed",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"*"}, Quota: weeklyQuota(100)}},
			errSubstr:      "cannot contain wildcard '*'",
		},
		{
			name:           "multi-star wildcard disallowed",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"***"}, Quota: weeklyQuota(100)}},
			errSubstr:      "cannot contain wildcard '*'",
		},
		{
			name:           "invalid glob syntax",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-[abc"}, Quota: weeklyQuota(100)}},
			errSubstr:      "syntax error in pattern",
		},
		{
			name:           "project profile rejects unlimited",
			allowUnlimited: false,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-opus-5-5"}, Unlimited: true}},
			errSubstr:      "unlimited is not allowed on project profiles",
		},
		{
			name:           "unlimited rejects quota",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-opus-5-5"}, Unlimited: true, Quota: weeklyQuota(100)}},
			errSubstr:      "cannot set both unlimited and quota",
		},
		{
			name:           "unlimited rejects boost",
			allowUnlimited: true,
			rules: []objects.APIKeyModelQuota{{
				ModelIDs:  []string{"claude-opus-5-5"},
				Unlimited: true,
				Boost:     &objects.APIKeyQuotaBoost{TotalTokens: lo.ToPtr(int64(10))},
			}},
			errSubstr: "cannot set both unlimited and boost",
		},
		{
			name:           "unlimited rejects shadow mode",
			allowUnlimited: true,
			rules: []objects.APIKeyModelQuota{{
				ModelIDs:  []string{"claude-opus-5-5"},
				Unlimited: true,
				Mode:      objects.APIKeyQuotaModeShadow,
			}},
			errSubstr: "cannot set both unlimited and shadow mode",
		},
		{
			name:           "same profile conflicts unlimited and limited on same pattern",
			allowUnlimited: true,
			rules: []objects.APIKeyModelQuota{
				{ModelIDs: []string{"claude-opus-5-5"}, Unlimited: true},
				{ModelIDs: []string{"CLAUDE-OPUS-5-5"}, Quota: weeklyQuota(100)},
			},
			errSubstr: "as both unlimited and limited",
		},
		{
			name:           "invalid mode",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-opus-5-5"}, Mode: "warn", Quota: weeklyQuota(100)}},
			errSubstr:      "mode is invalid",
		},
		{
			name:           "empty boost object",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-opus-5-5"}, Quota: weeklyQuota(100), Boost: &objects.APIKeyQuotaBoost{}}},
			errSubstr:      "must set at least one positive boost value",
		},
		{
			name:           "zero boost tokens rejected",
			allowUnlimited: true,
			rules:          []objects.APIKeyModelQuota{{ModelIDs: []string{"claude-opus-5-5"}, Quota: weeklyQuota(100), Boost: &objects.APIKeyQuotaBoost{TotalTokens: lo.ToPtr(int64(0))}}},
			errSubstr:      "boost.totalTokens must be positive",
		},
		{
			name:           "negative tokenWeight rejected",
			allowUnlimited: true,
			rules: []objects.APIKeyModelQuota{{
				ModelIDs: []string{"claude-opus-5-5"},
				Quota: &objects.APIKeyQuota{
					TotalTokens:  lo.ToPtr(int64(100)),
					TokenWeights: &objects.APIKeyQuotaTokenWeights{Output: lo.ToPtr(-0.5)},
					Period:       objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime},
				},
			}},
			errSubstr: "tokenWeights.output must be a finite non-negative number",
		},
		{
			name:           "NaN tokenWeight rejected",
			allowUnlimited: true,
			rules: []objects.APIKeyModelQuota{{
				ModelIDs: []string{"claude-opus-5-5"},
				Quota: &objects.APIKeyQuota{
					TotalTokens:  lo.ToPtr(int64(100)),
					TokenWeights: &objects.APIKeyQuotaTokenWeights{Input: lo.ToPtr(math.NaN())},
					Period:       objects.APIKeyQuotaPeriod{Type: objects.APIKeyQuotaPeriodTypeAllTime},
				},
			}},
			errSubstr: "tokenWeights.input must be a finite non-negative number",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeAndValidateModelQuotas("default", tc.rules, tc.allowUnlimited)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.errSubstr)
		})
	}
}

func TestQuotaService_ModelIsolation_Glob_Weights_Boost_And_DegradedCache(t *testing.T) {
	client, ctx := newModelQuotaTestClient(t)
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	proj := client.Project.Create().SetName("lab").SetStatus(project.StatusActive).SaveX(ctx)
	sysSvc := NewSystemService(SystemServiceParams{Ent: client})
	require.NoError(t, sysSvc.SetGeneralSettings(ctx, SystemGeneralSettings{Timezone: "Asia/Shanghai"}))

	// Seed deterministic usage logs across multiple models and ages.
	now := time.Now().UTC()
	inWeek := now.Add(-10 * time.Minute)
	old10d := now.Add(-10 * 24 * time.Hour)

	// Model claude-opus-5-5: prompt=1000 (includes cached=600, writeCached=100 => uncached=300), completion=200, total=1200.
	client.UsageLog.Create().
		SetRequestID(1001).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").
		SetPromptTokens(1000).SetPromptCachedTokens(600).SetPromptWriteCachedTokens(100).
		SetCompletionTokens(200).SetTotalTokens(1200).SetTotalCost(0.4).
		SetCreatedAt(inWeek).SaveX(ctx)
	// Model claude-opus-4-6: prompt=400 (uncached=400), completion=100, total=500.
	client.UsageLog.Create().
		SetRequestID(1002).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("claude-opus-4-6").
		SetPromptTokens(400).SetCompletionTokens(100).SetTotalTokens(500).SetTotalCost(0.2).
		SetCreatedAt(inWeek).SaveX(ctx)
	// Model claude-opus-5-5 old record outside rolling 7d window.
	client.UsageLog.Create().
		SetRequestID(1003).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").
		SetPromptTokens(9000).SetTotalTokens(9000).SetTotalCost(9.0).
		SetCreatedAt(old10d).SaveX(ctx)
	// Unrelated model gemini-4-neon (must never bleed into claude-opus-*).
	client.UsageLog.Create().
		SetRequestID(1004).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("gemini-4-neon").
		SetPromptTokens(50000).SetTotalTokens(50000).SetTotalCost(10.0).
		SetCreatedAt(inWeek).SaveX(ctx)
	// Literal underscore model to verify LIKE escaping ('_' must NOT match arbitrary char).
	client.UsageLog.Create().
		SetRequestID(1005).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("my_model_1").
		SetPromptTokens(300).SetTotalTokens(300).SetTotalCost(0.1).
		SetCreatedAt(inWeek).SaveX(ctx)
	client.UsageLog.Create().
		SetRequestID(1006).SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("myXmodelX1").
		SetPromptTokens(9999).SetTotalTokens(9999).SetTotalCost(5.0).
		SetCreatedAt(inWeek).SaveX(ctx)

	// Durable pending_usages: one duplicate of RequestID 1001 (must dedup), one new claude-opus-5-5.
	client.PendingUsage.Create().
		SetID("pu-dup-1001").SetNodeID("n1").SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").SetSource("api").SetFormat("openai/chat_completions").
		SetCapturedAt(inWeek).SetRequestCreatedAt(inWeek).SetRequestID(1001).SetRequestObservationID("obs-1001").
		SetUsage(llm.Usage{PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1200}).
		SetTotalTokens(1200).SetTotalCost(0.4).SetPriceReferenceID("p").SaveX(ctx)
	client.PendingUsage.Create().
		SetID("pu-live-1").SetNodeID("n1").SetAPIKeyID(77).SetProjectID(proj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").SetSource("api").SetFormat("openai/chat_completions").
		SetCapturedAt(inWeek).SetRequestCreatedAt(inWeek).SetRequestID(0).SetRequestObservationID("obs-live-1").
		SetUsage(llm.Usage{
			PromptTokens:     500,
			CompletionTokens: 100,
			TotalTokens:      600,
			PromptTokensDetails: &llm.PromptTokensDetails{
				CachedTokens:      200,
				WriteCachedTokens: 100,
			},
		}).
		SetTotalTokens(600).SetTotalCost(0.15).SetPriceReferenceID("p").SaveX(ctx)

	// In-memory observationPendingUsage: one matching durable pending pu-live-1 (dedup), one new in-memory claude-opus-4-6.
	writer := newForwardingObservationLane(ManagedRequestBodyWriterConfig{MaxItems: 16, MaxBytesMiB: 1})
	dupMem := &observationPendingUsage{
		usageID:   "pu-live-1",
		apiKeyID:  77,
		modelID:   "claude-opus-5-5",
		createdAt: inWeek,
		tokens:    600,
		breakdown: quotaTokenBreakdown{uncachedInput: 200, cacheRead: 200, cacheWrite: 100, output: 100},
		cost:      lo.ToPtr(0.15),
	}
	newMem := &observationPendingUsage{
		usageID:   "pu-mem-2",
		apiKeyID:  77,
		modelID:   "claude-opus-4-6",
		createdAt: inWeek,
		tokens:    300,
		breakdown: quotaTokenBreakdown{uncachedInput: 100, cacheRead: 100, cacheWrite: 0, output: 100},
		cost:      lo.ToPtr(0.05),
	}
	otherModelMem := &observationPendingUsage{
		usageID:   "pu-mem-gemini",
		apiKeyID:  77,
		modelID:   "gemini-4-neon",
		createdAt: inWeek,
		tokens:    8000,
		breakdown: quotaTokenBreakdown{uncachedInput: 8000},
		cost:      lo.ToPtr(1.0),
	}
	writer.mu.Lock()
	writer.pendingRecords[dupMem] = struct{}{}
	writer.pendingRecords[newMem] = struct{}{}
	writer.pendingRecords[otherModelMem] = struct{}{}
	writer.mu.Unlock()

	quotaSvc := NewQuotaService(client, sysSvc)
	quotaSvc.observation = writer

	// 1. Glob pool `claude-opus-*` unweighted rolling 7d:
	//    1200 (1001) + 500 (1002) + 600 (pu-live-1) + 300 (newMem) = 2600 tokens, 4 requests.
	//    (Excludes old10d, gemini-4-neon, pu-dup-1001, dupMem)
	usageRes, err := quotaSvc.GetModelQuota(ctx, 77, []string{"claude-opus-*"}, rolling7dQuota(2600))
	require.NoError(t, err)
	require.Equal(t, int64(4), usageRes.Usage.RequestCount)
	require.Equal(t, int64(2600), usageRes.Usage.TotalTokens)

	res, err := quotaSvc.CheckAPIKeyModelQuotaWithLabel(ctx, 77, []string{"claude-opus-*"}, rolling7dQuota(2600), "Opus 7d")
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "Opus 7d")
	require.Contains(t, res.Message, "2600/2600")

	// Raising limit by 1 allows it.
	res, err = quotaSvc.CheckAPIKeyModelQuota(ctx, 77, []string{"claude-opus-*"}, rolling7dQuota(2601))
	require.NoError(t, err)
	require.True(t, res.Allowed)

	// 2. Character-class glob `claude-opus-[45]-*` goes through Go-side pattern filtering and returns exact same total.
	usageRes, err = quotaSvc.GetModelQuota(ctx, 77, []string{"claude-opus-[45]-*"}, rolling7dQuota(2601))
	require.NoError(t, err)
	require.Equal(t, int64(2600), usageRes.Usage.TotalTokens)
	res, err = quotaSvc.CheckAPIKeyModelQuota(ctx, 77, []string{"claude-opus-[45]-*"}, rolling7dQuota(2601))
	require.NoError(t, err)
	require.True(t, res.Allowed)

	// 3. Literal underscore pattern `my_model_*` must ONLY match `my_model_1` (300 tokens), NOT `myXmodelX1` (9999).
	usageRes, err = quotaSvc.GetModelQuota(ctx, 77, []string{"my_model_*"}, rolling7dQuota(500))
	require.NoError(t, err)
	require.Equal(t, int64(300), usageRes.Usage.TotalTokens)
	res, err = quotaSvc.CheckAPIKeyModelQuota(ctx, 77, []string{"my_model_*"}, rolling7dQuota(500))
	require.NoError(t, err)
	require.True(t, res.Allowed)

	// 4. TokenWeights exact calculation across all 3 layers (usage_logs + pending_usages + observationPendingUsage):
	//    1001: uncached=300, cr=600, cw=100, out=200
	//    1002: uncached=400, cr=0,   cw=0,   out=100
	//    pu-live-1: uncached=200, cr=200, cw=100, out=100
	//    newMem:    uncached=100, cr=100, cw=0,   out=100
	//    Totals: uncached=1000, cr=900, cw=200, out=500.
	//    Weights: input=1.0, cacheRead=0.1, cacheWrite=1.5, output=5.0
	//    Weighted = 1000*1.0 + 900*0.1 + 200*1.5 + 500*5.0 = 1000 + 90 + 300 + 2500 = 3890.
	weightedQuota := &objects.APIKeyQuota{
		TotalTokens: lo.ToPtr(int64(3890)),
		TokenWeights: &objects.APIKeyQuotaTokenWeights{
			Input:      lo.ToPtr(1.0),
			CacheRead:  lo.ToPtr(0.1),
			CacheWrite: lo.ToPtr(1.5),
			Output:     lo.ToPtr(5.0),
		},
		Period: objects.APIKeyQuotaPeriod{
			Type:         objects.APIKeyQuotaPeriodTypePastDuration,
			PastDuration: &objects.APIKeyQuotaPastDuration{Value: 7, Unit: objects.APIKeyQuotaPastDurationUnitDay},
		},
	}
	usageRes, err = quotaSvc.GetModelQuota(ctx, 77, []string{"claude-opus-*"}, weightedQuota)
	require.NoError(t, err)
	require.Equal(t, int64(3890), usageRes.Usage.TotalTokens)
	res, err = quotaSvc.CheckAPIKeyModelQuota(ctx, 77, []string{"claude-opus-*"}, weightedQuota)
	require.NoError(t, err)
	require.False(t, res.Allowed)

	// 5. Calendar week exceeded message includes label and precise local RFC3339 reset timestamp.
	weekQ := weeklyQuota(1000)
	res, err = quotaSvc.CheckAPIKeyModelQuotaWithLabel(ctx, 77, []string{"claude-opus-*"}, weekQ, "Opus 周额度")
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.Contains(t, res.Message, "Opus 周额度")
	require.Contains(t, res.Message, "resets at "+res.Window.End.In(shanghai).Format(time.RFC3339))

	// 6. EffectiveQuotaWithBoost active vs expired.
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	activeRule := objects.APIKeyModelQuota{
		ModelIDs: []string{"claude-opus-5-5"},
		Quota:    weeklyQuota(1000),
		Boost:    &objects.APIKeyQuotaBoost{TotalTokens: lo.ToPtr(int64(500)), ExpiresAt: &future},
	}
	effActive, expActive := EffectiveQuotaWithBoost(activeRule.Quota, activeRule.Boost, now)
	require.Equal(t, int64(1500), *effActive.TotalTokens)
	require.NotNil(t, expActive)
	require.Equal(t, int64(1000), *activeRule.Quota.TotalTokens, "must not mutate original rule quota")

	expiredRule := activeRule
	expiredRule.Boost = &objects.APIKeyQuotaBoost{TotalTokens: lo.ToPtr(int64(500)), ExpiresAt: &past}
	effExpired, expExpired := EffectiveQuotaWithBoost(expiredRule.Quota, expiredRule.Boost, now)
	require.Equal(t, int64(1000), *effExpired.TotalTokens)
	require.Nil(t, expExpired)

	// 7. Degraded quota cache key isolates model scope and tokenWeights.
	k1, err := buildQuotaUsageCacheKey(77, []string{"claude-opus-5-5"}, weekQ)
	require.NoError(t, err)
	k2, err := buildQuotaUsageCacheKey(77, []string{"gemini-4-neon"}, weekQ)
	require.NoError(t, err)
	k3, err := buildQuotaUsageCacheKey(77, []string{"claude-opus-5-5"}, weightedQuota)
	require.NoError(t, err)
	require.NotEqual(t, k1, k2)
	require.NotEqual(t, k1, k3)
}

func TestPortalService_PersonalModelQuotas_And_ProfilePreservation(t *testing.T) {
	client, ctx := newModelQuotaTestClient(t)
	cache := xcache.Config{Mode: xcache.ModeMemory}
	sysSvc := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: cache})
	require.NoError(t, sysSvc.SetGeneralSettings(ctx, SystemGeneralSettings{Timezone: "Asia/Shanghai"}))
	projSvc := NewProjectService(ProjectServiceParams{Ent: client, CacheConfig: cache})
	userSvc := NewUserService(UserServiceParams{Ent: client, CacheConfig: cache})
	keySvc := NewAPIKeyService(APIKeyServiceParams{Ent: client, CacheConfig: cache, ProjectService: projSvc, KeyPrefix: "ah"})
	t.Cleanup(keySvc.Stop)
	quotaSvc := NewQuotaService(client, sysSvc)
	portalSvc := NewPortalService(PortalServiceParams{Ent: client, Keys: keySvc, Quota: quotaSvc, System: sysSvc, Users: userSvc})

	portalUser := client.User.Create().
		SetEmail("member@example.test").SetPassword("pw").
		SetAccessMode(user.AccessModePortal).SetStatus(user.StatusActivated).SaveX(ctx)
	legacyUser := client.User.Create().
		SetEmail("owner@example.test").SetPassword("pw").
		SetAccessMode(user.AccessModeLegacy).SetIsOwner(true).SetStatus(user.StatusActivated).SaveX(ctx)

	future := time.Now().UTC().Add(48 * time.Hour)
	groupProj := client.Project.Create().
		SetName("Lab Group").SetStatus(project.StatusActive).
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles: []objects.ProjectProfile{{
				Name: "default",
				ModelQuotas: []objects.APIKeyModelQuota{
					{
						Label:    "Opus Weekly",
						Mode:     objects.APIKeyQuotaModeEnforce,
						ModelIDs: []string{"claude-opus-*"},
						Quota: &objects.APIKeyQuota{
							TotalTokens: lo.ToPtr(int64(50_000_000)),
							Cost:        lo.ToPtr(decimal.RequireFromString("25.00")),
							Period: objects.APIKeyQuotaPeriod{
								Type:             objects.APIKeyQuotaPeriodTypeCalendarDuration,
								CalendarDuration: &objects.APIKeyQuotaCalendarDuration{Unit: objects.APIKeyQuotaCalendarDurationUnitWeek},
							},
						},
						Boost: &objects.APIKeyQuotaBoost{
							TotalTokens: lo.ToPtr(int64(10_000_000)),
							ExpiresAt:   &future,
						},
					},
					{
						Label:    "Sonnet Shadow",
						Mode:     objects.APIKeyQuotaModeShadow,
						ModelIDs: []string{"claude-sonnet-*"},
						Quota:    weeklyQuota(10_000_000),
					},
					{
						Label:    "GPT Exemptable",
						ModelIDs: []string{"gpt-6.2-sol"},
						Quota:    rolling7dQuota(5_000_000),
					},
				},
			}},
		}).SaveX(ctx)

	selfUseProj := client.Project.Create().SetName("Self Use").SetStatus(project.StatusActive).SaveX(ctx)

	client.UserProject.Create().SetUserID(portalUser.ID).SetProjectID(groupProj.ID).SaveX(ctx)
	client.UserProject.Create().SetUserID(portalUser.ID).SetProjectID(selfUseProj.ID).SaveX(ctx)
	client.UserProject.Create().SetUserID(legacyUser.ID).SetProjectID(groupProj.ID).SaveX(ctx)

	// Portal user's enabled personal key: exempts gpt-6.2-sol with unlimited: true.
	memberKey := client.APIKey.Create().
		SetName("member-main").SetKey("ah-member-main-test-key").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusEnabled).
		SetUserID(portalUser.ID).SetProjectID(groupProj.ID).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{{
				Name: "default",
				ModelQuotas: []objects.APIKeyModelQuota{
					{ModelIDs: []string{"gpt-6.2-sol"}, Unlimited: true},
				},
			}},
		}).SaveX(ctx)

	// Disabled key must be ignored.
	client.APIKey.Create().
		SetName("member-disabled").SetKey("ah-member-disabled-test-key").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusDisabled).
		SetUserID(portalUser.ID).SetProjectID(groupProj.ID).SaveX(ctx)

	// Self-use project key with no quotas.
	client.APIKey.Create().
		SetName("self-use-key").SetKey("ah-self-use-test-key").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusEnabled).
		SetUserID(portalUser.ID).SetProjectID(selfUseProj.ID).SaveX(ctx)

	// Legacy user's personal key in groupProj (sees cost/usedCost).
	legacyKey := client.APIKey.Create().
		SetName("legacy-personal").SetKey("ah-legacy-personal-test-key").
		SetType(apikey.TypePersonal).SetPortalManaged(false).SetStatus(apikey.StatusEnabled).
		SetUserID(legacyUser.ID).SetProjectID(groupProj.ID).SaveX(ctx)

	now := time.Now().UTC()
	client.UsageLog.Create().
		SetRequestID(2001).SetAPIKeyID(memberKey.ID).SetProjectID(groupProj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").SetPromptTokens(7000).SetCompletionTokens(3000).SetTotalTokens(10000).SetTotalCost(1.25).
		SetCreatedAt(now.Add(-5 * time.Minute)).SaveX(ctx)
	client.UsageLog.Create().
		SetRequestID(2002).SetAPIKeyID(legacyKey.ID).SetProjectID(groupProj.ID).SetChannelID(1).
		SetModelID("claude-opus-5-5").SetPromptTokens(2000).SetCompletionTokens(500).SetTotalTokens(2500).SetTotalCost(0.75).
		SetCreatedAt(now.Add(-5 * time.Minute)).SaveX(ctx)

	// 1. Portal user in groupProj:
	//    - claude-opus-* appears with boosted limit 60_000_000, usedTokens=10000, Monday 00:00 resetAt, cost/usedCost redacted (nil).
	//    - claude-sonnet-* (shadow) MUST NOT appear.
	//    - gpt-6.2-sol (exempted by key unlimited: true) MUST NOT appear.
	portalCtx := contexts.WithUser(ctx, portalUser)
	items, err := portalSvc.PersonalModelQuotas(portalCtx, groupProj.ID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	item := items[0]
	require.Equal(t, memberKey.ID, item.KeyID)
	require.Equal(t, "member-main", item.KeyName)
	require.Equal(t, "Opus Weekly", item.Label)
	require.Equal(t, string(objects.APIKeyQuotaModeEnforce), item.Mode)
	require.Equal(t, []string{"claude-opus-*"}, item.ModelIDs)
	require.NotNil(t, item.TotalTokens)
	require.Equal(t, int64(60_000_000), *item.TotalTokens, "effective limit should include active boost")
	require.Equal(t, int64(10000), item.UsedTokens)
	require.Equal(t, int64(1), item.UsedRequests)
	require.Nil(t, item.Cost, "portal-mode user must not see cost")
	require.Empty(t, item.UsedCost, "portal-mode user must not see usedCost")
	require.Equal(t, string(objects.APIKeyQuotaPeriodTypeCalendarDuration), item.PeriodType)
	require.Equal(t, "week", item.PeriodUnit)
	require.NotNil(t, item.ResetAt)
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	require.Equal(t, time.Monday, item.ResetAt.In(shanghai).Weekday())
	require.Equal(t, 0, item.ResetAt.In(shanghai).Hour())
	require.NotNil(t, item.BoostExpiresAt)

	// 2. Self-use project with no quotas returns empty slice [].
	emptyItems, err := portalSvc.PersonalModelQuotas(portalCtx, selfUseProj.ID)
	require.NoError(t, err)
	require.Empty(t, emptyItems)

	// 3. Legacy user in groupProj sees both claude-opus-* (with cost/usedCost) and gpt-6.2-sol (past_duration => ResetAt == nil), still hides shadow rule.
	legacyCtx := contexts.WithUser(ctx, legacyUser)
	legacyItems, err := portalSvc.PersonalModelQuotas(legacyCtx, groupProj.ID)
	require.NoError(t, err)
	require.Len(t, legacyItems, 2)
	require.Equal(t, "Opus Weekly", legacyItems[0].Label)
	require.NotNil(t, legacyItems[0].Cost)
	require.NotEmpty(t, legacyItems[0].UsedCost)
	require.True(t, decimal.RequireFromString(legacyItems[0].UsedCost).Equal(decimal.NewFromFloat(0.75)))
	require.Equal(t, "GPT Exemptable", legacyItems[1].Label)
	require.Nil(t, legacyItems[1].ResetAt, "past_duration must have nil resetAt")

	// 4. PortalService.UpdateKey, migrateLabGroupKeyProfiles, and APIKeyProfileTemplateService preserve ModelQuotas.
	_, err = portalSvc.UpdateKey(portalCtx, memberKey.ID, objects.PortalKeyInput{
		Name:       "member-main-renamed",
		AllowedIPs: []string{"1.2.3.4"},
	})
	require.NoError(t, err)
	reloadedKey := client.APIKey.GetX(ctx, memberKey.ID)
	require.Len(t, reloadedKey.Profiles.Profiles[0].ModelQuotas, 1)
	require.True(t, reloadedKey.Profiles.Profiles[0].ModelQuotas[0].Unlimited)

	migrated := migrateLabGroupKeyProfiles(reloadedKey.Profiles, groupProj)
	require.Len(t, migrated.Profiles[0].ModelQuotas, 1)
	require.True(t, migrated.Profiles[0].ModelQuotas[0].Unlimited)

	tmplSvc := NewAPIKeyProfileTemplateService(APIKeyProfileTemplateServiceParams{
		Ent: client,
	})
	tmplCtx := contexts.WithProjectID(ctx, groupProj.ID)
	tmpl, err := tmplSvc.CreateTemplate(tmplCtx, ent.CreateAPIKeyProfileTemplateInput{
		ProjectID: groupProj.ID,
		Name:      "opus-tmpl",
	}, &objects.APIKeyProfile{
		Name: "opus-tmpl",
		ModelQuotas: []objects.APIKeyModelQuota{
			{Label: "Opus Tmpl", ModelIDs: []string{"claude-opus-*"}, Quota: weeklyQuota(20_000_000)},
		},
	})
	require.NoError(t, err)
	require.Len(t, tmpl.Profile.ModelQuotas, 1)

	loadedKey, err := tmplSvc.LoadTemplate(tmplCtx, tmpl.ID, legacyKey.ID)
	require.NoError(t, err)
	found := false
	for _, p := range loadedKey.Profiles.Profiles {
		if p.Name == "opus-tmpl" {
			found = true
			require.Len(t, p.ModelQuotas, 1)
			require.Equal(t, "Opus Tmpl", p.ModelQuotas[0].Label)
		}
	}
	require.True(t, found)
}

func TestEffectiveModelQuotaUsages_And_PersonalModelQuotas_GlobKeyOverrideExclusions(t *testing.T) {
	client, ctx := newModelQuotaTestClient(t)
	cache := xcache.Config{Mode: xcache.ModeMemory}
	sysSvc := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: cache})
	require.NoError(t, sysSvc.SetGeneralSettings(ctx, SystemGeneralSettings{Timezone: "Asia/Shanghai"}))
	projSvc := NewProjectService(ProjectServiceParams{Ent: client, CacheConfig: cache})
	userSvc := NewUserService(UserServiceParams{Ent: client, CacheConfig: cache})
	keySvc := NewAPIKeyService(APIKeyServiceParams{Ent: client, CacheConfig: cache, ProjectService: projSvc, KeyPrefix: "ah"})
	t.Cleanup(keySvc.Stop)
	quotaSvc := NewQuotaService(client, sysSvc)
	portalSvc := NewPortalService(PortalServiceParams{Ent: client, Keys: keySvc, Quota: quotaSvc, System: sysSvc, Users: userSvc})

	portalUser := client.User.Create().
		SetEmail("glob-member@example.test").SetPassword("pw").
		SetAccessMode(user.AccessModePortal).SetStatus(user.StatusActivated).SaveX(ctx)

	twoOpusModels := []string{"claude-opus-5-5", "claude-opus-4-6", "gemini-4-neon"}
	proj := client.Project.Create().
		SetName("Opus Lab").SetStatus(project.StatusActive).
		SetProfiles(&objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles: []objects.ProjectProfile{{
				Name:       "default",
				ChannelIDs: []int{1},
				ModelIDs:   &twoOpusModels,
				ModelQuotas: []objects.APIKeyModelQuota{{
					Label:    "Project Opus 50M",
					ModelIDs: []string{"claude-opus-*"},
					Quota:    weeklyQuota(50_000_000),
				}},
			}},
		}).SaveX(ctx)
	client.UserProject.Create().SetUserID(portalUser.ID).SetProjectID(proj.ID).SaveX(ctx)

	// Subcase 1: Key exempts claude-opus-5-5 (unlimited: true) while claude-opus-4-6 remains covered by Project glob.
	key := client.APIKey.Create().
		SetName("member-glob-key").SetKey("ah-glob-member-key-1").
		SetType(apikey.TypePersonal).SetPortalManaged(true).SetStatus(apikey.StatusEnabled).
		SetUserID(portalUser.ID).SetProjectID(proj.ID).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{{
				Name: "default",
				ModelQuotas: []objects.APIKeyModelQuota{
					{ModelIDs: []string{"claude-opus-5-5"}, Unlimited: true},
				},
			}},
		}).SaveX(ctx)

	key.Edges.Project = proj
	usages, err := quotaSvc.EffectiveModelQuotaUsages(ctx, key)
	require.NoError(t, err)
	require.Len(t, usages, 1)
	require.Equal(t, ModelQuotaSourceProject, usages[0].Source)
	require.Equal(t, []string{"claude-opus-*"}, usages[0].ModelIDs)
	require.Equal(t, []string{"claude-opus-5-5"}, usages[0].ExcludedModelIDs)

	portalCtx := contexts.WithUser(ctx, portalUser)
	portalItems, err := portalSvc.PersonalModelQuotas(portalCtx, proj.ID)
	require.NoError(t, err)
	require.Len(t, portalItems, 1)
	require.Equal(t, "Project Opus 50M", portalItems[0].Label)
	require.Equal(t, []string{"claude-opus-5-5"}, portalItems[0].ExcludedModelIDs)

	// Subcase 2: Key overrides claude-opus-5-5 with 200M/week -> both rules returned, project rule excludes claude-opus-5-5.
	key = client.APIKey.UpdateOne(key).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{{
				Name: "default",
				ModelQuotas: []objects.APIKeyModelQuota{
					{Label: "Key Opus 200M", ModelIDs: []string{"claude-opus-5-5"}, Quota: weeklyQuota(200_000_000)},
				},
			}},
		}).SaveX(ctx)
	key.Edges.Project = proj

	usages, err = quotaSvc.EffectiveModelQuotaUsages(ctx, key)
	require.NoError(t, err)
	require.Len(t, usages, 2)
	require.Equal(t, ModelQuotaSourceAPIKey, usages[0].Source)
	require.NotNil(t, usages[0].ExcludedModelIDs)
	require.Empty(t, usages[0].ExcludedModelIDs)
	require.Equal(t, ModelQuotaSourceProject, usages[1].Source)
	require.Equal(t, []string{"claude-opus-5-5"}, usages[1].ExcludedModelIDs)

	portalItems, err = portalSvc.PersonalModelQuotas(portalCtx, proj.ID)
	require.NoError(t, err)
	require.Len(t, portalItems, 2)
	require.Equal(t, "Key Opus 200M", portalItems[0].Label)
	require.NotNil(t, portalItems[0].ExcludedModelIDs)
	require.Empty(t, portalItems[0].ExcludedModelIDs)
	require.Equal(t, "Project Opus 50M", portalItems[1].Label)
	require.Equal(t, []string{"claude-opus-5-5"}, portalItems[1].ExcludedModelIDs)

	// Subcase 3: Project only authorizes ["claude-opus-5-5", "gemini-4-neon"] ->
	// all authorized models matching claude-opus-* are covered by key override, so portal omits the project rule.
	oneOpusModel := []string{"claude-opus-5-5", "gemini-4-neon"}
	client.Project.UpdateOne(proj).SetProfiles(&objects.ProjectProfiles{
		ActiveProfile: "default",
		Profiles: []objects.ProjectProfile{{
			Name:       "default",
			ChannelIDs: []int{1},
			ModelIDs:   &oneOpusModel,
			ModelQuotas: []objects.APIKeyModelQuota{{
				Label:    "Project Opus 50M",
				ModelIDs: []string{"claude-opus-*"},
				Quota:    weeklyQuota(50_000_000),
			}},
		}},
	}).SaveX(ctx)

	portalItems, err = portalSvc.PersonalModelQuotas(portalCtx, proj.ID)
	require.NoError(t, err)
	require.Len(t, portalItems, 1)
	require.Equal(t, "Key Opus 200M", portalItems[0].Label)

	// Switching key rule to unlimited: true when only claude-opus-5-5 is authorized -> portal returns [].
	client.APIKey.UpdateOne(key).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "default",
			Profiles: []objects.APIKeyProfile{{
				Name: "default",
				ModelQuotas: []objects.APIKeyModelQuota{
					{ModelIDs: []string{"claude-opus-5-5"}, Unlimited: true},
				},
			}},
		}).SaveX(ctx)

	portalItems, err = portalSvc.PersonalModelQuotas(portalCtx, proj.ID)
	require.NoError(t, err)
	require.Empty(t, portalItems)
}
