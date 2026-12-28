package service

// Fork-local: upgrades are an explicit, net-priced subscription order, not a
// negative recharge, a refund, or an implicit side effect of changing groups.
import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/apikey"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const (
	separateKey        = "separate_subscription"
	upgradeKey         = "subscription_upgrade"
	upgradeConsumedKey = "credited_to_upgrade_order"
	upgradePeriod      = 30 * 24 * time.Hour
)

// SubscriptionUpgradeQuote is returned to the owner only. Its cents, IDs, and
// timestamps are compared to a new server calculation under lock at checkout.
type SubscriptionUpgradeQuote struct {
	SubscriptionID int64   `json:"subscription_id"`
	SourceOrderID  int64   `json:"source_order_id"`
	SourceGroupID  int64   `json:"source_group_id"`
	SourceExpiry   int64   `json:"source_expiry_ms"`
	PlanID         int64   `json:"plan_id"`
	TargetGroupID  int64   `json:"target_group_id"`
	QuotedAt       int64   `json:"quoted_at_ms"`
	Principal      int64   `json:"principal_cents"`
	Price          int64   `json:"price_cents"`
	Credit         int64   `json:"credit_cents"`
	Due            int64   `json:"due_cents"`
	FeeRate        float64 `json:"fee_rate"`
	Signature      string  `json:"signature,omitempty"`
}

// Bind the exact preview (including its time and fee) to this owner. Share
// the existing payment signer, but never issue a resumable checkout token.
func (q SubscriptionUpgradeQuote) signingPayload(uid int64) string {
	q.Signature = ""
	b, _ := json.Marshal(q)
	return fmt.Sprintf("upgrade:v1:%d:%s", uid, b)
}

// PaymentPlanChange exposes only the action, not merchant or quote metadata.
func PaymentPlanChange(o *dbent.PaymentOrder) string {
	if o == nil {
		return ""
	}
	switch {
	case o.ProviderSnapshot[upgradeConsumedKey] != nil:
		return "exchanged"
	case o.ProviderSnapshot[upgradeKey] != nil:
		return "upgrade"
	case o.ProviderSnapshot[separateKey] == true:
		return "separate"
	default:
		return ""
	}
}

func upgradeUnavailable() error {
	return infraerrors.Conflict("UPGRADE_UNAVAILABLE", "Subscription cannot be automatically upgraded. Please request a new quote or contact support.")
}

func isThirtyDaySubscriptionTerm(startsAt, expiresAt time.Time) bool {
	return expiresAt.Sub(startsAt) == upgradePeriod || startsAt.AddDate(0, 0, 30).Equal(expiresAt)
}

func upgradeCredit(principal int64, remaining time.Duration, used, limit float64) int64 {
	return upgradeCreditForTerm(principal, remaining, upgradePeriod, used, limit)
}

func upgradeCreditForTerm(principal int64, remaining, term time.Duration, used, limit float64) int64 {
	if principal <= 0 || term <= 0 || remaining <= 0 || remaining > term || !(used >= 0 && used < limit) || math.IsInf(limit, 0) {
		return 0
	}
	// Truncate only at the end. DivRound could round a fractional cent up.
	amount := decimal.NewFromInt(principal)
	byTime, _ := amount.Mul(decimal.NewFromInt(int64(remaining))).QuoRem(decimal.NewFromInt(int64(term)), 0)
	quota := decimal.NewFromFloat(limit)
	byQuota, _ := amount.Mul(quota.Sub(decimal.NewFromFloat(used))).QuoRem(quota, 0)
	return decimal.Min(byTime, byQuota).IntPart()
}

func readUpgrade(o *dbent.PaymentOrder) (*SubscriptionUpgradeQuote, error) {
	v, ok := o.ProviderSnapshot[upgradeKey]
	if !ok {
		return nil, nil
	}
	var q SubscriptionUpgradeQuote
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &q) != nil || q.SubscriptionID <= 0 || q.SourceOrderID <= 0 ||
		q.SourceGroupID <= 0 || q.SourceExpiry <= q.QuotedAt || q.QuotedAt <= 0 ||
		q.Credit <= 0 || q.Credit > q.Principal || q.Price <= q.Principal || q.Due != q.Price-q.Credit ||
		o.PlanID == nil || *o.PlanID != q.PlanID || o.SubscriptionGroupID == nil ||
		*o.SubscriptionGroupID != q.TargetGroupID || q.SourceGroupID == q.TargetGroupID ||
		o.SubscriptionDays == nil || *o.SubscriptionDays != 30 || o.OrderType != payment.OrderTypeSubscription ||
		decimal.NewFromFloat(o.Amount).Shift(2).Cmp(decimal.NewFromInt(q.Due)) != 0 {
		return nil, upgradeUnavailable()
	}
	return &q, nil
}

