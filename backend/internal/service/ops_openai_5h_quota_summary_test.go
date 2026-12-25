//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubOpenAI5hQuotaAccountRepo struct {
	AccountRepository
	allAccounts   []Account
	groupAccounts map[int64][]Account
	listAllCalls  int
	listGrpCalls  int
	lastGroupID   int64
	lastPlatform  string
}

func (r *stubOpenAI5hQuotaAccountRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]Account, error) {
	r.listAllCalls++
	r.lastPlatform = platform
	return r.allAccounts, nil
}

func (r *stubOpenAI5hQuotaAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]Account, error) {
	r.listGrpCalls++
	r.lastGroupID = groupID
	r.lastPlatform = platform
	return r.groupAccounts[groupID], nil
}

func TestComputeOpenAI5hQuotaSummary_NormalExpiredAndUncollected(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	reset1 := now.Add(90 * time.Minute)
	reset2 := now.Add(30 * time.Minute)
	expiredReset := now.Add(-5 * time.Minute)

	accounts := []Account{
		{
			ID:          1,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 20.0, // 80% remaining -> 0.8
				"codex_5h_reset_at":     reset1.Format(time.RFC3339),
			},
		},
		{
			ID:          2,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 65.0, // 35% remaining -> 0.35
				"codex_5h_reset_at":     reset2.Format(time.RFC3339),
			},
		},
		{
			ID:          3,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				// Expired reset_at -> treated as freshly reset (100% remaining -> 1.0),
				// and expired timestamp must NOT become nearest_5h_reset_at.
				"codex_5h_used_percent": 95.0,
				"codex_5h_reset_at":     expiredReset.Format(time.RFC3339),
			},
		},
		{
			ID:          4,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				// Clamping check: >100% used clamps to 0% remaining.
				"codex_5h_used_percent": 120.0,
				"codex_5h_reset_at":     now.Add(2 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID:          5,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       map[string]any{}, // Missing 5h field -> uncollected
		},
	}

	summary := computeOpenAI5hQuotaSummary(accounts, OpsOpenAIAccountQuotaAutoPauseSettings{}, now)
	require.NotNil(t, summary)
	require.Equal(t, 5, summary.SchedulableAccounts)
	require.Equal(t, 4, summary.CollectedAccounts)
	require.Equal(t, 1, summary.UncollectedAccounts)
	// 0.8 + 0.35 + 1.0 + 0.0 = 2.15
	require.InDelta(t, 2.15, summary.Remaining5hWindows, 1e-6)
	// Avg over 4 collected accounts (NOT 5): 2.15 / 4 * 100 = 53.75%
	require.InDelta(t, 53.75, summary.Avg5hRemainingPercent, 1e-6)
	require.NotNil(t, summary.Nearest5hResetAt)
	require.Equal(t, reset2, *summary.Nearest5hResetAt)
}

func TestComputeOpenAI5hQuotaSummary_RelativeResetAfterSecondsFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	updatedAt := now.Add(-10 * time.Minute)
	expectedReset := updatedAt.Add(3600 * time.Second) // now + 50m

	accounts := []Account{
		{
			ID:          1,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent":        40.0, // 60% remaining
				"codex_5h_reset_after_seconds": 3600,
				"codex_usage_updated_at":       updatedAt.Format(time.RFC3339),
			},
		},
		{
			ID:          2,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent":        90.0,
				"codex_5h_reset_after_seconds": 300, // updatedAt + 5m = now - 5m (expired -> 100%)
				"codex_usage_updated_at":       updatedAt.Format(time.RFC3339),
			},
		},
	}

	summary := computeOpenAI5hQuotaSummary(accounts, OpsOpenAIAccountQuotaAutoPauseSettings{}, now)
	require.Equal(t, 2, summary.SchedulableAccounts)
	require.Equal(t, 2, summary.CollectedAccounts)
	require.Equal(t, 0, summary.UncollectedAccounts)
	require.InDelta(t, 1.6, summary.Remaining5hWindows, 1e-6)
	require.InDelta(t, 80.0, summary.Avg5hRemainingPercent, 1e-6)
	require.NotNil(t, summary.Nearest5hResetAt)
	require.Equal(t, expectedReset, *summary.Nearest5hResetAt)
}

