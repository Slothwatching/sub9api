import { computed, ref, watch, type Ref } from 'vue'
import { useRoute } from 'vue-router'
import { paymentAPI } from '@/api/payment'
import type { UserSubscription } from '@/types'
import type { CheckoutInfoResponse, SubscriptionPlan, SubscriptionUpgradeQuote } from '@/types/payment'

// Fork-local. Explicit modes never fall back to an ordinary full-price purchase.
export function usePlanChange(checkout: Ref<CheckoutInfoResponse>, active: Ref<UserSubscription[]>, selected: Ref<SubscriptionPlan | null>) {
  const route = useRoute()
  const upgrading = computed(() => route.query.upgrade !== undefined)
  const separate = computed(() => route.query.separate === '1')
  const changing = computed(() => upgrading.value || separate.value)
  const source = computed(() => active.value.find(s => s.id === Number(route.query.upgrade)))
  const plans = computed(() => {
    const { plans, subscription_renewal: policy } = checkout.value
    if (!changing.value) return plans
    if (policy?.activation_at || policy?.scheduled?.length || (upgrading.value && (!source.value || separate.value))) return []
    const held = new Set(active.value.map(s => s.group_id))
    return plans.filter(p => !held.has(p.group_id) && (separate.value || (
      (p.monthly_limit_usd ?? 0) > (source.value?.group?.monthly_limit_usd ?? 0) &&
      (!source.value?.group?.platform || !p.group_platform || p.group_platform === source.value.group.platform)
    )))
  })
  const quote = ref<SubscriptionUpgradeQuote | null>(null)
  const quoting = ref(false)
  const unavailable = ref(false)
  let request = 0
  function resetQuote() {
    request++
    quote.value = null
    quoting.value = false
    unavailable.value = false
  }
  async function refreshQuote() {
    resetQuote()
    const plan = selected.value
    const sub = source.value
    if (!upgrading.value || !plan || !sub) return
    const sequence = request
    quoting.value = true
    try {
      const { data } = await paymentAPI.quoteUpgrade(sub.id, plan.id)
      if (sequence !== request) return
      if (!data.signature || data.fee_rate !== checkout.value.recharge_fee_rate || checkout.value.subscription_usd_to_cny_rate > 0 ||
          data.subscription_id !== sub.id || data.target_group_id !== plan.group_id || data.plan_id !== plan.id ||
          data.price_cents !== Math.round(plan.price * 100) || data.credit_cents <= 0 || data.due_cents <= 0 ||
          data.due_cents + data.credit_cents !== data.price_cents) {
        unavailable.value = true
        return
      }
      quote.value = data
    } catch {
      if (sequence === request) unavailable.value = true
    } finally {
      if (sequence === request) quoting.value = false
    }
  }
  watch(() => [route.query.upgrade, route.query.separate] as const, (v, old) => {
    if (v[0] !== old[0] || v[1] !== old[1]) {
      selected.value = null
      resetQuote()
    }
  }, { flush: 'sync' })
  watch(selected, () => { void refreshQuote() }, { flush: 'sync' })
  const ready = computed(() => !changing.value || (plans.value.some(p => p.id === selected.value?.id) &&
    (separate.value || (quote.value !== null && quote.value.subscription_id === source.value?.id && quote.value.plan_id === selected.value?.id))))
  const basePrice = computed(() => upgrading.value ? (quote.value?.due_cents ?? 0) / 100 : selected.value?.price ?? 0)
  return { upgrading, separate, changing, source, plans, quote, quoting, unavailable, refreshQuote, resetQuote, ready, basePrice }
}
