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
import { render, renderHook, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import { PricingSidebar } from '../components/pricing-sidebar'
import { PricingTable } from '../components/pricing-table'
import {
  PricingToolbar,
  type PricingToolbarProps,
} from '../components/pricing-toolbar'
import { QUOTA_TYPES } from '../constants'
import { useFilters } from '../hooks/use-filters'
import {
  effectiveFilterValues,
  filterAndSortModels,
  filterByQuotaType,
} from '../lib/filters'
import {
  ALL_FILTER_SECTIONS,
  DEFAULT_FILTER_SECTIONS,
  type ModelSquareFilterSections,
} from '../lib/model-variants'
import type { PricingModel } from '../types'
import { squareSettings } from './model-square-test-utils'

// A stale link: the tag and endpoint type sections are hidden by default.
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useSearch: () => ({ tag: 'x', endpointType: 'openai' }),
}))

function toolbarProps(): PricingToolbarProps {
  return {
    filteredCount: 2,
    totalCount: 2,
    sortBy: 'name',
    tokenUnit: 'M',
    showRechargePrice: false,
    viewMode: 'card',
    quotaTypeFilter: 'all',
    endpointTypeFilter: 'all',
    vendorFilter: 'all',
    groupFilter: 'all',
    tagFilter: 'all',
    onSortChange: vi.fn(),
    onTokenUnitChange: vi.fn(),
    onRechargePriceChange: vi.fn(),
    onViewModeChange: vi.fn(),
    onQuotaTypeChange: vi.fn(),
    onEndpointTypeChange: vi.fn(),
    onVendorChange: vi.fn(),
    onGroupChange: vi.fn(),
    onTagChange: vi.fn(),
    vendors: [],
    groups: ['default', 'premium'],
    groupRatios: { default: 1, premium: 3 },
    tags: [],
    models: [],
    hasActiveFilters: false,
    activeFilterCount: 0,
    onClearFilters: vi.fn(),
  }
}