func TestComputeOpenAI5hQuotaSummary_ExcludesUnschedulable7dFullAndAutoPaused(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	future := now.Add(1 * time.Hour)
	past := now.Add(-1 * time.Hour)

	accounts := []Account{
		// Eligible account #1
		{
			ID:          1,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 30.0, // 0.7
				"codex_5h_reset_at":     future.Format(time.RFC3339),
				"codex_7d_used_percent": 50.0,
				"codex_7d_reset_at":     now.Add(48 * time.Hour).Format(time.RFC3339),
			},
		},
		// Eligible account #2: 7d used is 100% BUT 7d reset_at already expired -> still schedulable!
		{
			ID:          2,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 50.0, // 0.5
				"codex_5h_reset_at":     now.Add(2 * time.Hour).Format(time.RFC3339),
				"codex_7d_used_percent": 100.0,
				"codex_7d_reset_at":     past.Format(time.RFC3339),
			},
		},
		// Eligible account #3: global 7d auto-pause is 0.9, but per-account disabled -> still schedulable!
		{
			ID:          3,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent":  20.0, // 0.8
				"codex_5h_reset_at":      now.Add(3 * time.Hour).Format(time.RFC3339),
				"codex_7d_used_percent":  92.0,
				"codex_7d_reset_at":      now.Add(48 * time.Hour).Format(time.RFC3339),
				"auto_pause_7d_disabled": true,
			},
		},
		// Excluded: schedulable=false
		{
			ID:          10,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: false,
			Extra:       map[string]any{"codex_5h_used_percent": 0.0},
		},
		// Excluded: status=error
		{
			ID:          11,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusError,
			Schedulable: true,
			Extra:       map[string]any{"codex_5h_used_percent": 0.0},
		},
		// Excluded: temp unschedulable active
		{
			ID:                     12,
			Platform:               PlatformOpenAI,
			Type:                   AccountTypeOAuth,
			Status:                 StatusActive,
			Schedulable:            true,
			TempUnschedulableUntil: &future,
			Extra:                  map[string]any{"codex_5h_used_percent": 0.0},
		},
		// Excluded: rate limited
		{
			ID:               13,
			Platform:         PlatformOpenAI,
			Type:             AccountTypeOAuth,
			Status:           StatusActive,
			Schedulable:      true,
			RateLimitResetAt: &future,
			Extra:            map[string]any{"codex_5h_used_percent": 0.0},
		},
		// Excluded: 7d quota full (100% active)
		{
			ID:          14,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 10.0,
				"codex_7d_used_percent": 100.0,
				"codex_7d_reset_at":     now.Add(24 * time.Hour).Format(time.RFC3339),
			},
		},
		// Excluded: auto-paused by global 7d threshold (0.9)
		{
			ID:          15,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent": 10.0,
				"codex_7d_used_percent": 91.0,
				"codex_7d_reset_at":     now.Add(24 * time.Hour).Format(time.RFC3339),
			},
		},
		// Excluded: auto-paused by per-account 5h threshold (0.85)
		{
			ID:          16,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"codex_5h_used_percent":   86.0,
				"codex_5h_reset_at":       future.Format(time.RFC3339),
				"auto_pause_5h_threshold": 0.85,
			},
		},
		// Excluded: non-OpenAI platform
		{
			ID:          17,
			Platform:    PlatformAnthropic,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       map[string]any{"codex_5h_used_percent": 0.0},
		},
		// Excluded: Spark shadow account
		{
			ID:             18,
			Platform:       PlatformOpenAI,
			Type:           AccountTypeOAuth,
			Status:         StatusActive,
			Schedulable:    true,
			QuotaDimension: QuotaDimensionSpark,
			Extra:          map[string]any{"codex_5h_used_percent": 0.0},
		},
	}

	autoPause := OpsOpenAIAccountQuotaAutoPauseSettings{
		DefaultThreshold7d: 0.9,
	}

	summary := computeOpenAI5hQuotaSummary(accounts, autoPause, now)
	require.Equal(t, 3, summary.SchedulableAccounts)
	require.Equal(t, 3, summary.CollectedAccounts)
	require.Equal(t, 0, summary.UncollectedAccounts)
	// 0.7 + 0.5 + 0.8 = 2.0
	require.InDelta(t, 2.0, summary.Remaining5hWindows, 1e-6)
	require.InDelta(t, 66.67, summary.Avg5hRemainingPercent, 1e-6)
	require.NotNil(t, summary.Nearest5hResetAt)
	require.Equal(t, future, *summary.Nearest5hResetAt)
}

