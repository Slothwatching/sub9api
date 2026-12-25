package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

// OpsOpenAI5hQuotaSummary aggregates real-time remaining 5-hour Codex quota windows
// across currently schedulable OpenAI accounts without making any upstream HTTP calls.
// Sub9API D171.
type OpsOpenAI5hQuotaSummary struct {
	Remaining5hWindows    float64    `json:"remaining_5h_windows"`
	SchedulableAccounts   int        `json:"schedulable_accounts"`
	CollectedAccounts     int        `json:"collected_accounts"`
	UncollectedAccounts   int        `json:"uncollected_accounts"`
	Avg5hRemainingPercent float64    `json:"avg_5h_remaining_percent"`
	Nearest5hResetAt      *time.Time `json:"nearest_5h_reset_at,omitempty"`
	CollectedAt           time.Time  `json:"collected_at"`
}

// GetOpenAI5hQuotaSummary calculates the aggregated 5-hour quota headroom across
// currently schedulable OpenAI accounts, optionally filtered by group_id.
// If platformFilter is explicitly set to a non-OpenAI platform, an empty summary is returned.
func (s *OpsService) GetOpenAI5hQuotaSummary(
	ctx context.Context,
	platformFilter string,
	groupIDFilter *int64,
) (*OpsOpenAI5hQuotaSummary, error) {
	if s == nil {
		return nil, errors.New("ops service is nil")
	}
	if err := s.RequireMonitoringEnabled(ctx); err != nil {
		return nil, err
	}
	if s.getOpenAI5hQuotaSummary != nil {
		return s.getOpenAI5hQuotaSummary(ctx, platformFilter, groupIDFilter)
	}

	now := time.Now().UTC()
	platform := strings.TrimSpace(platformFilter)
	if platform != "" && !strings.EqualFold(platform, PlatformOpenAI) {
		return &OpsOpenAI5hQuotaSummary{
			CollectedAt: now,
		}, nil
	}

	if s.accountRepo == nil {
		return &OpsOpenAI5hQuotaSummary{
			CollectedAt: now,
		}, nil
	}

	var (
		accounts []Account
		err      error
	)
	if groupIDFilter != nil && *groupIDFilter > 0 {
		accounts, err = s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupIDFilter, PlatformOpenAI)
	} else {
		accounts, err = s.accountRepo.ListSchedulableByPlatform(ctx, PlatformOpenAI)
	}
	if err != nil {
		return nil, err
	}

	return computeOpenAI5hQuotaSummary(accounts, s.getOpenAIQuotaAutoPauseSettingsForOps(), now), nil
}

func (s *OpsService) getOpenAIQuotaAutoPauseSettingsForOps() OpsOpenAIAccountQuotaAutoPauseSettings {
	if s == nil {
		return OpsOpenAIAccountQuotaAutoPauseSettings{}
	}
	if snapshot := s.runtimeSettings.Load(); snapshot != nil {
		return snapshot.advanced.OpenAIAccountQuotaAutoPause
	}
	return OpsOpenAIAccountQuotaAutoPauseSettings{}
}

func computeOpenAI5hQuotaSummary(
	accounts []Account,
	autoPauseSettings OpsOpenAIAccountQuotaAutoPauseSettings,
	now time.Time,
) *OpsOpenAI5hQuotaSummary {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	summary := &OpsOpenAI5hQuotaSummary{
		CollectedAt: now,
	}
	if len(accounts) == 0 {
		return summary
	}

	seen := make(map[int64]struct{}, len(accounts))
	var (
		remainingWindowsSum float64
		nearestResetAt      *time.Time
	)

	for i := range accounts {
		acc := &accounts[i]
		if acc.ID > 0 {
			if _, exists := seen[acc.ID]; exists {
				continue
			}
			seen[acc.ID] = struct{}{}
		}

		if !isOpenAIAccountSchedulableFor5hQuotaSummary(acc, autoPauseSettings, now) {
			continue
		}

		summary.SchedulableAccounts++

		usedPercent, hasUsed := resolveAccountExtraNumber(acc.Extra, "codex_5h_used_percent")
		if !hasUsed || math.IsNaN(usedPercent) || math.IsInf(usedPercent, 0) {
			summary.UncollectedAccounts++
			continue
		}

		summary.CollectedAccounts++

		resetAt, hasResetAt := openAICodexWindowResetAt(acc.Extra, "5h")
		if hasResetAt && !now.Before(resetAt) {
			// Window reset time has already elapsed; treat as freshly reset (100% remaining)
			// and do not include the expired timestamp in nearest_5h_reset_at.
			remainingWindowsSum += 1.0
			continue
		}

		remainingPercent := 100.0 - usedPercent
		if remainingPercent < 0 {
			remainingPercent = 0
		} else if remainingPercent > 100 {
			remainingPercent = 100
		}
		remainingWindowsSum += remainingPercent / 100.0

		if hasResetAt && resetAt.After(now) {
			candidate := resetAt.UTC()
			if nearestResetAt == nil || candidate.Before(*nearestResetAt) {
				nearestResetAt = &candidate
			}
		}
	}

	summary.Remaining5hWindows = math.Round(remainingWindowsSum*10000) / 10000
	if summary.CollectedAccounts > 0 {
		avgPercent := (remainingWindowsSum / float64(summary.CollectedAccounts)) * 100.0
		summary.Avg5hRemainingPercent = math.Round(avgPercent*100) / 100
	}
	summary.Nearest5hResetAt = nearestResetAt
	return summary
}

