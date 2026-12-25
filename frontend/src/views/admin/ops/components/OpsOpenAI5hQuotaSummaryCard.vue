<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { opsAPI, type OpsOpenAI5hQuotaSummaryResponse } from '@/api/admin/ops'
import { formatDateTime } from '../utils/opsFormatters'

// Sub9API D171: Real-time 5h quota headroom summary card for schedulable OpenAI accounts.
interface Props {
  platformFilter?: string
  groupIdFilter?: number | null
  refreshToken: number
}

const props = withDefaults(defineProps<Props>(), {
  platformFilter: '',
  groupIdFilter: null
})

const { t } = useI18n()

const loading = ref(false)
const errorMessage = ref('')
const summary = ref<OpsOpenAI5hQuotaSummaryResponse | null>(null)

let requestSeq = 0
let abortController: AbortController | null = null

const isNonOpenAIPlatformFilter = computed(() => {
  const normalized = (props.platformFilter || '').trim().toLowerCase()
  return normalized !== '' && normalized !== 'openai'
})

const formattedRemainingWindows = computed(() => {
  const val = summary.value?.remaining_5h_windows
  if (typeof val !== 'number' || !Number.isFinite(val)) return '-'
  return val.toFixed(2)
})

const formattedAvgPercent = computed(() => {
  if (!summary.value || summary.value.collected_accounts <= 0) return '-'
  const val = summary.value.avg_5h_remaining_percent
  if (typeof val !== 'number' || !Number.isFinite(val)) return '-'
  return `${val.toFixed(1)}%`
})

const avgPercentBarWidth = computed(() => {
  if (!summary.value || summary.value.collected_accounts <= 0) return 0
  const val = summary.value.avg_5h_remaining_percent
  if (typeof val !== 'number' || !Number.isFinite(val)) return 0
  return Math.max(0, Math.min(100, val))
})

const avgPercentToneClass = computed(() => {
  const pct = avgPercentBarWidth.value
  if (pct >= 50) return 'bg-emerald-500'
  if (pct >= 20) return 'bg-amber-500'
  return 'bg-red-500'
})

const formattedNearestReset = computed(() => {
  const raw = summary.value?.nearest_5h_reset_at
  if (!raw) return '-'
  return formatDateTime(raw)
})

const nearestResetRelative = computed(() => {
  const raw = summary.value?.nearest_5h_reset_at
  if (!raw) return ''
  const targetMs = Date.parse(raw)
  const baseMs = summary.value?.collected_at ? Date.parse(summary.value.collected_at) : Date.now()
  if (!Number.isFinite(targetMs) || !Number.isFinite(baseMs)) return ''
  const diffSec = Math.max(0, Math.floor((targetMs - baseMs) / 1000))
  if (diffSec < 60) return t('admin.ops.openai5hQuotaSummary.resetSoon')
  const hours = Math.floor(diffSec / 3600)
  const minutes = Math.floor((diffSec % 3600) / 60)
  if (hours > 0) {
    return t('admin.ops.openai5hQuotaSummary.resetInHoursMinutes', { hours, minutes })
  }
  return t('admin.ops.openai5hQuotaSummary.resetInMinutes', { minutes })
})

function isCanceledRequest(err: unknown): boolean {
  return (
    !!err &&
    typeof err === 'object' &&
    'code' in err &&
    (err as Record<string, unknown>).code === 'ERR_CANCELED'
  )
}

async function loadData() {
  if (abortController) {
    abortController.abort()
  }
  const controller = new AbortController()
  abortController = controller
  const seq = ++requestSeq

  loading.value = true
  errorMessage.value = ''

  try {
    const params: { platform?: string; group_id?: number } = {}
    if (props.platformFilter) {
      params.platform = props.platformFilter
    }
    if (typeof props.groupIdFilter === 'number' && props.groupIdFilter > 0) {
      params.group_id = props.groupIdFilter
    }
    const data = await opsAPI.getOpenAI5hQuotaSummary(params, { signal: controller.signal })
    if (seq !== requestSeq) return
    summary.value = data
  } catch (err: any) {
    if (isCanceledRequest(err) || seq !== requestSeq) return
    console.error('[OpsOpenAI5hQuotaSummaryCard] Failed to load data', err)
    summary.value = null
    errorMessage.value = err?.message || t('admin.ops.openai5hQuotaSummary.failedToLoad')
  } finally {
    if (seq === requestSeq) {
      loading.value = false
    }
  }
}

watch(
  () => ({
    platform: props.platformFilter,
    groupId: props.groupIdFilter,
    refreshToken: props.refreshToken
  }),
  () => {
    void loadData()
  },
  { immediate: true }
)

onUnmounted(() => {
  if (abortController) {
    abortController.abort()
    abortController = null
  }
})
</script>