describe('pricing controls', () => {
  it('marks recharge-gated group filters with their access requirement', () => {
    const props = toolbarProps()

    render(
      <PricingSidebar
        {...props}
        groups={['default', 'premium', 'partner']}
        groupAccess={{
          premium: { min_topup: 50, whitelist_only: false },
          partner: { min_topup: 0, whitelist_only: true },
        }}
      />
    )

    expect(
      screen.getByRole('button', { name: /^premium\s*Top-up ≥ 50\s*x3$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^partner\s*Restricted$/ })
    ).toBeVisible()
    expect(screen.getByRole('button', { name: /^default\s*x1$/ })).toBeVisible()
  })

  it('marks a new top-up activity before, during and after its time', () => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 31), toFake: ['Date'] })
    const start = Date.UTC(2027, 0, 5) / 1000
    const access = {
      event: {
        min_topup: 50,
        whitelist_only: false,
        starts_at: start,
        ends_at: start + 86_400,
      },
    }
    const view = () => (
      <PricingSidebar
        {...toolbarProps()}
        groups={['event']}
        groupAccess={access}
      />
    )
    try {
      const { rerender } = render(view())
      const badge = () => {
        const element = screen
          .getByRole('button', { name: /^event/ })
          .querySelector<HTMLElement>('[data-group-access-badge]')
        if (!element) throw new Error('no badge')
        return element
      }

      expect(badge()).toHaveTextContent('New top-up ≥ 50 · Not started')

      vi.setSystemTime(start * 1000)
      rerender(view())
      expect(badge().textContent).toBe('New top-up ≥ 50')
      expect(badge().title).toMatch(
        /^Only top-ups in this time count: 2027-01-0\d .* to 2027-01-0\d /
      )

      vi.setSystemTime((start + 86_400) * 1000)
      rerender(view())
      expect(badge().textContent).toBe('Restricted')
      expect(badge().title).toBe('The top-up activity has ended')
    } finally {
      vi.useRealTimers()
    }
  })

  it('marks recharge-gated groups in the table view Groups column', () => {
    const model: PricingModel = {
      id: 1,
      model_name: 'gated-model',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['premium', 'partner'],
    }

    render(
      <PricingTable
        models={[model]}
        groupAccess={{
          premium: { min_topup: 50, whitelist_only: false },
          partner: { min_topup: 0, whitelist_only: true },
        }}
      />
    )

    const row = screen.getByRole('row', { name: /gated-model/ })
    expect(within(row).getByText('Top-up ≥ 50')).toBeVisible()
    expect(within(row).getByText('Restricted')).toBeVisible()
  })

  it('updates table prices when the token unit changes', () => {
    const model: PricingModel = {
      id: 1,
      model_name: 'token-model',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 2,
      enable_groups: [],
    }
    const { rerender } = render(<PricingTable models={[model]} tokenUnit='M' />)
    const row = () => screen.getByRole('row', { name: /token-model/ })
    expect(row()).toHaveTextContent('USD / 1M tokens')
    rerender(<PricingTable models={[model]} tokenUnit='K' />)
    expect(row()).toHaveTextContent('USD / 1K tokens')
    expect(within(row()).getByText('Input').parentElement).toHaveTextContent(
      '0.002'
    )
  })

  it('marks free group filters with a not charged badge', () => {
    const props = toolbarProps()

    render(
      <PricingSidebar
        {...props}
        groups={['default', 'welfare']}
        groupRatios={{ default: 1, welfare: 1 }}
        freeGroups={['welfare']}
      />
    )

    expect(
      screen.getByRole('button', { name: /^welfare\s*Not charged\s*x1$/ })
    ).toBeVisible()
    expect(screen.getByRole('button', { name: /^default\s*x1$/ })).toBeVisible()
  })

  it('marks only free groups in the table view Groups column', () => {
    const model: PricingModel = {
      id: 1,
      model_name: 'welfare-model',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['default', 'welfare'],
    }

    render(<PricingTable models={[model]} freeGroups={['welfare']} />)

    const row = screen.getByRole('row', { name: /welfare-model/ })
    const badges = within(row).getAllByText('Not charged')
    expect(badges).toHaveLength(1)
    expect(badges[0].closest('[data-free-group-badge]')).toBeVisible()
    expect(
      badges[0].closest('[data-free-group-badge]')?.parentElement
    ).toHaveTextContent('welfare')
  })

  describe('table prices by group', () => {
    const twoGroupModel = (
      overrides: Partial<PricingModel> = {}
    ): PricingModel => ({
      id: 1,
      model_name: 'two-group-model',
      quota_type: 1,
      model_price: 0.5,
      model_ratio: 0,
      completion_ratio: 1,
      enable_groups: ['default', 'premium'],
      group_ratio: { default: 1, premium: 3 },
      ...overrides,
    })

    function cellOf(column: string) {
      const index = screen
        .getAllByRole('columnheader')
        .findIndex((header) => header.textContent?.trim() === column)
      const row = screen.getByRole('row', { name: /two-group-model/ })
      return within(row).getAllByRole('cell')[index]
    }

    it('lists the price per group when the groups price the model differently', () => {
      render(<PricingTable models={[twoGroupModel()]} />)

      expect(
        within(cellOf('Price'))
          .getAllByRole('listitem')
          .map((item) => item.textContent)
      ).toEqual(['default$0.5/ request', 'premium$1.5/ request'])
    })

    it('keeps one price when every group costs the same', () => {
      render(
        <PricingTable
          models={[twoGroupModel({ group_ratio: { default: 1, premium: 1 } })]}
        />
      )
      expect(within(cellOf('Price')).queryByRole('listitem')).toBeNull()
    })

    it('keeps one price for the selected group while a group filter is active', () => {
      render(
        <PricingTable models={[twoGroupModel()]} selectedGroup='premium' />
      )
      const price = cellOf('Price')
      expect(within(price).queryByRole('listitem')).toBeNull()
      expect(price).toHaveTextContent('1.5')
    })

    it('shows a special billing expression once instead of once per group', () => {
      render(
        <PricingTable
          models={[
            twoGroupModel({
              quota_type: 0,
              billing_mode: 'tiered_expr',
              billing_expr: 'p > 100 ? p * 2 : c * 3',
            }),
          ]}
        />
      )
      expect(
        within(cellOf('Price')).getAllByText('Special billing expression')
      ).toHaveLength(1)
    })

    it('splits the cached price by group next to a split price', () => {
      render(
        <PricingTable
          models={[
            twoGroupModel({
              quota_type: 0,
              model_ratio: 1,
              cache_ratio: 0.1,
            }),
          ]}
        />
      )
      expect(
        within(cellOf('Cached'))
          .getAllByRole('listitem')
          .map((item) => item.textContent)
      ).toEqual(['default$0.2/ 1M', 'premium$0.6/ 1M'])
    })
  })

  it('shows no free badge when the backend sends no free groups', () => {
    const model: PricingModel = {
      id: 1,
      model_name: 'legacy-model',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['welfare'],
    }

    render(<PricingTable models={[model]} />)

    const row = screen.getByRole('row', { name: /legacy-model/ })
    expect(within(row).queryByText('Not charged')).not.toBeInTheDocument()
  })

  it.each<{
    name: string
    pricing: Partial<PricingModel>
    matches: string[]
  }>([
    { name: 'legacy token pricing', pricing: {}, matches: ['token'] },
    {
      name: 'legacy per-request pricing',
      pricing: { quota_type: 1, model_price: 0.01 },
      matches: ['request'],
    },
    {
      name: 'dynamic fixed pricing with a legacy token quota type',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("request", fixed(0.01))',
      },
      matches: ['request'],
    },
    {
      name: 'free dynamic per-request pricing',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr: 'v1:tier("free", fixed(0))',
      },
      matches: ['request'],
    },
    {
      name: 'request-dependent fixed tiers with an extra multiplier',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr:
          '(param("quality") == "hd" ? tier("hd", fixed(0.02)) : tier("base", fixed(0.01))) * (header("x-fast") == "true" ? 2 : 1)',
      },
      matches: ['request'],
    },
    {
      name: 'mixed pricing across nested time tiers classified only as token-based',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr:
          'hour("UTC") < 12 ? (len < 1000 ? tier("short", fixed(0.01)) : tier("long", p * 2 + c * 8)) : tier("night", fixed(0.02))',
      },
      matches: ['token'],
    },
    {
      name: 'mixed pricing overriding a legacy request quota type',
      pricing: {
        quota_type: 1,
        billing_mode: 'tiered_expr',
        billing_expr:
          'len < 1000 ? tier("short", fixed(0.01)) : tier("long", p * 2 + c * 8)',
      },
      matches: ['token'],
    },
    {
      name: 'dynamic token pricing overriding a legacy request quota type',
      pricing: {
        quota_type: 1,
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("base", p * 2 + c * 8)',
      },
      matches: ['token'],
    },
    {
      name: 'token pricing with fixed syntax only in its tier label',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("fixed(0.01)", p * 2)',
      },
      matches: ['token'],
    },
    {
      name: 'task usage retaining its separate category',
      pricing: {
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("base", u("seconds") * 0.4)',
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
      },
      matches: ['task'],
    },
    {
      name: 'a plugin model whose ordinary requests pay a token ratio',
      pricing: {
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
        ordinary_pricing: true,
        billing_plugin_variants: [
          {
            plugin_key: 'alpha',
            plugin_name: 'Alpha',
            billing_mode: 'tiered_expr',
            billing_expr: '',
            billing_usage_schema: {
              seconds: { type: 'number', unit: 'second' },
            },
          },
        ],
      },
      matches: ['token'],
    },
    {
      name: 'a plugin model without ordinary requests retaining the task category',
      pricing: {
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
        billing_plugin_variants: [
          {
            plugin_key: 'alpha',
            plugin_name: 'Alpha',
            billing_mode: 'tiered_expr',
            billing_expr: '',
            billing_usage_schema: {
              seconds: { type: 'number', unit: 'second' },
            },
          },
        ],
      },
      matches: ['task'],
    },
    {
      name: 'unparseable dynamic pricing retaining its legacy category',
      pricing: {
        quota_type: 1,
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("request", fixed(',
      },
      matches: ['request'],
    },
  ])(
    'keeps filter results and sidebar counts consistent for $name',
    ({ pricing, matches }) => {
      const model: PricingModel = {
        id: 1,
        model_name: 'pricing-model',
        quota_type: 0,
        model_ratio: 1,
        completion_ratio: 1,
        enable_groups: ['default'],
        ...pricing,
      }
      const models = [model]
      render(<PricingSidebar {...toolbarProps()} models={models} />)

      for (const [quotaType, label] of [
        ['token', 'Token-based'],
        ['request', 'Per Request'],
        ['task', 'Task billing'],
      ]) {
        const included = matches.includes(quotaType)
        expect(filterByQuotaType(models, quotaType)).toEqual(
          included ? [model] : []
        )
        expect(
          screen.getByRole('button', {
            name: new RegExp(`^${label}\\s*${included ? 1 : 0}$`),
          })
        ).toBeVisible()
      }
      expect(filterByQuotaType(models, 'all')).toEqual([model])
      expect(
        screen.getByRole('button', { name: /^All Models\s*1$/ })
      ).toBeVisible()
    }
  )

  it('matches the type filter and counts to the selected group when a model has both token and task prices', () => {
    const schema = { seconds: { type: 'number', unit: 'second' } } as const
    const ordinary: PricingModel = {
      id: 2,
      model_name: 'text',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['default'],
    }
    const shared: PricingModel = {
      ...ordinary,
      id: 1,
      model_name: 'shared',
      enable_groups: ['default', 'premium'],
      ordinary_pricing: true,
      ordinary_pricing_groups: ['default'],
      billing_usage_schema: schema,
      billing_plugin_variants: [
        {
          plugin_key: 'video',
          plugin_name: 'Video',
          enable_groups: ['premium'],
          billing_expr: 'tier("video", u("seconds") * 0.4)',
          billing_usage_schema: schema,
        },
      ],
    }
    const models = [shared, ordinary]
    const props = { ...toolbarProps(), models }
    const filters = {
      group: 'premium',
      search: '',
      vendor: 'all',
      endpointType: 'all',
      tag: 'all',
      sortBy: 'name',
    }
    const { rerender } = render(<PricingSidebar {...props} />)
    expect(
      screen.getByRole('button', { name: /^Token-based\s*2$/ })
    ).toBeVisible()
    rerender(<PricingSidebar {...props} groupFilter='premium' />)
    expect(
      filterAndSortModels(models, { ...filters, quotaType: 'task' })
    ).toEqual([shared])
    expect(
      filterAndSortModels(models, { ...filters, quotaType: 'token' })
    ).toEqual([])
    expect(
      screen.getByRole('button', { name: /^Task billing\s*1$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Token-based\s*0$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^All Models\s*1$/ })
    ).toBeVisible()
  })

  it('counts each model once per filter and updates counts when the catalog changes', () => {
    const props = toolbarProps()
    const base: PricingModel = {
      id: 1,
      model_name: 'text-model',
      vendor_name: 'Vendor A',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['default'],
      tags: 'Chat,chat',
      supported_endpoint_types: ['openai', 'openai'],
    }
    const models: PricingModel[] = [
      base,
      {
        ...base,
        id: 2,
        model_name: 'image-model',
        quota_type: 1,
        tags: 'chat,Image',
        supported_endpoint_types: ['image-generation'],
      },
      {
        ...base,
        id: 3,
        model_name: 'task-model',
        vendor_name: 'Vendor B',
        tags: 'Video',
        supported_endpoint_types: ['openai-video'],
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
      },
    ]
    const sidebarProps = {
      ...props,
      // The duplicate id must not add a second Vendor A option.
      vendors: [
        { id: 1, name: 'Vendor A' },
        { id: 2, name: 'Vendor B' },
        { id: 4, name: 'Vendor A' },
      ],
      tags: ['Chat', 'Image', 'Video'],
    }
    const { rerender } = render(
      <PricingSidebar {...sidebarProps} models={models} />
    )

    expect(
      screen.getByRole('button', { name: /^All Vendors\s*3$/ })
    ).toBeVisible()
    expect(screen.getByRole('button', { name: /^Vendor A\s*2$/ })).toBeVisible()
    expect(screen.getByRole('button', { name: /^Vendor B\s*1$/ })).toBeVisible()
    expect(screen.getByRole('button', { name: /^Chat\s*2$/ })).toBeVisible()
    expect(screen.getByRole('button', { name: /^Chat\s*1$/ })).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Token-based\s*1$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Per Request\s*1$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Task billing\s*1$/ })
    ).toBeVisible()

    rerender(<PricingSidebar {...sidebarProps} models={[models[1]]} />)
    expect(
      screen.getByRole('button', { name: /^All Vendors\s*1$/ })
    ).toBeVisible()
    expect(screen.getByRole('button', { name: /^Vendor A\s*1$/ })).toBeVisible()
    expect(screen.queryByRole('button', { name: /^Vendor B\s*1$/ })).toBeNull()
    expect(screen.getByRole('button', { name: /^Chat\s*1$/ })).toBeVisible()
    expect(screen.getByRole('button', { name: /^Chat\s*0$/ })).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Token-based\s*0$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Task billing\s*0$/ })
    ).toBeVisible()
  })

  it('counts request-priced expressions under Per Request so the pricing type counts add up to all models', () => {
    const props = toolbarProps()
    const base: PricingModel = {
      id: 1,
      model_name: 'legacy-token',
      quota_type: 0,
      model_ratio: 1,
      completion_ratio: 1,
      enable_groups: ['default'],
    }
    const models: PricingModel[] = [
      base,
      { ...base, id: 2, model_name: 'legacy-request', quota_type: 1 },
      {
        ...base,
        id: 3,
        model_name: 'expression-request',
        quota_type: 1,
        model_price: 0.35,
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("request", fixed(0.35))',
      },
      {
        ...base,
        id: 4,
        model_name: 'expression-token',
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("base", p * 2 + c * 8)',
      },
      {
        ...base,
        id: 5,
        model_name: 'task-model',
        billing_mode: 'tiered_expr',
        billing_expr: 'tier("base", u("seconds") * 0.4)',
        billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
      },
    ]
    render(<PricingSidebar {...props} models={models} />)

    expect(
      screen.getByRole('button', { name: /^All Models\s*5$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Token-based\s*2$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Per Request\s*2$/ })
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^Task billing\s*1$/ })
    ).toBeVisible()
    expect(
      filterByQuotaType(models, QUOTA_TYPES.REQUEST).map(
        (model) => model.model_name
      )
    ).toEqual(['legacy-request', 'expression-request'])
    expect(
      filterByQuotaType(models, QUOTA_TYPES.TOKEN).map(
        (model) => model.model_name
      )
    ).toEqual(['legacy-token', 'expression-token'])
  })

  it('changes the token unit and keeps the selected unit pressed when clicked again', async () => {
    const props = toolbarProps()
    const user = userEvent.setup()
    const { rerender } = render(<PricingToolbar {...props} />)
    await user.click(screen.getByRole('button', { name: '/1K' }))
    expect(props.onTokenUnitChange).toHaveBeenCalledWith('K')
    rerender(<PricingToolbar {...props} tokenUnit='K' />)
    const selected = screen.getByRole('button', { name: '/1K' })
    expect(selected).toHaveAttribute('aria-pressed', 'true')
    await user.click(selected)
    expect(selected).toHaveAttribute('aria-pressed', 'true')
    expect(props.onTokenUnitChange).toHaveBeenCalledTimes(1)
  })

  it('changes the recharge display mode with an accessible selected state', async () => {
    const props = toolbarProps()
    const user = userEvent.setup()
    const { rerender } = render(<PricingToolbar {...props} />)
    await user.click(screen.getByRole('button', { name: 'Recharge' }))
    expect(props.onRechargePriceChange).toHaveBeenCalledWith(true)
    rerender(<PricingToolbar {...props} showRechargePrice />)
    expect(screen.getByRole('button', { name: 'Recharge' })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
    expect(screen.getByRole('button', { name: 'Standard' })).toHaveAttribute(
      'aria-pressed',
      'false'
    )
  })

  it('switches to table view with the keyboard and exposes the selected view', async () => {
    const props = toolbarProps()
    const user = userEvent.setup()
    const { rerender } = render(<PricingToolbar {...props} />)
    const tableButton = screen.getByRole('button', { name: 'Table view' })
    tableButton.focus()
    await user.keyboard('{Enter}')
    expect(props.onViewModeChange).toHaveBeenCalledWith('table')
    rerender(<PricingToolbar {...props} viewMode='table' />)
    expect(tableButton).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'Card view' })).toHaveAttribute(
      'aria-pressed',
      'false'
    )
  })

  it('selects price sorting from the shared dropdown', async () => {
    const props = toolbarProps()
    const user = userEvent.setup()
    render(<PricingToolbar {...props} />)
    await user.click(screen.getByRole('button', { name: 'Name' }))
    await user.click(
      screen.getByRole('menuitem', { name: 'Input Price: Low to High' })
    )
    expect(props.onSortChange).toHaveBeenCalledWith('input-price-low')
  })

  it('lists the model order sorts above the name and price sorts', async () => {
    const props = { ...toolbarProps(), sortBy: 'recommended' }
    const user = userEvent.setup()
    render(<PricingToolbar {...props} />)
    await user.click(screen.getByRole('button', { name: 'Recommended' }))
    const [orderGroup, otherGroup] = within(
      await screen.findByRole('menu')
    ).getAllByRole('group')
    expect(
      within(orderGroup)
        .getAllByRole('menuitem')
        .map((item) => item.textContent)
    ).toEqual(['Recommended', 'Most requests', 'Most tokens'])
    expect(within(otherGroup).getAllByRole('menuitem')[0]).toHaveTextContent(
      'Name'
    )
    await user.click(
      within(orderGroup).getByRole('menuitem', { name: 'Most requests' })
    )
    expect(props.onSortChange).toHaveBeenCalledWith('requests')
  })

  it('opens mobile filters from the left, selects a group, and restores focus on close', async () => {
    const props = toolbarProps()
    const user = userEvent.setup()
    const { rerender } = render(<PricingToolbar {...props} />)
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    const dialog = await screen.findByRole('dialog', { name: 'Filter' })
    expect(dialog).toHaveAttribute('data-side', 'left')
    expect(within(dialog).getByRole('button', { name: 'Reset' })).toBeDisabled()
    await user.click(within(dialog).getByRole('button', { name: /premium/ }))
    expect(props.onGroupChange).toHaveBeenCalledWith('premium')
    rerender(
      <PricingToolbar
        {...props}
        groupFilter='premium'
        hasActiveFilters
        activeFilterCount={1}
      />
    )
    expect(
      within(dialog).getByRole('button', { name: /premium/ })
    ).toHaveAttribute('aria-pressed', 'true')
    await user.click(within(dialog).getByRole('button', { name: 'Reset' }))
    expect(props.onClearFilters).toHaveBeenCalledOnce()
    await user.keyboard('{Escape}')
    expect(await screen.findByRole('button', { name: /Filter/ })).toHaveFocus()
  })
})