func isOpenAIAccountSchedulableFor5hQuotaSummary(
	account *Account,
	autoPauseSettings OpsOpenAIAccountQuotaAutoPauseSettings,
	now time.Time,
) bool {
	if account == nil || !account.IsOpenAI() {
		return false
	}
	// Spark shadow accounts track an independent quota dimension; exclude them
	// from standard OpenAI 5h pool capacity to avoid double-counting or mixing pools.
	if account.QuotaDimensionOrDefault() == QuotaDimensionSpark {
		return false
	}
	if !isAccountSchedulableAt(account, now) {
		return false
	}
	if isOpenAI7dQuotaExhaustedForSummary(account, now) {
		return false
	}
	if isOpenAIAccountAutoPausedPure(account, autoPauseSettings, now) {
		return false
	}
	return true
}

// isAccountSchedulableAt mirrors Account.IsSchedulable() with an injectable clock
// so unit tests can assert deterministic boundary behavior without mutating scheduling logic.
func isAccountSchedulableAt(a *Account, now time.Time) bool {
	if a == nil || !a.IsActive() || !a.Schedulable {
		return false
	}
	if a.AutoPauseOnExpired && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
		return false
	}
	if a.OverloadUntil != nil && now.Before(*a.OverloadUntil) {
		return false
	}
	if a.RateLimitResetAt != nil && now.Before(*a.RateLimitResetAt) {
		return false
	}
	if a.TempUnschedulableUntil != nil && now.Before(*a.TempUnschedulableUntil) {
		return false
	}
	if a.SupportsAccountQuota() && a.IsQuotaExceeded() {
		return false
	}
	return true
}

func isOpenAI7dQuotaExhaustedForSummary(account *Account, now time.Time) bool {
	if account == nil {
		return false
	}
	utilization7d, ok := resolveOpenAIQuotaUtilization(account.Extra, "7d", now)
	return ok && utilization7d >= 1.0
}

// isOpenAIAccountAutoPausedPure mirrors shouldAutoPauseOpenAIAccountByQuota without
// triggering scheduler side effects (such as auto-reset notifications).
func isOpenAIAccountAutoPausedPure(
	account *Account,
	globalSettings OpsOpenAIAccountQuotaAutoPauseSettings,
	now time.Time,
) bool {
	if account == nil || !account.IsOpenAI() {
		return false
	}

	resolveThresholds := func() (float64, float64) {
		threshold5h, _ := resolveAccountExtraNumber(account.Extra, "auto_pause_5h_threshold")
		threshold7d, _ := resolveAccountExtraNumber(account.Extra, "auto_pause_7d_threshold")
		threshold5h = clamp01(threshold5h)
		threshold7d = clamp01(threshold7d)
		if threshold5h <= 0 {
			threshold5h = clamp01(globalSettings.DefaultThreshold5h)
		}
		if threshold7d <= 0 {
			threshold7d = clamp01(globalSettings.DefaultThreshold7d)
		}
		return threshold5h, threshold7d
	}

	disabled5h := resolveAccountExtraBool(account.Extra, "auto_pause_5h_disabled")
	disabled7d := resolveAccountExtraBool(account.Extra, "auto_pause_7d_disabled")

	if config := ResolveOpenAIAutoResetCreditConfig(account); config.Enabled {
		utilization5h, has5h := resolveOpenAIQuotaUtilization(account.Extra, "5h", now)
		utilization7d, has7d := resolveOpenAIQuotaUtilization(account.Extra, "7d", now)
		if !config.Disabled5h && has5h && utilization5h >= config.Threshold5h {
			return true
		}
		if !config.Disabled7d && has7d && utilization7d >= config.Threshold7d {
			return true
		}

		pause5h, pause7d := resolveThresholds()
		pauseReached5h := !disabled5h && pause5h > 0 && has5h && utilization5h >= pause5h
		pauseReached7d := !disabled7d && pause7d > 0 && has7d && utilization7d >= pause7d
		if pauseReached5h && config.Disabled5h {
			return true
		}
		if pauseReached7d && config.Disabled7d {
			return true
		}
		if pauseReached5h || pauseReached7d {
			state := openAIAutoResetStateFromExtra(account.Extra)
			if state != nil && state.Status == OpenAIAutoResetStatusAvailable && state.AvailableCount > 0 && !openAIAutoResetStateStale(state, now) {
				return false
			}
			return true
		}
		return false
	}

	threshold5h, threshold7d := resolveThresholds()
	if !disabled5h && threshold5h > 0 {
		if utilization, ok := resolveOpenAIQuotaUtilization(account.Extra, "5h", now); ok && utilization >= threshold5h {
			return true
		}
	}
	if !disabled7d && threshold7d > 0 {
		if utilization, ok := resolveOpenAIQuotaUtilization(account.Extra, "7d", now); ok && utilization >= threshold7d {
			return true
		}
	}
	return false
}
