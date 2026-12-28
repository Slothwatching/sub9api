//go:build unit

package service

import (
	"context"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionUpgradeCredit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		principal   int64
		remaining   time.Duration
		used, limit float64
		want        int64
	}{
		{"monthly bounds", 12000, 27 * 24 * time.Hour, 30, 100, 8400},
		{"time bounds", 12000, 15 * 24 * time.Hour, 10, 100, 6000},
		{"truncate fractional cent", 10001, upgradePeriod, 1, 3, 6667},
		{"do not round up", 12000, upgradePeriod - time.Nanosecond, 0, 100, 11999},
		{"decimal usage", 12000, upgradePeriod, 0.7, 1, 3600},
		{"no principal", 0, upgradePeriod, 0, 100, 0},
		{"exhausted", 12000, upgradePeriod, 100, 100, 0},
		{"invalid usage", 12000, upgradePeriod, -1, 100, 0},
		{"missing limit", 12000, upgradePeriod, 0, 0, 0},
		{"nonfinite", 12000, upgradePeriod, 0, math.Inf(1), 0},
		{"expired", 12000, 0, 0, 100, 0},
		{"prepaid renewal", 12000, upgradePeriod + time.Hour, 0, 100, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, upgradeCredit(tc.principal, tc.remaining, tc.used, tc.limit))
		})
	}
}

func TestPaymentPartialRefundOneCentBelowFull(t *testing.T) {
	require.Equal(t, 148.91, calculateGatewayRefundAmount(146, 148.92, 145.99, "CNY"))
	require.Equal(t, 148.92, calculateGatewayRefundAmount(146, 148.92, 146, "CNY"))
}

func TestPaymentRefundMissingReferenceLeavesOrderAndFundsAlone(t *testing.T) {
	ctx := context.Background()
	c := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, c, "no-refund-reference")
	o = c.PaymentOrder.UpdateOneID(o.ID).SetPaymentTradeNo("").SaveX(ctx)
	s := &PaymentService{entClient: c}
	_, _, err := s.PrepareRefund(ctx, o.ID, 0, "missing", true, true)
	require.Equal(t, "REFUND_TRADE_REQUIRED", infraerrors.Reason(err))
	_, err = s.ExecuteRefund(ctx, &RefundPlan{OrderID: o.ID, Order: o, DeductionType: payment.DeductionTypeBalance, BalanceToDeduct: 100})
	require.Equal(t, "REFUND_TRADE_REQUIRED", infraerrors.Reason(err))
	require.Equal(t, OrderStatusCompleted, c.PaymentOrder.GetX(ctx, o.ID).Status)
	require.Zero(t, countRefundAuditsForTest(t, ctx, c, o.ID, "REFUND_SUCCESS"))
}

func TestSubscriptionUpgradeRefundCannotRaceAssignment(t *testing.T) {
	ctx := context.Background()
	c := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, c, "upgrade-review-refund")
	q := SubscriptionUpgradeQuote{SourceOrderID: 42, SubscriptionID: 1, SourceGroupID: 2, SourceExpiry: 101, QuotedAt: 100, TargetGroupID: 3, PlanID: 4, Price: 15000, Principal: 8000, Credit: 5000, Due: 10000}
	o = c.PaymentOrder.UpdateOneID(o.ID).SetOrderType(payment.OrderTypeSubscription).SetSubscriptionDays(30).SetSubscriptionGroupID(3).SetPlanID(4).SetStatus(OrderStatusFailed).SetProviderSnapshot(map[string]any{upgradeKey: q}).SaveX(ctx)
	s := &PaymentService{entClient: c}
	plan, early, err := s.PrepareRefund(ctx, o.ID, 0, "failed", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	require.Equal(t, payment.DeductionTypeNone, plan.DeductionType)
	c.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(o.ID, 10)).SetAction("SUBSCRIPTION_ASSIGNED").SetOperator("system").SetDetail("{}").SaveX(ctx)
	_, err = s.ExecuteRefund(ctx, plan)
	require.Equal(t, "CONFLICT", infraerrors.Reason(err))
	require.Equal(t, OrderStatusFailed, c.PaymentOrder.GetX(ctx, o.ID).Status)
	o.ProviderSnapshot[upgradeKey] = nil
	_, err = readUpgrade(o)
	require.Error(t, err)
}

func TestSubscriptionUpgradeCreditHandlesDSTTerm(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	require.True(t, isThirtyDaySubscriptionTerm(base, base.Add(30*24*time.Hour)))
	require.True(t, isThirtyDaySubscriptionTerm(base, base.AddDate(0, 0, 30)))
	require.False(t, isThirtyDaySubscriptionTerm(base, base.Add(31*24*time.Hour)))

	// Spring-forward 719h term and fall-back 721h term.
	springTerm := 719 * time.Hour
	fallTerm := 721 * time.Hour
	require.Equal(t, int64(12000), upgradeCreditForTerm(12000, springTerm, springTerm, 0, 100))
	require.Equal(t, int64(12000), upgradeCreditForTerm(12000, fallTerm, fallTerm, 0, 100))
	require.Equal(t, int64(11991), upgradeCreditForTerm(12000, 720*time.Hour+30*time.Minute, fallTerm, 0, 100))
	require.Zero(t, upgradeCreditForTerm(12000, fallTerm+time.Minute, fallTerm, 0, 100))

	if loc, err := time.LoadLocation("America/New_York"); err == nil {
		start := time.Date(2026, 3, 1, 12, 0, 0, 0, loc)
		end := start.AddDate(0, 0, 30)
		require.Equal(t, 719*time.Hour, end.Sub(start))
		require.True(t, isThirtyDaySubscriptionTerm(start, end))
	}
}

// Fork-local (D174): test helper retained after upgradeCreditForTerm refactor.
func upgradeCredit(principal int64, remaining time.Duration, used, limit float64) int64 {
	return upgradeCreditForTerm(principal, remaining, upgradePeriod, used, limit)
}
