/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { act, render, screen, within } from '@testing-library/react'
import { createInstance } from 'i18next'
import type { ReactNode } from 'react'
import { I18nextProvider } from 'react-i18next'
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from 'vitest'

import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { ModelCard } from '../components/model-card'
import { ModelFamilyCard } from '../components/model-family-card'
import {
  FamilyLinePrices,
  VariantPrice,
} from '../components/model-family-price'
import { ModelVariantList } from '../components/model-variant-list'
import { SORT_OPTIONS } from '../constants'
import {
  getSplitPriceGroups,
  hasCachedPrice,
  sortModelFamilies,
} from '../lib/model-family'
import type { ModelFamily } from '../lib/model-variants'
import type { BillingUsageSchema, PricingModel } from '../types'
import { familiesOf, LEGACY } from './model-square-test-utils'

const TIME_OF_DAY_EXPR =
  'hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 12 ? tier("peak", p * 3 + c * 9) : tier("off_peak", p * 1.5 + c * 4.5)'

// Same interpolation settings as the app: React escapes, i18next does not.
const i18n = createInstance()
beforeAll(async () => {
  await i18n.init({
    lng: 'en',
    resources: { en: { translation: {} } },
    interpolation: { escapeValue: false },
  })
})

function renderWithI18n(node: ReactNode) {
  return render(<I18nextProvider i18n={i18n}>{node}</I18nextProvider>)
}

let nextId = 1
function model(name: string, overrides: Partial<PricingModel> = {}) {
  return {
    id: nextId++,
    model_name: name,
    quota_type: 0,
    model_ratio: 1,
    completion_ratio: 3,
    enable_groups: ['default'],
    group_ratio: { default: 1 },
    ...overrides,
  } satisfies PricingModel
}

function familyOf(...models: PricingModel[]): ModelFamily {
  const [family] = familiesOf(models, LEGACY)
  return family
}

beforeEach(() => {
  useSystemConfigStore.getState().setConfig({
    currency: { ...DEFAULT_CURRENCY_CONFIG, quotaDisplayType: 'USD' },
  })
})

afterEach(() => {
  vi.useRealTimers()
  useSystemConfigStore
    .getState()
    .setConfig({ currency: { ...DEFAULT_CURRENCY_CONFIG } })
})

describe('time-of-day prices in family views', () => {
  it('refreshes the line chip and the variant row at the period boundary', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-09-07T08:59:59+08:00'))
    const timed = {
      billing_mode: 'tiered_expr',
      billing_expr: TIME_OF_DAY_EXPR,
    }
    const family = familyOf(
      model('[按量]x', timed),
      model('[按量]x-thinking', timed)
    )
    renderWithI18n(
      <>
        <div data-testid='chips'>
          <FamilyLinePrices family={family} layout='chips' />
        </div>
        <div data-testid='row'>
          <VariantPrice model={family.variants[0].model} />
        </div>
      </>
    )
    const chips = screen.getByTestId('chips')
    const row = screen.getByTestId('row')
    expect(chips).toHaveTextContent('from $1.5 / 1M')
    expect(row).toHaveTextContent(/\$1\.5.*\$4\.5/)
    expect(within(row).getByText('Current period price')).toBeVisible()

    act(() => vi.advanceTimersByTime(1000))

    expect(chips).toHaveTextContent('from $3 / 1M')
    expect(row).toHaveTextContent(/\$3.*\$9/)
  })
})

describe('family lines without a comparable price', () => {
  it.each([
    {
      reason: 'unconfigured task usage',
      overrides: {
        quota_type: 2,
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
      },
      text: 'Not configured',
    },
    {
      reason: 'a special billing expression',
      overrides: {
        billing_mode: 'tiered_expr',
        billing_expr: 'param("n") > 1 ? tier("a", p * 2) : tier("b", p * 1)',
      },
      text: 'Special billing expression',
    },
  ] satisfies {
    reason: string
    overrides: Partial<PricingModel>
    text: string
  }[])(
    'labels a line of $reason like its variant rows',
    ({ overrides, text }) => {
      const family = familyOf(
        model('[按次]vid', overrides),
        model('[按次]vid-thinking', overrides)
      )
      renderWithI18n(
        <>
          <div data-testid='chips'>
            <FamilyLinePrices family={family} layout='chips' />
          </div>
          <div data-testid='list'>
            <FamilyLinePrices family={family} layout='list' />
          </div>
          <div data-testid='row'>
            <VariantPrice model={family.variants[0].model} />
          </div>
        </>
      )
      expect(screen.getByTestId('chips')).toHaveTextContent(`按次${text}`)
      expect(screen.getByTestId('list')).toHaveTextContent(`按次${text}`)
      expect(screen.getByTestId('row')).toHaveTextContent(text)
      expect(screen.queryByText('Dynamic Pricing')).toBeNull()
    }
  )
})