func (s *PaymentService) QuoteSubscriptionUpgrade(ctx context.Context, uid, subID, planID int64) (*SubscriptionUpgradeQuote, error) {
	cfg, err := s.configService.GetPaymentConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, infraerrors.Forbidden("PAYMENT_DISABLED", "payment system is disabled")
	}
	info, err := s.SubscriptionRenewalInfo(ctx, uid, cfg)
	if err != nil {
		return nil, err
	}
	if info.ActivationAt != nil || len(info.Scheduled) > 0 {
		return nil, upgradeUnavailable()
	}
	signer := s.paymentResume()
	if !signer.isSigningConfigured() {
		return nil, upgradeUnavailable()
	}
	q, err := calculateUpgrade(ctx, s.entClient, cfg, uid, subID, planID, time.Now().UnixMilli(), false)
	if err != nil {
		return nil, err
	}
	q.Signature = signer.sign(q.signingPayload(uid))
	return q, nil
}

func currentUpgradePlan(p *dbent.SubscriptionPlan, cfg *PaymentConfig) bool {
	policy := cfg.SubscriptionRenewalPolicy
	return p.ForSale && p.Price > 0 && (p.Currency == "" || p.Currency == payment.DefaultPaymentCurrency) && psComputeValidityDays(p.ValidityDays, p.ValidityUnit) == 30 && (policy == nil || !policy.Enabled || containsPlan(policy.ReplacementPlanIDs, p.ID))
}

// Only a single attributable, paid 30-day term is eligible. Never discard an
// early renewal, a manually extended term, or a grandfathered subscription.
func calculateUpgrade(ctx context.Context, c *dbent.Client, cfg *PaymentConfig, uid, subID, planID, at int64, lock bool) (*SubscriptionUpgradeQuote, error) {
	now := time.Now()
	if at > now.UnixMilli() || at < now.Add(-2*time.Minute).UnixMilli() || cfg.SubscriptionUSDToCNYRate > 0 {
		return nil, upgradeUnavailable()
	}
	query := c.UserSubscription.Query().Where(usersubscription.IDEQ(subID), usersubscription.UserIDEQ(uid))
	if lock {
		query.ForUpdate()
	}
	sub, err := query.Only(ctx)
	if err != nil || sub.Status != SubscriptionStatusActive || sub.Notes == nil || sub.StartsAt.After(now) || !sub.ExpiresAt.After(now) || !isThirtyDaySubscriptionTerm(sub.StartsAt, sub.ExpiresAt) {
		return nil, upgradeUnavailable()
	}
	// Matching the purchase note alone is not sufficient: notes survive expired
	// renewals. Check the original assignment audit and current term as well.
	orders, err := c.PaymentOrder.Query().Where(paymentorder.UserIDEQ(uid), paymentorder.SubscriptionGroupIDEQ(sub.GroupID), paymentorder.OrderTypeEQ(payment.OrderTypeSubscription), paymentorder.StatusEQ(OrderStatusCompleted), paymentorder.PaidAtNotNil(), paymentorder.CompletedAtGTE(sub.StartsAt.Add(-time.Minute)), paymentorder.CompletedAtLTE(sub.StartsAt.Add(5*time.Minute))).Limit(2).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(orders) != 1 {
		return nil, upgradeUnavailable()
	}
	source := orders[0]
	if !hasPaymentSubscriptionOrderNote(*sub.Notes, paymentSubscriptionOrderNote(source.ID)) || source.ProviderSnapshot[upgradeConsumedKey] != nil || source.PlanID == nil || source.SubscriptionDays == nil || *source.SubscriptionDays != 30 || source.RefundAmount != 0 || source.Amount <= 0 || PaymentOrderCurrency(source) != payment.DefaultPaymentCurrency {
		return nil, upgradeUnavailable()
	}
	assigned, err := hasPaymentSubscriptionAssignmentAudit(ctx, c, source.ID)
	if err != nil {
		return nil, err
	}
	_, paid, err := calculateCreateOrderPayAmount(source.Amount, source.FeeRate, payment.DefaultPaymentCurrency)
	if err != nil || !assigned || source.PayAmount != paid {
		return nil, upgradeUnavailable()
	}
	from, err := c.SubscriptionPlan.Get(ctx, *source.PlanID)
	if err != nil || from.GroupID != sub.GroupID || !currentUpgradePlan(from, cfg) {
		return nil, upgradeUnavailable()
	}
	to, err := c.SubscriptionPlan.Get(ctx, planID)
	if err != nil || to.GroupID == sub.GroupID || !currentUpgradePlan(to, cfg) || to.Price <= from.Price {
		return nil, upgradeUnavailable()
	}
	oldGroup, err := c.Group.Get(ctx, sub.GroupID)
	if err != nil || oldGroup.MonthlyLimitUsd == nil || oldGroup.Status != payment.EntityStatusActive || oldGroup.SubscriptionType != payment.OrderTypeSubscription {
		return nil, upgradeUnavailable()
	}
	newGroup, err := c.Group.Get(ctx, to.GroupID)
	if err != nil || newGroup.Status != payment.EntityStatusActive || newGroup.SubscriptionType != payment.OrderTypeSubscription || oldGroup.Platform != newGroup.Platform || newGroup.MonthlyLimitUsd == nil || *newGroup.MonthlyLimitUsd <= *oldGroup.MonthlyLimitUsd {
		return nil, upgradeUnavailable()
	}
	busy, err := c.UserSubscription.Query().Where(usersubscription.UserIDEQ(uid), usersubscription.GroupIDEQ(to.GroupID), usersubscription.ExpiresAtGT(now)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, upgradeUnavailable()
	}
	principal := decimal.NewFromFloat(source.Amount).Shift(2).IntPart()
	previous, err := readUpgrade(source)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		principal += previous.Credit
	}
	price := decimal.NewFromFloat(to.Price).Shift(2)
	credit := upgradeCreditForTerm(principal, sub.ExpiresAt.Sub(time.UnixMilli(at)), sub.ExpiresAt.Sub(sub.StartsAt), sub.MonthlyUsageUsd, *oldGroup.MonthlyLimitUsd)
	if credit <= 0 || !price.IsInteger() || price.IntPart() <= principal {
		return nil, upgradeUnavailable()
	}
	return &SubscriptionUpgradeQuote{
		SubscriptionID: sub.ID, SourceOrderID: source.ID, SourceGroupID: sub.GroupID,
		SourceExpiry: sub.ExpiresAt.UnixMilli(), PlanID: to.ID, TargetGroupID: to.GroupID,
		QuotedAt: at, Principal: principal, Price: price.IntPart(), Credit: credit,
		Due: price.IntPart() - credit, FeeRate: cfg.RechargeFeeRate,
	}, nil
}

