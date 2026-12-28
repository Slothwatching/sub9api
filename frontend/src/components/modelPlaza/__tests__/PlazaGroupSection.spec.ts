import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PlazaGroupSection from '../PlazaGroupSection.vue'
import PlazaModelPricingTable from '../PlazaModelPricingTable.vue'
import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ cachedPublicSettings: null })
}))

function ladderModel(tiers: number): PlazaModel {
  const intervals = Array.from({ length: tiers }, (_, i) => ({
    min_tokens: i * 272000,
    max_tokens: i === tiers - 1 ? null : (i + 1) * 272000,
    tier_label: '',
    input_price: 5e-6,
    output_price: 3e-5,
    cache_write_price: null,
    cache_read_price: null,
    per_request_price: null
  }))
  return {
    name: 'gpt-5.6-sol',
    platform: 'openai',
    pricing: {
      billing_mode: 'token',
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_read_price: null,
      image_input_price: null,
      image_output_price: null,
      per_request_price: null,
      intervals: []
    },
    official_pricing: {
      input_price: 5e-6,
      output_price: 3e-5,
      cache_write_price: null,
      cache_read_price: null,
      intervals
    }
  }
}

function group(overrides: Partial<ModelPlazaGroup> = {}): ModelPlazaGroup {
  return {
    id: 1,
    name: 'g',
    description: '',
    platform: 'openai',
    subscription_type: 'standard',
    rate_multiplier: 1,
    peak_rate_enabled: false,
    peak_start: '',
    peak_end: '',
    peak_rate_multiplier: 1,
    is_exclusive: false,
    image_rate_independent: false,
    image_rate_multiplier: 1,
    video_rate_independent: false,
    video_rate_multiplier: 1,
    long_context_pricing_enabled: true,
    models: [ladderModel(2)],
    ...overrides
  }
}

function mountSection(g: ModelPlazaGroup) {
  return mount(PlazaGroupSection, {
    props: { group: g },
    global: {
      stubs: {
        GroupBadge: true,
        Icon: true,
        PlazaModelPricingTable: true
      }
    }
  })
}

const NOTE = 'modelPlaza.detail.longContextDisabledNote'

describe('PlazaGroupSection 长上下文说明', () => {
  it('passes video-specific rates to the pricing table', () => {
    const wrapper = mountSection(group({ video_rate_independent: true, video_rate_multiplier: 0 }))
    expect(wrapper.findComponent(PlazaModelPricingTable).props()).toMatchObject({
      videoRateIndependent: true,
      videoRateMultiplier: 0
    })
    wrapper.unmount()
  })
  it('分组关闭阶梯且组内有官方阶梯模型时显示说明', () => {
    const wrapper = mountSection(group({ long_context_pricing_enabled: false }))
    expect(wrapper.text()).toContain(NOTE)
  })

  it('分组开启阶梯时不显示', () => {
    const wrapper = mountSection(group({ long_context_pricing_enabled: true }))
    expect(wrapper.text()).not.toContain(NOTE)
  })

  it('分组关闭但没有官方阶梯模型时不显示', () => {
    const wrapper = mountSection(
      group({ long_context_pricing_enabled: false, models: [ladderModel(1)] })
    )
    expect(wrapper.text()).not.toContain(NOTE)
  })

  it('旧后端缺少开关字段时不显示', () => {
    const g = group()
    delete (g as Partial<ModelPlazaGroup>).long_context_pricing_enabled
    const wrapper = mountSection(g)
    expect(wrapper.text()).not.toContain(NOTE)
  })
})

describe('PlazaGroupSection 高峰配置传递', () => {
  it('分组启用高峰时把窗口描述与倍率传给价格表', () => {
    const wrapper = mountSection(
      group({
        subscription_type: 'subscription',
        peak_rate_enabled: true,
        peak_start: '14:00',
        peak_end: '18:00',
        peak_rate_multiplier: 1.5
      })
    )
    const table = wrapper.findComponent(PlazaModelPricingTable)
    // appStore mock 无 server_utc_offset,窗口描述不带时区标注
    expect(table.props('peakWindow')).toBe('14:00-18:00 ×1.5')
    expect(table.props('peakRateMultiplier')).toBe(1.5)
  })

  it('分组未启用高峰时窗口描述为空串', () => {
    const wrapper = mountSection(group())
    expect(wrapper.findComponent(PlazaModelPricingTable).props('peakWindow')).toBe('')
  })
})

describe('图片模型独立展示', () => {
  it('保留文字模型原表和阶梯，并以分组倍率展示图片价及参考价', async () => {
    const text = ladderModel(2)
    const image: PlazaModel = {
      ...ladderModel(0), name: 'gpt-image-2',
      pricing: { ...ladderModel(0).pricing!, input_price: 5e-6, output_price: 10e-6, cache_read_price: 1.25e-6 },
      image_token_tiers: [{ input: 8e-6, output: 30e-6, cache_read: 2e-6 }],
      official_pricing: { ...ladderModel(0).official_pricing!, input_price: 5e-6, cache_read_price: 1.25e-6, image_token_tiers: [{ input: 8e-6, output: 30e-6, cache_read: 2e-6 }] }
    }
    const wrapper = mountSection(group({ models: [text, image], rate_multiplier: 1.5 }))
    expect(wrapper.getComponent(PlazaModelPricingTable).props('models')).toEqual([text])
    const table = wrapper.get('[data-image-pricing-table]')
    expect(table.text()).toContain('modelPlaza.table.imagePaidRate: 1.5x')
    expect(table.text()).toContain('$45.00')
    expect(table.text()).toContain('$15.00')
    expect(table.text()).toContain('$12.00')
    await table.findAll('button')[1].trigger('click')
    expect(table.text()).toContain('modelPlaza.table.imagePaidRate: 1.5x')
    expect(table.text()).toContain('$30.00')
    expect(table.text()).toContain('$8.00')
  })

  it('独立图片倍率时仅图片输入输出使用 image_rate_multiplier，文字与缓存仍用通用倍率', () => {
    const image: PlazaModel = {
      ...ladderModel(0), name: 'gpt-image-2',
      pricing: { ...ladderModel(0).pricing!, input_price: 5e-6, output_price: 10e-6, cache_read_price: 1.25e-6 },
      image_token_tiers: [{ input: 8e-6, output: 30e-6, cache_read: 2e-6 }],
      official_pricing: { ...ladderModel(0).official_pricing!, input_price: 5e-6, cache_read_price: 1.25e-6, image_token_tiers: [{ input: 8e-6, output: 30e-6, cache_read: 2e-6 }] }
    }
    const wrapper = mountSection(group({
      models: [image],
      rate_multiplier: 0.4,
      image_rate_independent: true,
      image_rate_multiplier: 1.5
    }))
    const table = wrapper.get('[data-image-pricing-table]')
    expect(table.text()).toContain('modelPlaza.table.imagePaidRate: 1.5x')
    const cells = table.findAll('tbody td').map((cell) => cell.text())
    expect(cells).toEqual(['gpt-image-2', '$2.00', '$4.00', '$0.50', '$12.00', '$0.80', '$45.00'])
  })
})
