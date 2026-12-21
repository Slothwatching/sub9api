//go:build integration

package repository

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/ent/apikey"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Fork-local. Popup only builds a redirect to .test; callbacks below are
// synthetic. Exercise real order creation, SQL locks, fulfillment and refunds.
func TestSubscriptionUpgradeCheckout(t *testing.T) {
	t.Setenv("PAYMENT_RESUME_SIGNING_KEY", "fixture-only-local-upgrade-signing-key")
	ctx := context.Background()
	c := integrationEntClient
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	u := c.User.Create().SetEmail("upgrade-" + stamp + "@example.test").SetPasswordHash("fixture").SaveX(ctx)
	old := c.Group.Create().SetName("starter-" + stamp).SetPlatform("openai").SetSubscriptionType("subscription").SetMonthlyLimitUsd(100).SetWeeklyLimitUsd(30).SaveX(ctx)
	next := c.Group.Create().SetName("standard-" + stamp).SetPlatform("openai").SetSubscriptionType("subscription").SetMonthlyLimitUsd(200).SetWeeklyLimitUsd(60).SaveX(ctx)
	top := c.Group.Create().SetName("pro-" + stamp).SetPlatform("openai").SetSubscriptionType("subscription").SetMonthlyLimitUsd(500).SetWeeklyLimitUsd(150).SaveX(ctx)
	starter := c.SubscriptionPlan.Create().SetName("starter").SetGroupID(old.ID).SetPrice(120).SaveX(ctx)
	standard := c.SubscriptionPlan.Create().SetName("standard").SetGroupID(next.ID).SetPrice(230).SaveX(ctx)
	pro := c.SubscriptionPlan.Create().SetName("pro").SetGroupID(top.ID).SetPrice(460).SaveX(ctx)
	instance := c.PaymentProviderInstance.Create().SetProviderKey(payment.TypeEasyPay).SetConfig(`{"pid":"local-test","pkey":"local-test-only","apiBase":"https://payments.example.test","notifyUrl":"https://site.example.test/notify","returnUrl":"https://site.example.test/return","paymentMode":"popup"}`).SetSupportedTypes("alipay").SetPaymentMode("popup").SetRefundEnabled(true).SaveX(ctx)
	t.Cleanup(func() {
		clean := mixins.SkipSoftDelete(context.Background())
		for _, id := range c.PaymentOrder.Query().Where(paymentorder.UserIDEQ(u.ID)).IDsX(clean) {
			c.PaymentAuditLog.Delete().Where(paymentauditlog.OrderIDEQ(fmt.Sprint(id))).ExecX(clean)
		}
		c.PaymentOrder.Delete().Where(paymentorder.UserIDEQ(u.ID)).ExecX(clean)
		c.APIKey.Delete().Where(apikey.UserIDEQ(u.ID)).ExecX(clean)
		c.UserSubscription.Delete().Where(usersubscription.UserIDEQ(u.ID)).ExecX(clean)
		for _, id := range []int64{starter.ID, standard.ID, pro.ID} {
			c.SubscriptionPlan.DeleteOneID(id).ExecX(clean)
		}
		for _, id := range []int64{old.ID, next.ID, top.ID} {
			c.Group.DeleteOneID(id).ExecX(clean)
		}
		c.PaymentProviderInstance.DeleteOneID(instance.ID).ExecX(clean)
		c.User.DeleteOneID(u.ID).ExecX(clean)
	})
	settings := &renewalSettings{values: map[string]string{service.SettingPaymentEnabled: "true", service.SettingRechargeFeeRate: "2"}}
	cfg := service.NewPaymentConfigService(c, settings, nil)
	groups := NewGroupRepository(c, integrationDB)
	subs := service.NewSubscriptionService(groups, NewUserSubscriptionRepository(c), nil, c, nil)
	t.Cleanup(subs.Stop)
	svc := service.NewPaymentService(c, payment.NewRegistry(), payment.NewDefaultLoadBalancer(c, nil), nil, subs, cfg, NewUserRepository(c, integrationDB), groups, nil)
	req := service.CreateOrderRequest{UserID: u.ID, PlanID: starter.ID, Amount: 0.01, OrderType: payment.OrderTypeSubscription, PaymentType: "alipay", ClientIP: "127.0.0.1", SrcHost: "https://site.example.test"}
	settle := func(id int64, amount float64) error {
		o := c.PaymentOrder.GetX(ctx, id)
		return svc.HandlePaymentNotification(ctx, &payment.PaymentNotification{Status: payment.NotificationStatusSuccess, OrderID: o.OutTradeNo, TradeNo: fmt.Sprint("test-", id), Amount: amount, Metadata: map[string]string{"pid": "local-test"}}, payment.TypeEasyPay)
	}
	first, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	// A successful callback after provider creation timed out must record paid_at.
	c.PaymentOrder.UpdateOneID(first.OrderID).SetStatus(service.OrderStatusFailed).SaveX(ctx)
	require.NoError(t, settle(first.OrderID, 122.40))
	require.NotNil(t, c.PaymentOrder.GetX(ctx, first.OrderID).PaidAt)
	sub := c.UserSubscription.Query().Where(usersubscription.UserIDEQ(u.ID), usersubscription.GroupIDEQ(old.ID)).OnlyX(ctx)
	key := c.APIKey.Create().SetUserID(u.ID).SetGroupID(old.ID).SetKey("test-" + stamp).SetName("fixture").SetQuota(19).SaveX(ctx)
	c.UserSubscription.UpdateOneID(sub.ID).SetWeeklyUsageUsd(30).SetMonthlyUsageUsd(30).SaveX(ctx)
	_, err = svc.QuoteSubscriptionUpgrade(ctx, u.ID+1, sub.ID, standard.ID)
	require.Error(t, err)
	_, err = svc.QuoteSubscriptionUpgrade(ctx, u.ID, sub.ID, starter.ID)
	require.Error(t, err)
	q, err := svc.QuoteSubscriptionUpgrade(ctx, u.ID, sub.ID, standard.ID)
	require.NoError(t, err)
	require.EqualValues(t, 8400, q.Credit)
	require.EqualValues(t, 14600, q.Due)
	req.PlanID = standard.ID
	altered := *q
	altered.Credit++
	altered.Due--
	req.Upgrade = &altered
	_, err = svc.CreateOrder(ctx, req)
	require.Error(t, err)
	altered = *q
	altered.QuotedAt -= 1000
	_, err = svc.CreateOrder(ctx, req)
	require.Error(t, err)
	req.Upgrade = q
	c.UserSubscription.UpdateOneID(sub.ID).SetMonthlyUsageUsd(31).SaveX(ctx)
	_, err = svc.CreateOrder(ctx, req)
	require.Error(t, err)
	c.UserSubscription.UpdateOneID(sub.ID).SetMonthlyUsageUsd(30).SaveX(ctx)
	// Usage changes after the provider order is created. Retain proof of
	// payment, do not take the old plan, and offer only a full net refund.
	stale, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	c.UserSubscription.UpdateOneID(sub.ID).SetMonthlyUsageUsd(40).SaveX(ctx)
	require.Error(t, settle(stale.OrderID, 148.92))
	failed := c.PaymentOrder.GetX(ctx, stale.OrderID)
	require.NotNil(t, failed.PaidAt)
	require.Equal(t, service.OrderStatusFailed, failed.Status)
	require.Equal(t, old.ID, *c.APIKey.GetX(ctx, key.ID).GroupID)
	require.Equal(t, sub.ExpiresAt, c.UserSubscription.GetX(ctx, sub.ID).ExpiresAt)
	_, _, err = svc.PrepareRefund(ctx, stale.OrderID, 145.99, "partial", false, true)
	require.Error(t, err)
	refund, _, err := svc.PrepareRefund(ctx, stale.OrderID, 0, "unassigned", false, true)
	require.NoError(t, err)
	require.Equal(t, 148.92, refund.GatewayAmount)
	require.Equal(t, payment.DeductionTypeNone, refund.DeductionType)
	// No gateway is contacted. Simulate the terminal state in the fixture.
	c.PaymentOrder.UpdateOneID(stale.OrderID).SetStatus(service.OrderStatusRefunded).SaveX(ctx)
	c.UserSubscription.UpdateOneID(sub.ID).SetMonthlyUsageUsd(30).SaveX(ctx)
	cancelled, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	c.PaymentOrder.UpdateOneID(cancelled.OrderID).SetStatus(service.OrderStatusCancelled).SaveX(ctx)
	prepared, _, err := svc.PrepareRefund(ctx, first.OrderID, 0, "review", false, false)
	require.NoError(t, err)
	require.NotNil(t, prepared)
	var wg sync.WaitGroup
	var ids [2]int64
	var errs [2]error
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, createErr := svc.CreateOrder(ctx, req)
			errs[i] = createErr
			if createErr == nil {
				ids[i] = resp.OrderID
			}
		}()
	}
	wg.Wait()
	require.NotEqual(t, errs[0] == nil, errs[1] == nil, "%v", errs)
	id := ids[0] + ids[1]
	o := c.PaymentOrder.GetX(ctx, id)
	require.Equal(t, 146.0, o.Amount)
	require.Equal(t, 148.92, o.PayAmount)
	require.Error(t, settle(id, 148.91))
	require.Nil(t, c.PaymentOrder.GetX(ctx, id).PaidAt)
	require.Equal(t, old.ID, *c.APIKey.GetX(ctx, key.ID).GroupID)
	require.Equal(t, sub.ExpiresAt, c.UserSubscription.GetX(ctx, sub.ID).ExpiresAt)
	require.NoError(t, settle(id, 148.92))
	require.NoError(t, settle(id, 148.92))
	require.Equal(t, service.OrderStatusCompleted, c.PaymentOrder.GetX(ctx, id).Status)
	require.Equal(t, service.SubscriptionStatusExpired, c.UserSubscription.GetX(ctx, sub.ID).Status)
	moved := c.APIKey.GetX(ctx, key.ID)
	require.Equal(t, key.Key, moved.Key)
	require.Equal(t, key.Quota, moved.Quota)
	require.Equal(t, next.ID, *moved.GroupID)
	granted := c.UserSubscription.Query().Where(usersubscription.UserIDEQ(u.ID), usersubscription.GroupIDEQ(next.ID)).OnlyX(ctx)
	require.Equal(t, 30*24*time.Hour, granted.ExpiresAt.Sub(granted.StartsAt))
	require.Zero(t, granted.WeeklyUsageUsd)
	require.Zero(t, granted.MonthlyUsageUsd)
	_, err = svc.ExecuteRefund(ctx, prepared)
	require.Equal(t, "CONFLICT", infraerrors.Reason(err))
	_, _, err = svc.PrepareRefund(ctx, first.OrderID, 0, "already spent", true, false)
	require.Equal(t, "UPGRADE_CREDIT_USED", infraerrors.Reason(err))
	_, _, err = svc.PrepareRefund(ctx, id, 0, "unsafe deduction", true, true)
	require.Equal(t, "UPGRADE_MANUAL_REVIEW", infraerrors.Reason(err))
	c.UserSubscription.UpdateOneID(granted.ID).SetMonthlyUsageUsd(100).SaveX(ctx)
	again, err := svc.QuoteSubscriptionUpgrade(ctx, u.ID, granted.ID, pro.ID)
	require.NoError(t, err)
	require.EqualValues(t, 11500, again.Credit)
	req.Upgrade = nil
	req.Separate = true
	_, err = svc.CreateOrder(ctx, req)
	require.Error(t, err)
	// Same-group checkout only extends the term; existing usage survives.
	// A multi-term subscription must not be exchanged at a single-term price.
	req.Separate = false
	c.UserSubscription.UpdateOneID(granted.ID).SetWeeklyUsageUsd(60).SaveX(ctx)
	renew, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	require.NoError(t, settle(renew.OrderID, 234.60))
	renewed := c.UserSubscription.GetX(ctx, granted.ID)
	require.Equal(t, granted.ExpiresAt.AddDate(0, 0, 30), renewed.ExpiresAt)
	require.Equal(t, 100.0, renewed.MonthlyUsageUsd)
	require.Equal(t, 60.0, renewed.WeeklyUsageUsd)
	_, err = svc.QuoteSubscriptionUpgrade(ctx, u.ID, granted.ID, pro.ID)
	require.Error(t, err)
	req.Separate = true
	req.PlanID = pro.ID
	extra, err := svc.CreateOrder(ctx, req)
	require.NoError(t, err)
	require.NoError(t, settle(extra.OrderID, 469.20))
	// A delayed payment for the cancelled checkout must not spend credit again.
	require.Error(t, settle(cancelled.OrderID, 148.92))
	require.NotNil(t, c.PaymentOrder.GetX(ctx, cancelled.OrderID).PaidAt)
	require.Equal(t, renewed.ExpiresAt, c.UserSubscription.GetX(ctx, granted.ID).ExpiresAt)
	require.Equal(t, next.ID, *c.APIKey.GetX(ctx, key.ID).GroupID)
	require.True(t, c.UserSubscription.Query().Where(usersubscription.UserIDEQ(u.ID), usersubscription.GroupIDEQ(top.ID)).ExistX(ctx))
}