func lockUpgradeUser(ctx context.Context, c *dbent.Client, uid int64) error {
	if paymentAuditDialect(c) != dialect.Postgres {
		return nil
	}
	_, err := c.User.Query().Where(user.IDEQ(uid)).ForUpdate().Only(ctx)
	return err
}

// All subscription checkouts serialize on the owner before inspecting pending
// orders. Ordinary renewals remain unchanged unless an upgrade is in flight.
func attachUpgrade(ctx context.Context, c *dbent.Client, req CreateOrderRequest, plan *dbent.SubscriptionPlan, cfg *PaymentConfig, snapshot map[string]any) (map[string]any, error) {
	if plan == nil {
		return snapshot, nil
	}
	q := req.Upgrade
	if (q != nil || req.Separate) && snapshot[renewalSnapshotKey] != nil {
		return nil, upgradeUnavailable()
	}
	pending := c.PaymentOrder.Query().Where(paymentorder.UserIDEQ(req.UserID), paymentorder.OrderTypeEQ(payment.OrderTypeSubscription), paymentorder.Or(
		paymentorder.StatusIn(OrderStatusPaid, OrderStatusScheduled, OrderStatusRecharging),
		paymentorder.And(paymentorder.StatusEQ(OrderStatusFailed), paymentorder.PaidAtNotNil()),
		paymentorder.And(paymentorder.StatusEQ(OrderStatusPending), paymentorder.ExpiresAtGT(time.Now()))))
	if q == nil {
		pending.Where(func(sel *sql.Selector) {
			upgrade := sqljson.HasKey(paymentorder.FieldProviderSnapshot, sqljson.Path(upgradeKey))
			if req.Separate {
				upgrade = sql.Or(upgrade, sql.EQ(paymentorder.FieldSubscriptionGroupID, plan.GroupID))
			}
			sel.Where(upgrade)
		})
	}
	busy, err := pending.Exist(ctx)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, infraerrors.Conflict("UPGRADE_PENDING", "Resolve existing subscription orders first")
	}
	if req.Separate {
		if err := ensureSeparateGroup(ctx, c, req.UserID, plan.GroupID); err != nil {
			return nil, err
		}
		if snapshot == nil {
			snapshot = make(map[string]any)
		}
		snapshot[separateKey] = true
	}
	if q == nil {
		return snapshot, nil
	}
	current, err := calculateUpgrade(ctx, c, cfg, req.UserID, q.SubscriptionID, req.PlanID, q.QuotedAt, true)
	if err != nil {
		return nil, err
	}
	// The authenticated preview was stripped of its signature before entering
	// this transaction. Persist only the server's recalculated snapshot.
	if *current != *q || current.TargetGroupID != plan.GroupID {
		return nil, upgradeUnavailable()
	}
	if snapshot == nil {
		snapshot = make(map[string]any)
	}
	snapshot[upgradeKey] = current
	return snapshot, nil
}

