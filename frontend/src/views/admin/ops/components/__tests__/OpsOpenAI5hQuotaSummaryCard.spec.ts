import { describe, it, expect, beforeEach, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsOpenAI5hQuotaSummaryCard from '../OpsOpenAI5hQuotaSummaryCard.vue'

const mockGetOpenAI5hQuotaSummary = vi.fn()

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    getOpenAI5hQuotaSummary: (...args: any[]) => mockGetOpenAI5hQuotaSummary(...args),
  },
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, any>) => {
        if (!params) return key
        return `${key}:${JSON.stringify(params)}`
      },
    }),
  }
})

describe('OpsOpenAI5hQuotaSummaryCard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders aggregated 5h quota metrics and uncollected account notice', async () => {
    mockGetOpenAI5hQuotaSummary.mockResolvedValue({
      remaining_5h_windows: 8.5,
      schedulable_accounts: 12,
      collected_accounts: 10,
      uncollected_accounts: 2,
      avg_5h_remaining_percent: 85.0,
      nearest_5h_reset_at: '2026-12-25T11:30:00Z',
      collected_at: '2026-12-25T10:00:00Z',
    })

    const wrapper = mount(OpsOpenAI5hQuotaSummaryCard, {
      props: {
        platformFilter: 'openai',
        groupIdFilter: 7,
        refreshToken: 0,
      },
    })
    await flushPromises()

    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenCalledTimes(1)
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenCalledWith(
      { platform: 'openai', group_id: 7 },
      expect.objectContaining({ signal: expect.any(AbortSignal) })
    )

    expect(wrapper.get('[data-testid="remaining-5h-windows"]').text()).toBe('8.50')
    expect(wrapper.get('[data-testid="schedulable-accounts"]').text()).toBe('12')
    expect(wrapper.get('[data-testid="avg-remaining-percent"]').text()).toBe('85.0%')
    expect(wrapper.get('[data-testid="uncollected-badge"]').text()).toContain('{"count":2}')
    expect(wrapper.text()).toContain('admin.ops.openai5hQuotaSummary.uncollectedHint:{"count":2}')
    expect(wrapper.text()).toContain('admin.ops.openai5hQuotaSummary.resetInHoursMinutes:{"hours":1,"minutes":30}')
  })

  it('shows dash for avg remaining percent when all schedulable accounts are uncollected', async () => {
    mockGetOpenAI5hQuotaSummary.mockResolvedValue({
      remaining_5h_windows: 0,
      schedulable_accounts: 3,
      collected_accounts: 0,
      uncollected_accounts: 3,
      avg_5h_remaining_percent: 0,
      nearest_5h_reset_at: null,
      collected_at: '2026-12-25T10:00:00Z',
    })

    const wrapper = mount(OpsOpenAI5hQuotaSummaryCard, {
      props: { refreshToken: 0 },
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="remaining-5h-windows"]').text()).toBe('0.00')
    expect(wrapper.get('[data-testid="avg-remaining-percent"]').text()).toBe('-')
    expect(wrapper.get('[data-testid="nearest-5h-reset-at"]').text()).toBe('-')
  })

  it('refetches when groupIdFilter or refreshToken changes', async () => {
    mockGetOpenAI5hQuotaSummary.mockResolvedValue({
      remaining_5h_windows: 4.25,
      schedulable_accounts: 5,
      collected_accounts: 5,
      uncollected_accounts: 0,
      avg_5h_remaining_percent: 85,
      nearest_5h_reset_at: null,
      collected_at: '2026-12-25T10:00:00Z',
    })

    const wrapper = mount(OpsOpenAI5hQuotaSummaryCard, {
      props: { platformFilter: '', groupIdFilter: null, refreshToken: 0 },
    })
    await flushPromises()
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenCalledTimes(1)
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenLastCalledWith({}, expect.any(Object))

    await wrapper.setProps({ groupIdFilter: 15 })
    await flushPromises()
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenCalledTimes(2)
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenLastCalledWith({ group_id: 15 }, expect.any(Object))

    await wrapper.setProps({ refreshToken: 1 })
    await flushPromises()
    expect(mockGetOpenAI5hQuotaSummary).toHaveBeenCalledTimes(3)
  })

  it('shows platform hint when filtered to a non-OpenAI platform', async () => {
    mockGetOpenAI5hQuotaSummary.mockResolvedValue({
      remaining_5h_windows: 0,
      schedulable_accounts: 0,
      collected_accounts: 0,
      uncollected_accounts: 0,
      avg_5h_remaining_percent: 0,
      nearest_5h_reset_at: null,
      collected_at: '2026-12-25T10:00:00Z',
    })

    const wrapper = mount(OpsOpenAI5hQuotaSummaryCard, {
      props: { platformFilter: 'anthropic', groupIdFilter: null, refreshToken: 0 },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('admin.ops.openai5hQuotaSummary.nonOpenAIPlatformHint')
  })

  it('displays error message when request fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    mockGetOpenAI5hQuotaSummary.mockRejectedValue(new Error('network error'))

    const wrapper = mount(OpsOpenAI5hQuotaSummaryCard, {
      props: { refreshToken: 0 },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('network error')
  })
})
