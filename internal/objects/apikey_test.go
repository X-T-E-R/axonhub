package objects

import (
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAndProjectProfilesClone_DeepCopiesModelQuotas(t *testing.T) {
	expires := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	cost := decimal.RequireFromString("12.50")
	boostCost := decimal.RequireFromString("5.00")

	srcKeyProfiles := &APIKeyProfiles{
		ActiveProfile: "default",
		Profiles: []APIKeyProfile{
			{
				Name:     "default",
				ModelIDs: []string{"claude-opus-5-5"},
				Quota: &APIKeyQuota{
					Requests:    lo.ToPtr(int64(100)),
					TotalTokens: lo.ToPtr(int64(1000000)),
					Cost:        &cost,
					TokenWeights: &APIKeyQuotaTokenWeights{
						Input:      lo.ToPtr(1.0),
						Output:     lo.ToPtr(5.0),
						CacheRead:  lo.ToPtr(0.1),
						CacheWrite: lo.ToPtr(1.25),
					},
					Period: APIKeyQuotaPeriod{
						Type: APIKeyQuotaPeriodTypeCalendarDuration,
						CalendarDuration: &APIKeyQuotaCalendarDuration{
							Unit: APIKeyQuotaCalendarDurationUnitWeek,
						},
					},
				},
				ModelQuotas: []APIKeyModelQuota{
					{
						Label:    "Opus Weekly",
						Mode:     APIKeyQuotaModeEnforce,
						ModelIDs: []string{"claude-opus-*"},
						Quota: &APIKeyQuota{
							TotalTokens: lo.ToPtr(int64(50000000)),
							TokenWeights: &APIKeyQuotaTokenWeights{
								Input:  lo.ToPtr(1.0),
								Output: lo.ToPtr(4.0),
							},
							Period: APIKeyQuotaPeriod{
								Type: APIKeyQuotaPeriodTypeCalendarDuration,
								CalendarDuration: &APIKeyQuotaCalendarDuration{
									Unit: APIKeyQuotaCalendarDurationUnitWeek,
								},
							},
						},
						Boost: &APIKeyQuotaBoost{
							TotalTokens: lo.ToPtr(int64(10000000)),
							Cost:        &boostCost,
							ExpiresAt:   &expires,
						},
					},
				},
			},
		},
	}

	clonedKey := srcKeyProfiles.Clone()
	require.NotNil(t, clonedKey)

	// Mutate every nested slice/pointer on the clone and verify source is untouched.
	clonedKey.Profiles[0].ModelQuotas[0].ModelIDs[0] = "mutated"
	*clonedKey.Profiles[0].ModelQuotas[0].Quota.TotalTokens = 1
	*clonedKey.Profiles[0].ModelQuotas[0].Quota.TokenWeights.Output = 99
	*clonedKey.Profiles[0].ModelQuotas[0].Boost.TotalTokens = 2
	*clonedKey.Profiles[0].ModelQuotas[0].Boost.Cost = decimal.RequireFromString("999")
	*clonedKey.Profiles[0].ModelQuotas[0].Boost.ExpiresAt = expires.Add(24 * time.Hour)
	*clonedKey.Profiles[0].Quota.TokenWeights.CacheRead = 9.9

	require.Equal(t, "claude-opus-*", srcKeyProfiles.Profiles[0].ModelQuotas[0].ModelIDs[0])
	require.Equal(t, int64(50000000), *srcKeyProfiles.Profiles[0].ModelQuotas[0].Quota.TotalTokens)
	require.Equal(t, 4.0, *srcKeyProfiles.Profiles[0].ModelQuotas[0].Quota.TokenWeights.Output)
	require.Equal(t, int64(10000000), *srcKeyProfiles.Profiles[0].ModelQuotas[0].Boost.TotalTokens)
	require.True(t, srcKeyProfiles.Profiles[0].ModelQuotas[0].Boost.Cost.Equal(decimal.RequireFromString("5.00")))
	require.True(t, srcKeyProfiles.Profiles[0].ModelQuotas[0].Boost.ExpiresAt.Equal(expires))
	require.Equal(t, 0.1, *srcKeyProfiles.Profiles[0].Quota.TokenWeights.CacheRead)

	// ProjectProfiles.Clone deep copy isolation.
	modelIDs := []string{"claude-opus-5-5", "gemini-4-neon"}
	srcProjProfiles := &ProjectProfiles{
		ActiveProfile: "team",
		Profiles: []ProjectProfile{
			{
				Name:        "team",
				ChannelIDs:  []int{1, 2},
				ModelIDs:    &modelIDs,
				ModelQuotas: srcKeyProfiles.Profiles[0].ModelQuotas,
			},
		},
	}

	clonedProj := srcProjProfiles.Clone()
	require.NotNil(t, clonedProj)
	clonedProj.Profiles[0].ChannelIDs[0] = 99
	(*clonedProj.Profiles[0].ModelIDs)[0] = "changed"
	clonedProj.Profiles[0].ModelQuotas[0].ModelIDs[0] = "changed-glob"
	*clonedProj.Profiles[0].ModelQuotas[0].Quota.TotalTokens = 7

	require.Equal(t, 1, srcProjProfiles.Profiles[0].ChannelIDs[0])
	require.Equal(t, "claude-opus-5-5", (*srcProjProfiles.Profiles[0].ModelIDs)[0])
	require.Equal(t, "claude-opus-*", srcProjProfiles.Profiles[0].ModelQuotas[0].ModelIDs[0])
	require.Equal(t, int64(50000000), *srcProjProfiles.Profiles[0].ModelQuotas[0].Quota.TotalTokens)
}