func TestOpsServiceGetOpenAI5hQuotaSummary_GroupAndPlatformFilters(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	groupID := int64(42)

	repo := &stubOpenAI5hQuotaAccountRepo{
		allAccounts: []Account{
			{
				ID:          1,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				Extra: map[string]any{
					"codex_5h_used_percent": 10.0,
					"codex_5h_reset_at":     now.Add(2 * time.Hour).Format(time.RFC3339),
				},
			},
			{
				ID:          2,
				Platform:    PlatformOpenAI,
				Status:      StatusActive,
				Schedulable: true,
				Extra: map[string]any{
					"codex_5h_used_percent": 50.0,
					"codex_5h_reset_at":     now.Add(1 * time.Hour).Format(time.RFC3339),
				},
			},
		},
		groupAccounts: map[int64][]Account{
			groupID: {
				{
					ID:          2,
					Platform:    PlatformOpenAI,
					Status:      StatusActive,
					Schedulable: true,
					Extra: map[string]any{
						"codex_5h_used_percent": 50.0,
						"codex_5h_reset_at":     now.Add(1 * time.Hour).Format(time.RFC3339),
					},
				},
			},
		},
	}

	svc := &OpsService{accountRepo: repo}

	// All OpenAI accounts
	allSummary, err := svc.GetOpenAI5hQuotaSummary(context.Background(), "", nil)
	require.NoError(t, err)
	require.Equal(t, 1, repo.listAllCalls)
	require.Equal(t, PlatformOpenAI, repo.lastPlatform)
	require.Equal(t, 2, allSummary.SchedulableAccounts)
	require.InDelta(t, 1.4, allSummary.Remaining5hWindows, 1e-6)

	// Filtered by group_id
	groupSummary, err := svc.GetOpenAI5hQuotaSummary(context.Background(), "openai", &groupID)
	require.NoError(t, err)
	require.Equal(t, 1, repo.listGrpCalls)
	require.Equal(t, groupID, repo.lastGroupID)
	require.Equal(t, 1, groupSummary.SchedulableAccounts)
	require.InDelta(t, 0.5, groupSummary.Remaining5hWindows, 1e-6)

	// Non-OpenAI platform filter short-circuits without DB queries
	anthropicSummary, err := svc.GetOpenAI5hQuotaSummary(context.Background(), PlatformAnthropic, nil)
	require.NoError(t, err)
	require.Equal(t, 1, repo.listAllCalls)
	require.Equal(t, 1, repo.listGrpCalls)
	require.Equal(t, 0, anthropicSummary.SchedulableAccounts)
	require.Equal(t, 0.0, anthropicSummary.Remaining5hWindows)
}

func TestOpsAlertEvaluator_OpenAI5hRemainingWindowsMetricAndThreshold(t *testing.T) {
	t.Parallel()

	groupID := int64(7)
	var capturedGroupID *int64

	opsService := &OpsService{
		getOpenAI5hQuotaSummary: func(_ context.Context, _ string, gID *int64) (*OpsOpenAI5hQuotaSummary, error) {
			capturedGroupID = gID
			return &OpsOpenAI5hQuotaSummary{
				Remaining5hWindows:    4.5,
				SchedulableAccounts:   6,
				CollectedAccounts:     5,
				UncollectedAccounts:   1,
				Avg5hRemainingPercent: 90.0,
			}, nil
		},
	}

	evaluator := &OpsAlertEvaluatorService{
		opsService: opsService,
		opsRepo:    &stubOpsRepo{overview: &OpsDashboardOverview{}},
	}

	rule := &OpsAlertRule{
		ID:               101,
		Name:             "OpenAI 5h low headroom",
		MetricType:       "openai_5h_remaining_windows",
		Operator:         "<",
		Threshold:        6.0,
		WindowMinutes:    1,
		SustainedMinutes: 1,
		Severity:         "P1",
		Enabled:          true,
		Filters: map[string]any{
			"group_id": float64(groupID),
		},
	}

	platform, parsedGroupID, _ := parseOpsAlertRuleScope(rule.Filters)
	now := time.Now().UTC()
	val, ok := evaluator.computeRuleMetric(context.Background(), rule, nil, now.Add(-time.Minute), now, platform, parsedGroupID)
	require.True(t, ok)
	require.InDelta(t, 4.5, val, 1e-6)
	require.NotNil(t, capturedGroupID)
	require.Equal(t, groupID, *capturedGroupID)
	require.True(t, compareMetric(val, rule.Operator, rule.Threshold))
	require.False(t, compareMetric(7.2, rule.Operator, rule.Threshold))

	// All-uncollected pool must not trigger false alarm (ok=false).
	opsService.getOpenAI5hQuotaSummary = func(_ context.Context, _ string, _ *int64) (*OpsOpenAI5hQuotaSummary, error) {
		return &OpsOpenAI5hQuotaSummary{
			Remaining5hWindows:  0,
			SchedulableAccounts: 3,
			CollectedAccounts:   0,
			UncollectedAccounts: 3,
		}, nil
	}
	_, ok = evaluator.computeRuleMetric(context.Background(), rule, nil, now.Add(-time.Minute), now, "", nil)
	require.False(t, ok)

	// Zero schedulable accounts truly has 0 remaining windows -> ok=true and breaches `< 6`.
	opsService.getOpenAI5hQuotaSummary = func(_ context.Context, _ string, _ *int64) (*OpsOpenAI5hQuotaSummary, error) {
		return &OpsOpenAI5hQuotaSummary{
			Remaining5hWindows:  0,
			SchedulableAccounts: 0,
			CollectedAccounts:   0,
			UncollectedAccounts: 0,
		}, nil
	}
	val, ok = evaluator.computeRuleMetric(context.Background(), rule, nil, now.Add(-time.Minute), now, "", nil)
	require.True(t, ok)
	require.Equal(t, 0.0, val)
	require.True(t, compareMetric(val, rule.Operator, rule.Threshold))
}
