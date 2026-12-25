import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, ref } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import OpsAlertRulesCard from '../OpsAlertRulesCard.vue'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, any>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
  }),
}))
enableAutoUnmount(afterEach)

const { createAlertRule } = vi.hoisted(() => ({ createAlertRule: vi.fn() }))

vi.mock('@vueuse/core', () => ({ useMediaQuery: () => ref(true) }))
vi.mock('@/api', () => ({
  adminAPI: {
    groups: {
      getAll: vi.fn().mockResolvedValue([
        { id: 10, name: 'OpenAI Primary' },
        { id: 20, name: 'OpenAI Backup' },
      ]),
    },
  },
}))
vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    listAlertRules: vi.fn().mockResolvedValue([]),
    createAlertRule,
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }),
}))

const SelectStub = defineComponent({
  name: 'SelectControlStub',
  props: {
    modelValue: { type: [String, Number, null], default: null },
    options: { type: Array, default: () => [] },
  },
  emits: ['update:modelValue'],
  template: `
    <select
      :value="modelValue ?? ''"
      @change="$emit('update:modelValue', $event.target.value === '' ? null : (Number.isNaN(Number($event.target.value)) ? $event.target.value : Number($event.target.value)))"
    >
      <option
        v-for="opt in options"
        :key="String(opt.value)"
        :value="opt.value ?? ''"
        :disabled="Boolean(opt.disabled)"
      >
        {{ opt.label }}
      </option>
    </select>
  `,
})

describe('OpsAlertRulesCard openai_5h_remaining_windows metric', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    createAlertRule.mockResolvedValue({ id: 1 })
  })

  it('exposes openai_5h_remaining_windows with optional group_id and allows saving global or grouped rules', async () => {
    const wrapper = mount(OpsAlertRulesCard, {
      global: {
        stubs: {
          BaseDialog: {
            props: ['show'],
            template: '<div v-if="show"><slot /><slot name="footer" /></div>',
          },
          ConfirmDialog: true,
          Select: SelectStub,
        },
      },
    })
    await flushPromises()

    await wrapper.findAll('button').find((b) => b.text().includes('admin.ops.alertRules.create'))!.trigger('click')
    await wrapper.find('input[type="text"]').setValue('OpenAI 5h low headroom')

    const selects = wrapper.findAll('select')
    // selects[0] = metric, selects[1] = operator, selects[2] = group_id, selects[3] = severity, selects[4] = window
    await selects[0].setValue('openai_5h_remaining_windows')
    await selects[1].setValue('<')
    await wrapper.get('input[type="number"]:not([min])').setValue('5.5')

    expect(wrapper.text()).toContain('admin.ops.alertRules.metricDescriptions.openai5hRemainingWindows')
    expect(wrapper.text()).toContain('"operator":"<"')
    expect(wrapper.text()).toContain('"threshold":6')
    expect(wrapper.text()).toContain('admin.ops.alertRules.hints.groupOptional')

    // Save without group_id (all groups)
    await wrapper.findAll('button').find((b) => b.text() === 'common.save')!.trigger('click')
    await flushPromises()

    expect(createAlertRule).toHaveBeenCalledTimes(1)
    expect(createAlertRule).toHaveBeenCalledWith(
      expect.objectContaining({
        name: 'OpenAI 5h low headroom',
        metric_type: 'openai_5h_remaining_windows',
        operator: '<',
        threshold: 5.5,
      })
    )
    expect(createAlertRule.mock.calls[0][0].filters).toBeUndefined()

    // Now create with explicit group_id=10
    await wrapper.findAll('button').find((b) => b.text().includes('admin.ops.alertRules.create'))!.trigger('click')
    await wrapper.find('input[type="text"]').setValue('Group 10 5h low headroom')
    const selects2 = wrapper.findAll('select')
    await selects2[0].setValue('openai_5h_remaining_windows')
    await selects2[1].setValue('<=')
    await selects2[2].setValue('10')
    await wrapper.get('input[type="number"]:not([min])').setValue('6')

    await wrapper.findAll('button').find((b) => b.text() === 'common.save')!.trigger('click')
    await flushPromises()

    expect(createAlertRule).toHaveBeenCalledTimes(2)
    expect(createAlertRule).toHaveBeenLastCalledWith(
      expect.objectContaining({
        metric_type: 'openai_5h_remaining_windows',
        operator: '<=',
        threshold: 6,
        filters: { group_id: 10 },
      })
    )
  })
})