<template>
  <div class="rounded-3xl bg-white p-6 shadow-sm ring-1 ring-gray-900/5 dark:bg-dark-800 dark:ring-dark-700">
    <div class="mb-4 flex flex-wrap items-start justify-between gap-3">
      <div>
        <div class="flex items-center gap-2">
          <h3 class="text-sm font-bold text-gray-900 dark:text-white">
            {{ t('admin.ops.openai5hQuotaSummary.title') }}
          </h3>
          <span
            v-if="summary && summary.uncollected_accounts > 0"
            data-testid="uncollected-badge"
            class="inline-flex items-center rounded-full bg-amber-100 px-2.5 py-0.5 text-[11px] font-semibold text-amber-800 dark:bg-amber-900/40 dark:text-amber-300"
          >
            {{ t('admin.ops.openai5hQuotaSummary.uncollectedBadge', { count: summary.uncollected_accounts }) }}
          </span>
        </div>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.openai5hQuotaSummary.subtitle') }}
        </p>
      </div>

      <div v-if="summary?.collected_at" class="text-[11px] text-gray-400 dark:text-gray-500">
        {{ t('admin.ops.openai5hQuotaSummary.collectedAt', { time: formatDateTime(summary.collected_at) }) }}
      </div>
    </div>

    <div
      v-if="errorMessage"
      class="rounded-xl bg-red-50 p-3 text-xs text-red-600 dark:bg-red-900/20 dark:text-red-400"
    >
      {{ errorMessage }}
    </div>

    <div
      v-else-if="isNonOpenAIPlatformFilter"
      class="rounded-xl border border-dashed border-gray-200 p-4 text-xs text-gray-500 dark:border-dark-700 dark:text-gray-400"
    >
      {{ t('admin.ops.openai5hQuotaSummary.nonOpenAIPlatformHint') }}
    </div>

    <div v-else-if="loading && !summary" class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <div
        v-for="n in 4"
        :key="n"
        class="h-24 animate-pulse rounded-2xl bg-gray-100 dark:bg-dark-700/60"
      />
    </div>

    <div v-else class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <!-- Remaining 5h windows -->
      <div class="rounded-2xl bg-gray-50 p-4 dark:bg-dark-900/60">
        <div class="text-xs font-medium text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.openai5hQuotaSummary.remainingWindows') }}
        </div>
        <div class="mt-2 flex items-baseline gap-1.5">
          <span data-testid="remaining-5h-windows" class="text-2xl font-bold tracking-tight text-gray-900 dark:text-white">
            {{ formattedRemainingWindows }}
          </span>
          <span class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.ops.openai5hQuotaSummary.windowsUnit') }}
          </span>
        </div>
      </div>

      <!-- Schedulable accounts -->
      <div class="rounded-2xl bg-gray-50 p-4 dark:bg-dark-900/60">
        <div class="text-xs font-medium text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.openai5hQuotaSummary.schedulableAccounts') }}
        </div>
        <div class="mt-2 flex items-baseline gap-2">
          <span data-testid="schedulable-accounts" class="text-2xl font-bold tracking-tight text-gray-900 dark:text-white">
            {{ summary?.schedulable_accounts ?? 0 }}
          </span>
          <span class="text-xs text-gray-500 dark:text-gray-400">
            {{
              t('admin.ops.openai5hQuotaSummary.collectedBreakdown', {
                collected: summary?.collected_accounts ?? 0,
                uncollected: summary?.uncollected_accounts ?? 0
              })
            }}
          </span>
        </div>
      </div>

      <!-- Avg 5h remaining percent -->
      <div class="rounded-2xl bg-gray-50 p-4 dark:bg-dark-900/60">
        <div class="text-xs font-medium text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.openai5hQuotaSummary.avgRemainingPercent') }}
        </div>
        <div class="mt-2 text-2xl font-bold tracking-tight text-gray-900 dark:text-white" data-testid="avg-remaining-percent">
          {{ formattedAvgPercent }}
        </div>
        <div class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-gray-200 dark:bg-dark-700">
          <div
            class="h-full rounded-full transition-all duration-300"
            :class="avgPercentToneClass"
            :style="{ width: `${avgPercentBarWidth}%` }"
          />
        </div>
      </div>

      <!-- Nearest 5h reset time -->
      <div class="rounded-2xl bg-gray-50 p-4 dark:bg-dark-900/60">
        <div class="text-xs font-medium text-gray-500 dark:text-gray-400">
          {{ t('admin.ops.openai5hQuotaSummary.nearestResetAt') }}
        </div>
        <div data-testid="nearest-5h-reset-at" class="mt-2 text-sm font-bold text-gray-900 dark:text-white">
          {{ formattedNearestReset }}
        </div>
        <div v-if="nearestResetRelative" class="mt-1 text-xs text-emerald-600 dark:text-emerald-400">
          {{ nearestResetRelative }}
        </div>
      </div>
    </div>

    <p
      v-if="summary && summary.uncollected_accounts > 0 && !isNonOpenAIPlatformFilter && !errorMessage"
      class="mt-3 text-[11px] text-amber-700 dark:text-amber-300"
    >
      {{ t('admin.ops.openai5hQuotaSummary.uncollectedHint', { count: summary.uncollected_accounts }) }}
    </p>
  </div>
</template>