describe('line chips', () => {
  it('truncates only a long line name and keeps the whole price', () => {
    const line = '超长线路名称-企业专线-高可用'
    const family = familyOf(
      model(`[${line}]x`, { quota_type: 1, model_price: 0.5 }),
      model(`[${line}]x-thinking`, { quota_type: 1, model_price: 0.5 })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    const name = screen.getByText(line)
    const price = screen.getByText('from $0.5 / request')
    expect(name).toHaveClass('truncate')
    expect(price).toHaveClass('shrink-0')
    expect(price).not.toHaveClass('truncate')
  })
})

describe('table parent price', () => {
  it('shows each line as a chip with a bare lowest price and a currency caption like its rows', () => {
    const family = familyOf(
      model('[按次]x', { quota_type: 1, model_price: 0.9 }),
      model('[按次]x-thinking', { quota_type: 1, model_price: 1.2 }),
      model('[按量]x', { model_ratio: 7.5 })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='list' />)
    const lines = screen.getAllByRole('listitem')
    expect(lines.map((line) => line.textContent)).toEqual([
      '按次from 0.9USD / request',
      '按量from 15USD / 1M tokens',
    ])
    expect(within(lines[0]).getByTitle('按次')).toHaveTextContent('按次')
    expect(within(lines[1]).getByTitle('按量')).toHaveTextContent('按量')
  })
})

describe('variant price details', () => {
  it('adds the cached input price of a token model with a cache ratio', () => {
    renderWithI18n(
      <VariantPrice
        model={model('x', { model_ratio: 7.5, cache_ratio: 0.1 })}
      />
    )
    expect(screen.getByText('Cached')).toBeVisible()
    expect(screen.getByText('$1.5')).toBeVisible()
  })

  it('leaves the cached price out when the model has no cache ratio', () => {
    renderWithI18n(<VariantPrice model={model('x', { model_ratio: 7.5 })} />)
    expect(screen.queryByText('Cached')).toBeNull()
  })
})

describe('family card summary', () => {
  it('shows the union of the variants groups and endpoints', () => {
    const family = familyOf(
      model('[按次]x', {
        enable_groups: ['default'],
        supported_endpoint_types: ['openai'],
      }),
      model('[按量]x-thinking', {
        enable_groups: ['default', 'vip'],
        supported_endpoint_types: ['openai', 'anthropic'],
      })
    )
    renderWithI18n(
      <ModelFamilyCard
        family={family}
        expanded={false}
        panelId='panel'
        onExpandedChange={vi.fn()}
        perfMap={new Map()}
        priceOptions={{}}
      />
    )
    const groups = screen.getByText('Groups').parentElement
    const endpoints = screen.getByText('Endpoints').parentElement
    expect(groups).toHaveTextContent('Groupsdefault+1')
    expect(within(groups as HTMLElement).getByText('+1')).toHaveAttribute(
      'title',
      'vip'
    )
    expect(endpoints).toHaveTextContent('Endpointsopenai, anthropic')
  })
})

describe('lines and prices by group', () => {
  // Anthropic costs twice the 按量 group; model_ratio 1 is $2 / 1M input.
  const ratios = { 按量: 1, Anthropic: 2, kiro: 1 }
  const inGroups = (
    name: string,
    groups: string[],
    overrides: Partial<PricingModel> = {}
  ) => model(name, { enable_groups: groups, group_ratio: ratios, ...overrides })

  function renderList(family: ModelFamily, selectedGroup?: string) {
    return renderWithI18n(
      <ModelVariantList
        family={family}
        perfMap={new Map()}
        priceOptions={{ selectedGroup }}
        onModelClick={vi.fn()}
      />
    )
  }

  it('names an untagged line after its group instead of Default', () => {
    const family = familyOf(
      inGroups('x', ['Anthropic']),
      inGroups('[按量]x', ['按量']),
      inGroups('[按量]x-thinking', ['按量'])
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual(['Anthropicfrom $4 / 1M', '按量from $2 / 1M'])

    renderList(family)
    expect(screen.getByRole('heading', { name: 'Anthropic' })).toBeVisible()
    expect(screen.queryByText('Default')).toBeNull()
  })

  it('splits a line into one price per group when the groups price it differently', () => {
    const family = familyOf(
      inGroups('x', ['Anthropic', '按量']),
      inGroups('x-thinking', ['Anthropic'])
    )
    renderWithI18n(
      <div data-testid='chips'>
        <FamilyLinePrices family={family} layout='chips' />
      </div>
    )
    expect(
      within(screen.getByTestId('chips'))
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual(['按量from $2 / 1M', 'Anthropicfrom $4 / 1M'])

    renderList(family)
    const standard = screen.getByText('Standard').closest('li') as HTMLElement
    const prices = within(standard).getAllByRole('listitem')
    expect(prices.map((price) => price.textContent)).toEqual([
      expect.stringMatching(/^按量Input\$2.*Output\$6/),
      expect.stringMatching(/^AnthropicInput\$4.*Output\$12/),
    ])
  })

  it('names the group of a one-group row in a line spanning several groups', () => {
    const family = familyOf(
      inGroups('x', ['Anthropic', '按量']),
      inGroups('x-thinking', ['Anthropic'])
    )
    renderList(family)
    const thinking = screen.getByText('thinking').closest('li') as HTMLElement
    expect(within(thinking).getByTitle('Anthropic')).toBeVisible()
  })

  it('keeps one chip when every group prices the line the same', () => {
    const family = familyOf(
      inGroups('[按量]x', ['按量', 'kiro']),
      inGroups('[按量]x-thinking', ['按量', 'kiro'])
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual(['按量from $2 / 1M'])
  })

  it('keeps one unlabelled price per row while a group filter is selected', () => {
    const family = familyOf(
      inGroups('x', ['Anthropic', '按量']),
      inGroups('x-thinking', ['Anthropic', '按量'])
    )
    renderList(family, 'Anthropic')
    const standard = screen.getByText('Standard').closest('li') as HTMLElement
    expect(within(standard).queryByRole('listitem')).toBeNull()
    expect(within(standard).queryByTitle('Anthropic')).toBeNull()
    expect(standard).toHaveTextContent(/Input\$4.*Output\$12/)
  })

  it('keeps Default on an untagged line whose group is also a line tag', () => {
    const family = familyOf(
      inGroups('x', ['按量']),
      inGroups('[按量]x', ['按量'], { model_ratio: 0.5 })
    )
    renderWithI18n(
      <div data-testid='chips'>
        <FamilyLinePrices family={family} layout='chips' />
      </div>
    )
    expect(
      within(screen.getByTestId('chips'))
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual(['Default · 按量from $2 / 1M', '按量from $1 / 1M'])

    renderList(family)
    expect(
      screen.getAllByRole('heading', { level: 4 }).map((h) => h.textContent)
    ).toEqual(['Default · 按量', '按量'])
  })

  it('prices a group without a configured ratio at 1 under its own name', () => {
    const family = familyOf(
      inGroups('x', ['按量', 'Anthropic']),
      // vip2 has no ratio, so it bills at 1 like the summary price assumes.
      inGroups('x-thinking', ['vip2'], { model_ratio: 0.1 })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual(
      expect.arrayContaining([
        '按量from $2 / 1M',
        'vip2from $0.2 / 1M',
        'Anthropicfrom $4 / 1M',
      ])
    )
  })

  it('does not split a line by group when one of its variants has no group', () => {
    const family = familyOf(
      inGroups('x', ['按量', 'Anthropic']),
      inGroups('x-thinking', [], { model_ratio: 0.1 })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual(['from $0.2 / 1M'])
  })

  it('keeps Default on a split untagged group that is also a line tag', () => {
    const family = familyOf(
      inGroups('x', ['按量', 'Anthropic']),
      inGroups('[按量]x', ['按量'], { model_ratio: 0.5 }),
      inGroups('[按量]x-thinking', ['按量'], { model_ratio: 0.5 })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual([
      'Default · 按量from $2 / 1M',
      'Anthropicfrom $4 / 1M',
      '按量from $1 / 1M',
    ])
  })

  it('names a split tagged line by its tag and its other groups by tag · group', () => {
    const family = familyOf(
      inGroups('[kiro]x', ['kiro', '按量'], {
        group_ratio: { kiro: 1, 按量: 2 },
      }),
      inGroups('[kiro]x-thinking', ['kiro', '按量'], {
        group_ratio: { kiro: 1, 按量: 2 },
      })
    )
    renderWithI18n(<FamilyLinePrices family={family} layout='chips' />)
    expect(
      screen.getAllByRole('listitem').map((chip) => chip.textContent)
    ).toEqual(['kirofrom $2 / 1M', 'kiro · 按量from $4 / 1M'])
  })

  it('leaves the group off rows that share every group the line header names', () => {
    const family = familyOf(
      inGroups('[按次]x', ['按量', 'kiro'], {
        quota_type: 1,
        model_price: 0.1,
      }),
      inGroups('[按次]x-thinking', ['按量', 'kiro'], {
        quota_type: 1,
        model_price: 0.1,
      })
    )
    renderList(family)
    // Same ratio: groups are listed by name, Latin before CJK.
    expect(screen.getByText('Group kiro, 按量')).toBeVisible()
    for (const label of ['Standard', 'thinking']) {
      const row = screen.getByText(label).closest('li') as HTMLElement
      expect(within(row).queryByTitle('kiro, 按量')).toBeNull()
    }
  })

  it('keeps the group on a row that is in only some of the line header groups', () => {
    const family = familyOf(
      inGroups('[按次]x', ['按量', 'kiro'], {
        quota_type: 1,
        model_price: 0.1,
      }),
      inGroups('[按次]x-thinking', ['kiro'], {
        quota_type: 1,
        model_price: 0.1,
      })
    )
    renderList(family)
    expect(screen.getByText('Group kiro, 按量')).toBeVisible()
    const thinking = screen.getByText('thinking').closest('li') as HTMLElement
    expect(within(thinking).getByTitle('kiro')).toBeVisible()
    const standard = screen.getByText('Standard').closest('li') as HTMLElement
    expect(within(standard).queryByTitle('kiro, 按量')).toBeNull()
  })

  it('names the groups of a tagged line that differ from its tag', () => {
    const family = familyOf(
      inGroups('[正价kiro]x', ['kiro']),
      inGroups('[按量]x', ['按量'])
    )
    renderList(family)
    expect(screen.getByRole('heading', { name: '正价kiro' })).toBeVisible()
    expect(screen.getByText('Group kiro')).toBeVisible()
    expect(screen.getByRole('heading', { name: '按量' })).toBeVisible()
    expect(screen.queryByText('Group 按量')).toBeNull()
  })
})

describe('models that ordinary requests pay at the model-level price', () => {
  // A model a provider plugin relays, or an ordinary channel serves, next to
  // a plugin that prices it as a task: ordinary requests pay the model-level
  // price, which the single-model card shows, so the family views do too.
  const seconds = {
    seconds: { type: 'number', unit: 'second' },
  } satisfies BillingUsageSchema
  function dualUse(name: string, overrides: Partial<PricingModel> = {}) {
    return model(name, {
      model_ratio: 1.5,
      completion_ratio: 4,
      enable_groups: ['default', 'vip'],
      group_ratio: { default: 1, vip: 2 },
      billing_usage_schema: seconds,
      ordinary_pricing: true,
      billing_plugin_variants: [
        {
          plugin_key: 'video',
          plugin_name: 'Video',
          billing_mode: 'tiered_expr',
          billing_expr: '',
          billing_usage_schema: seconds,
        },
      ],
      ...overrides,
    })
  }

  it('prices the line chips and the variant row by the model ratio in each group', () => {
    const family = familyOf(dualUse('vid'), dualUse('vid-thinking'))
    renderWithI18n(
      <>
        <div data-testid='chips'>
          <FamilyLinePrices family={family} layout='chips' />
        </div>
        <div data-testid='row'>
          <VariantPrice model={family.variants[0].model} />
        </div>
      </>
    )
    expect(
      within(screen.getByTestId('chips'))
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual(['defaultfrom $3 / 1M', 'vipfrom $6 / 1M'])
    expect(screen.getByTestId('row')).toHaveTextContent(/Input\$3.*Output\$12/)
    expect(screen.queryByText('Not configured')).toBeNull()
  })

  it('lists its groups apart and keeps its cached price for the table', () => {
    const listed = dualUse('vid', { cache_ratio: 0.1 })
    expect(getSplitPriceGroups(listed)).toEqual(['default', 'vip'])
    expect(hasCachedPrice(listed)).toBe(true)
  })

  it('shows the per-request price in the group chips of its model card', () => {
    const perRequest = model('img', {
      quota_type: 1,
      model_ratio: 0,
      model_price: 0.04,
      enable_groups: ['default', 'vip'],
      group_ratio: { default: 1, vip: 2 },
      ordinary_pricing: true,
      billing_plugin_variants: [
        {
          plugin_key: 'images',
          plugin_name: 'Images',
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("images", u("image_count") * 0.05)',
          billing_usage_schema: {
            image_count: { type: 'number', unit: 'count' },
          },
        },
      ],
    })
    renderWithI18n(<ModelCard model={perRequest} onClick={vi.fn()} />)
    const chips = within(
      screen.getByRole('group', { name: 'Group Pricing' })
    ).getAllByRole('listitem')
    expect(chips.map((chip) => chip.textContent)).toEqual([
      'default$0.04 / request',
      'vip$0.08 / request',
    ])
  })
})

describe('providers that serve different groups', () => {
  const seconds = { seconds: { type: 'number', unit: 'second' } } as const

  /** `default` pays Cheap, `vip` pays Dear, and nobody quotes `trial`. */
  function perGroup(name: string) {
    return model(name, {
      enable_groups: ['default', 'trial', 'vip'],
      group_ratio: { default: 1, trial: 1.5, vip: 2 },
      billing_usage_schema: seconds,
      billing_plugin_variants: [
        { key: 'cheap', group: 'default', price: 0.1 },
        { key: 'dear', group: 'vip', price: 0.2 },
      ].map(({ key, group, price }) => ({
        plugin_key: key,
        plugin_name: key,
        enable_groups: [group],
        billing_expr: `tier("base", u("seconds") * ${price})`,
        billing_usage_schema: seconds,
      })),
    })
  }
  const chips = () =>
    screen.getAllByRole('listitem').map((chip) => chip.textContent)

  it('prices each group of a line by its own provider and says where there is no price', () => {
    renderWithI18n(
      <FamilyLinePrices
        family={familyOf(perGroup('vid'), perGroup('vid-thinking'))}
        layout='chips'
      />
    )
    expect(chips()).toEqual([
      'defaultfrom $0.1 / s',
      'trialNo available price',
      'vipfrom $0.4 / s',
    ])
  })

  it('compares variants after applying the ratio of a provider once', () => {
    const cheaper = {
      ...perGroup('vid'),
      enable_groups: ['default', 'vip'],
      group_ratio: { default: 3, vip: 1.5 },
    }
    const dearer = {
      ...perGroup('vid-thinking'),
      enable_groups: ['default', 'vip'],
      group_ratio: { default: 1, vip: 1 },
      billing_mode: 'tiered_expr',
      billing_expr: 'tier("base", u("seconds") * 0.35)',
      billing_plugin_variants: undefined,
    }
    renderWithI18n(
      <FamilyLinePrices family={familyOf(cheaper, dearer)} layout='chips' />
    )
    expect(screen.getByRole('listitem')).toHaveTextContent('from $0.3 / s')
  })

  it('shows a variant the price of the selected group', () => {
    const listed = perGroup('vid')
    const { rerender } = renderWithI18n(
      <VariantPrice model={listed} options={{ selectedGroup: 'vip' }} />
    )
    expect(screen.getByText(/\$0\.4/)).toBeVisible()
    rerender(
      <I18nextProvider i18n={i18n}>
        <VariantPrice model={listed} options={{ selectedGroup: 'trial' }} />
      </I18nextProvider>
    )
    expect(screen.getByText('No available price')).toBeVisible()
  })

  it('sorts families from high to low by the provider of the selected group', () => {
    const vid = familyOf(perGroup('vid'), perGroup('vid-thinking'))
    const other = familyOf(
      model('img', { quota_type: 1, model_price: 0.15 }),
      model('img-thinking', { quota_type: 1, model_price: 0.15 })
    )
    for (const { model: listed } of vid.variants) {
      for (const variant of listed.billing_plugin_variants ?? []) {
        variant.billing_usage_examples = [
          { label: '1s', facts: { seconds: 1 } },
        ]
      }
    }
    const order = (group: string) =>
      sortModelFamilies(
        [vid, other],
        SORT_OPTIONS.REQUEST_PRICE_HIGH,
        undefined,
        group
      ).map((family) => family.title)
    expect(order('default')).toEqual([other.title, vid.title])
    expect(order('vip')).toEqual([vid.title, other.title])
  })
})