func ensureSeparateGroup(ctx context.Context, c *dbent.Client, uid, gid int64) error {
	exists, err := c.UserSubscription.Query().Where(usersubscription.UserIDEQ(uid), usersubscription.GroupIDEQ(gid), usersubscription.ExpiresAtGT(time.Now())).Exist(ctx)
	if err != nil {
		return err
	}
	if exists {
		return upgradeUnavailable()
	}
	return nil
}

// consumeUpgrade runs in the same transaction as assignment, key migration
// and the unique SUBSCRIPTION_ASSIGNED audit. A late payment can never spend
// credit twice. A changed entitlement requires review of the paid difference.
func consumeUpgrade(ctx context.Context, c *dbent.Client, order *dbent.PaymentOrder, q *SubscriptionUpgradeQuote) error {
	if order.PaidAt == nil || order.PaidAt.After(order.ExpiresAt) || order.ProviderSnapshot[renewalSnapshotKey] != nil {
		return upgradeUnavailable()
	}
	source, err := c.PaymentOrder.Query().Where(paymentorder.IDEQ(q.SourceOrderID), paymentorder.UserIDEQ(order.UserID), paymentorder.SubscriptionGroupIDEQ(q.SourceGroupID)).ForUpdate().Only(ctx)
	if err != nil {
		return err
	}
	if source.Status != OrderStatusCompleted || source.RefundAmount != 0 || source.ProviderSnapshot[upgradeConsumedKey] != nil {
		return upgradeUnavailable()
	}
	sub, err := c.UserSubscription.Query().Where(usersubscription.IDEQ(q.SubscriptionID), usersubscription.UserIDEQ(order.UserID), usersubscription.GroupIDEQ(q.SourceGroupID)).ForUpdate().Only(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	if sub.Status != SubscriptionStatusActive || sub.ExpiresAt.UnixMilli() != q.SourceExpiry || !sub.ExpiresAt.After(now) || sub.Notes == nil || !hasPaymentSubscriptionOrderNote(*sub.Notes, paymentSubscriptionOrderNote(source.ID)) {
		return upgradeUnavailable()
	}
	oldGroup, err := c.Group.Get(ctx, sub.GroupID)
	if err != nil {
		return err
	}
	newGroup, err := c.Group.Get(ctx, q.TargetGroupID)
	if err != nil {
		return err
	}
	if oldGroup.Platform != newGroup.Platform || oldGroup.MonthlyLimitUsd == nil || newGroup.MonthlyLimitUsd == nil || *newGroup.MonthlyLimitUsd <= *oldGroup.MonthlyLimitUsd || upgradeCreditForTerm(q.Principal, sub.ExpiresAt.Sub(time.UnixMilli(q.QuotedAt)), sub.ExpiresAt.Sub(sub.StartsAt), sub.MonthlyUsageUsd, *oldGroup.MonthlyLimitUsd) < q.Credit {
		return upgradeUnavailable()
	}
	target, err := c.UserSubscription.Query().Where(usersubscription.UserIDEQ(order.UserID), usersubscription.GroupIDEQ(q.TargetGroupID)).ForUpdate().Only(ctx)
	if err != nil && !dbent.IsNotFound(err) {
		return err
	}
	if target != nil && target.ExpiresAt.After(now) {
		return upgradeUnavailable()
	}
	if _, err = c.UserSubscription.UpdateOneID(sub.ID).SetStatus(SubscriptionStatusExpired).SetExpiresAt(now).Save(ctx); err != nil {
		return err
	}
	if _, err = c.APIKey.Update().Where(apikey.UserIDEQ(order.UserID), apikey.GroupIDEQ(sub.GroupID)).SetGroupID(q.TargetGroupID).Save(ctx); err != nil {
		return err
	}
	if source.ProviderSnapshot == nil {
		source.ProviderSnapshot = make(map[string]any)
	}
	source.ProviderSnapshot[upgradeConsumedKey] = order.ID
	if _, err = c.PaymentOrder.UpdateOneID(source.ID).SetProviderSnapshot(source.ProviderSnapshot).Save(ctx); err != nil {
		return err
	}
	_, err = c.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(source.ID, 10)).SetAction("SUBSCRIPTION_CREDIT_USED").SetOperator("system").SetDetail(fmt.Sprintf(`{"upgrade_order_id":%d,"credit_cents":%d}`, order.ID, q.Credit)).Save(ctx)
	return err
}