describe('filter sections', () => {
  const NO_SECTIONS: ModelSquareFilterSections = {
    groups: false,
    vendors: false,
    tags: false,
    quota_types: false,
    endpoint_types: false,
  }
  const sectionTitles = [
    'Groups',
    'All Vendors',
    'Model Tags',
    'Pricing Type',
    'Endpoint Type',
  ]
  const shownSections = (container: HTMLElement) =>
    sectionTitles.filter(
      (name) => within(container).queryByRole('button', { name }) !== null
    )

  it('hides model tags and endpoint types by default in the sidebar', () => {
    const { container } = render(
      <PricingSidebar {...toolbarProps()} sections={DEFAULT_FILTER_SECTIONS} />
    )
    expect(shownSections(container)).toEqual([
      'Groups',
      'All Vendors',
      'Pricing Type',
    ])
    expect(screen.getByRole('heading', { name: 'Filter' })).toBeVisible()
    expect(screen.getByText('Refine the model list.')).toBeVisible()
  })

  it('shows all five sections when every section is on or none is given', () => {
    const view = render(
      <PricingSidebar {...toolbarProps()} sections={ALL_FILTER_SECTIONS} />
    )
    expect(shownSections(view.container)).toEqual(sectionTitles)
    view.unmount()
    const plain = render(<PricingSidebar {...toolbarProps()} />)
    expect(shownSections(plain.container)).toEqual(sectionTitles)
  })

  it('shows the same sections in the mobile drawer', async () => {
    const user = userEvent.setup()
    render(
      <PricingToolbar {...toolbarProps()} sections={DEFAULT_FILTER_SECTIONS} />
    )
    await user.click(screen.getByRole('button', { name: 'Filter' }))
    const dialog = await screen.findByRole('dialog', { name: 'Filter' })
    expect(shownSections(dialog)).toEqual([
      'Groups',
      'All Vendors',
      'Pricing Type',
    ])
    expect(dialog).toHaveAccessibleDescription('Refine the model list.')
    // The drawer's own header names it; the sidebar inside does not repeat it.
    expect(
      within(dialog).getAllByRole('heading', { name: 'Filter' })
    ).toHaveLength(1)
    expect(within(dialog).getAllByText('Refine the model list.')).toHaveLength(
      1
    )
    expect(
      within(dialog).getByRole('button', { name: 'Reset' })
    ).toBeInTheDocument()
  })

  it('drops the Filter button and the drawer when no section is shown', () => {
    render(<PricingToolbar {...toolbarProps()} sections={NO_SECTIONS} />)
    expect(screen.queryByRole('button', { name: 'Filter' })).toBeNull()
  })

  it('ignores the value of a hidden section', () => {
    const state = { tag: 'x', endpointType: 'openai', group: 'vip' }
    expect(effectiveFilterValues(state, DEFAULT_FILTER_SECTIONS)).toEqual({
      group: 'vip',
      vendor: 'all',
      tag: 'all',
      quotaType: 'all',
      endpointType: 'all',
    })
    expect(
      effectiveFilterValues(state, { ...ALL_FILTER_SECTIONS, groups: false })
    ).toEqual({
      group: 'all',
      vendor: 'all',
      tag: 'x',
      quotaType: 'all',
      endpointType: 'openai',
    })
  })

  it('does not apply a stale tag or endpoint type parameter of a hidden section', () => {
    const models: PricingModel[] = [
      {
        id: 1,
        model_name: 'tagged',
        quota_type: 0,
        model_ratio: 1,
        completion_ratio: 1,
        enable_groups: ['default'],
        tags: 'x',
        supported_endpoint_types: ['openai'],
      },
      {
        id: 2,
        model_name: 'untagged',
        quota_type: 0,
        model_ratio: 1,
        completion_ratio: 1,
        enable_groups: ['default'],
      },
    ]
    const hidden = squareSettings()
    const { result, rerender } = renderHook(
      ({ settings }) => useFilters(models, settings),
      { initialProps: { settings: hidden } }
    )
    expect(result.current.filteredModels.map((m) => m.model_name)).toEqual([
      'tagged',
      'untagged',
    ])
    expect(result.current.activeFilterCount).toBe(0)
    expect(result.current.hasActiveFilters).toBe(false)
    expect(result.current.tagFilter).toBe('all')

    rerender({
      settings: squareSettings({ filter_sections: ALL_FILTER_SECTIONS }),
    })
    expect(result.current.filteredModels.map((m) => m.model_name)).toEqual([
      'tagged',
    ])
    expect(result.current.activeFilterCount).toBe(2)
    expect(result.current.hasActiveFilters).toBe(true)
    expect(result.current.sections).toEqual(ALL_FILTER_SECTIONS)
  })
})
