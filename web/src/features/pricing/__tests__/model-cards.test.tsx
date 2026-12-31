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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createJSONStorage } from 'zustand/middleware'

import type {
  PerfModelSummary,
  PerfSummaryAllData,
} from '@/features/performance-metrics/types'
import { api } from '@/lib/api'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { CachedPriceCell } from '../components/cached-price-cell'
import { ModelCard } from '../components/model-card'
import { ModelCardGrid } from '../components/model-card-grid'
import { PricingTable } from '../components/pricing-table'
import type { PricingModel } from '../types'
import { familiesOf, LEGACY } from './model-square-test-utils'

function pricingModel(overrides: Partial<PricingModel> = {}): PricingModel {
  return {
    id: 1,
    model_name: 'example-model',
    quota_type: 0,
    model_ratio: 1,
    completion_ratio: 3,
    enable_groups: ['default', 'premium'],
    group_ratio: { default: 1, premium: 3 },
    ...overrides,
  }
}

/**
 * The bars of a status strip, oldest first: those with requests take the
 * colour of their success rate, the others are grey.
 */
function statusBars(strip: HTMLElement) {
  const bars = [...strip.querySelectorAll('span[aria-hidden]')]
  return {
    bars,
    rated: bars.filter(
      (bar) => !bar.classList.contains('bg-muted-foreground/30')
    ),
    grey: bars.filter((bar) =>
      bar.classList.contains('bg-muted-foreground/30')
    ),
  }
}

/** A page summary of the status window, as /api/perf-metrics/summary sends it. */
function perfSummary(
  models: PerfModelSummary[],
  overrides: Partial<PerfSummaryAllData['data']> = {}
): PerfSummaryAllData {
  return {
    success: true,
    data: {
      window_end: Date.parse('2026-09-07T12:37:00Z') / 1000,
      bucket_seconds: 300,
      status_window_hours: 6,
      status_point_seconds: 300,
      status_point_count: 72,
      models,
      ...overrides,
    },
  }
}

let queryClient: QueryClient
const originalStorage = useSystemConfigStore.persist.getOptions().storage
beforeEach(() => {
  const storage = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
    clear: () => storage.clear(),
    key: (index: number) => [...storage.keys()][index] ?? null,
    get length() {
      return storage.size
    },
  })
  useSystemConfigStore.persist.setOptions({
    storage: createJSONStorage(() => localStorage),
  })
  useSystemConfigStore.getState().setConfig({
    currency: { ...DEFAULT_CURRENCY_CONFIG, quotaDisplayType: 'USD' },
  })
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
})
afterEach(() => {
  queryClient.clear()
  useSystemConfigStore
    .getState()
    .setConfig({ currency: { ...DEFAULT_CURRENCY_CONFIG } })
  vi.useRealTimers()
  vi.unstubAllGlobals()
  useSystemConfigStore.persist.setOptions({ storage: originalStorage })
})

describe('model cards', () => {
  it.each(['card', 'table'])(
    'matches the %s billing badge to the selected provider group',
    (view) => {
      const schema = { seconds: { type: 'number', unit: 'second' } } as const
      const model = pricingModel({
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
      })
      const display = (group: string) => (
        <QueryClientProvider client={queryClient}>
          {view === 'card' ? (
            <ModelCard model={model} onClick={vi.fn()} selectedGroup={group} />
          ) : (
            <PricingTable models={[model]} selectedGroup={group} />
          )}
        </QueryClientProvider>
      )
      const { container, rerender } = render(display('default'))
      expect(container).toHaveTextContent('Token-based')
      rerender(display('premium'))
      expect(container).toHaveTextContent('1.2')
      expect(container).toHaveTextContent('Task billing')
      expect(container).not.toHaveTextContent('Token-based')
    }
  )

  it.each(['card', 'table'])(
    'hides the task expression and legacy request price on the %s when filtering out the last provider',
    (view) => {
      const schema = { seconds: { type: 'number', unit: 'second' } } as const
      const expression = 'tier("base",u("seconds") * 0.4)'
      const model = pricingModel({
        quota_type: 1,
        model_price: 0.25,
        billing_mode: 'tiered_expr',
        billing_expr: expression,
        billing_usage_schema: schema,
        billing_plugin_variants: [
          {
            plugin_key: 'video',
            plugin_name: 'Video',
            enable_groups: ['default'],
            billing_expr: expression,
            billing_usage_schema: schema,
          },
        ],
      })
      const display = (group: string) => (
        <QueryClientProvider client={queryClient}>
          {view === 'card' ? (
            <ModelCard model={model} onClick={vi.fn()} selectedGroup={group} />
          ) : (
            <PricingTable models={[model]} selectedGroup={group} />
          )}
        </QueryClientProvider>
      )
      const { container, rerender } = render(display('premium'))
      expect(container).not.toHaveTextContent(/0\.75|1\.2/)
      expect(container).toHaveTextContent('No available price')
      rerender(display('default'))
      expect(container).toHaveTextContent('0.4')
      expect(container).not.toHaveTextContent('No available price')
    }
  )

  it.each([0, 0.25])(
    'keeps a genuine %s per-request price only in its ordinary group after the server hides all providers',
    (price) => {
      const model = pricingModel({
        ordinary_pricing: true,
        ordinary_pricing_groups: ['default'],
        quota_type: 1,
        model_price: price,
      })
      const display = (group: string) => (
        <ModelCard model={model} onClick={vi.fn()} selectedGroup={group} />
      )
      const { container, rerender } = render(display('default'))
      expect(container).toHaveTextContent('Per Request')
      expect(container).toHaveTextContent(`$${price}`)
      rerender(display('premium'))
      expect(container).toHaveTextContent('No available price')
      expect(container).not.toHaveTextContent('Per Request')
    }
  )

  it('uses each provider’s group for the cache price in the all-groups view', () => {
    const model = pricingModel({
      billing_plugin_variants: [
        {
          plugin_key: 'standard',
          plugin_name: 'Standard',
          enable_groups: ['default'],
          billing_expr: 'tier("base",u("cacheReadPrice") * 5 / 1000000)',
          billing_usage_schema: {
            cacheReadPrice: { type: 'number', unit: 'token' },
          },
        },
        {
          plugin_key: 'premium',
          plugin_name: 'Premium',
          enable_groups: ['premium'],
          billing_expr: 'tier("base",u("cacheReadPrice") * 1 / 1000000)',
          billing_usage_schema: {
            cacheReadPrice: { type: 'number', unit: 'token' },
          },
        },
      ],
    })
    const { container, rerender } = render(
      <CachedPriceCell model={model} options={{ tokenUnit: 'M' }} />
    )
    expect(container).toHaveTextContent('$3')
    rerender(
      <CachedPriceCell
        model={model}
        options={{ tokenUnit: 'M', selectedGroup: 'default' }}
      />
    )
    expect(container).toHaveTextContent('$5')
  })

  it('shows separate generic and image cache prices including a free image cache', () => {
    render(
      <CachedPriceCell
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr:
            'tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 0 + c * 30)',
        })}
        options={{ tokenUnit: 'M' }}
      />
    )
    expect(screen.getByText('Cache Read').parentElement).toHaveTextContent(
      '$1.25'
    )
    expect(screen.getByText('Image Cache').parentElement).toHaveTextContent(
      '$0'
    )
  })
  it('shows fixed prices per request in both token display units', () => {
    const model = pricingModel({
      billing_mode: 'tiered_expr',
      billing_expr: 'tier("request", fixed(0.01))',
    })
    const { rerender } = render(
      <ModelCard model={model} onClick={vi.fn()} tokenUnit='K' />
    )
    expect(screen.getByText('$0.01')).toBeVisible()
    expect(screen.getByText('/ request')).toBeVisible()
    rerender(<ModelCard model={model} onClick={vi.fn()} tokenUnit='M' />)
    expect(screen.getByText('$0.01')).toBeVisible()
    expect(screen.queryByText('/ 1M')).not.toBeInTheDocument()
  })
  it('updates the current time tier at a minute boundary and after returning to the page', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-09-07T08:59:59+08:00'))
    const model = pricingModel({
      billing_mode: 'tiered_expr',
      billing_expr:
        'hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 12 ? tier("peak", p * 3 + c * 9) : tier("off_peak", p * 1.5 + c * 4.5)',
    })
    render(<ModelCard model={model} onClick={vi.fn()} tokenUnit='M' />)
    expect(screen.getByText('Current period price')).toBeVisible()
    expect(screen.getByText('$1.5')).toBeVisible()
    act(() => vi.advanceTimersByTime(1000))
    expect(screen.getByText('$3')).toBeVisible()
    act(() => {
      vi.setSystemTime(new Date('2026-09-07T12:00:00+08:00'))
      fireEvent(document, new Event('visibilitychange'))
    })
    expect(screen.getByText('$1.5')).toBeVisible()
  })

  it('copies the complete long model name without opening details', async () => {
    const user = userEvent.setup()
    const onClick = vi.fn()
    const name = 'provider/model-with-a-long-name-and-a-version-suffix-20260906'
    render(
      <ModelCard model={pricingModel({ model_name: name })} onClick={onClick} />
    )
    expect(screen.getByRole('heading', { name })).toHaveAttribute('title', name)
    await user.click(screen.getByRole('button', { name: 'Copy model name' }))
    expect(await navigator.clipboard.readText()).toBe(name)
    expect(onClick).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Details' }))
    expect(onClick).toHaveBeenCalledOnce()
    expect(onClick).toHaveBeenCalledWith(name)
  })

  it('shows missing values without placeholder bars when metrics are unavailable', () => {
    render(<ModelCard model={pricingModel()} onClick={vi.fn()} />)
    const metrics = screen.getByLabelText('Recent performance metrics')
    expect(within(metrics).getAllByText('—')).toHaveLength(2)
    expect(within(metrics).getByText('—s')).toBeVisible()
    expect(within(metrics).getByText('—t/s')).toBeVisible()
    expect(within(metrics).queryByText(/100/)).not.toBeInTheDocument()
    const statusStrip = within(metrics).getByRole('img', {
      name: 'No performance data available',
    })
    expect(statusStrip).toHaveTextContent('—')
    expect(statusStrip.querySelectorAll('[aria-hidden]')).toHaveLength(0)
    expect(screen.getByText('No description available.')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Details' })).toBeEnabled()
  })

  it('draws the status bars 18 px tall, 2 px apart, stretched over the whole strip', () => {
    render(
      <ModelCard
        model={pricingModel()}
        onClick={vi.fn()}
        perf={{
          avg_latency_ms: 1200,
          avg_tps: 42,
          success_rate: 50,
          recent_success_series: [
            { ts: 3600, success_rate: 100 },
            { ts: 18000, success_rate: 0 },
          ],
        }}
      />
    )
    const statusStrip = screen.getByRole('img', {
      name: 'Success rate',
    })
    expect(statusStrip).toHaveClass('h-[18px]', 'w-full', 'gap-0.5')
    expect(statusStrip).not.toHaveClass('justify-end')
    statusBars(statusStrip).bars.forEach((bar) =>
      expect(bar).toHaveClass('h-full', 'flex-1')
    )
  })

  it('shows the numbers and bars of every card from the page summary without a request of its own', () => {
    const request = vi.spyOn(api, 'get')
    const now = Date.parse('2026-09-07T12:37:00Z') / 1000
    const current = now - (now % 300)
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid
          models={[
            pricingModel({ model_name: 'active-model' }),
            pricingModel({ id: 2, model_name: 'quiet-model' }),
          ]}
          onModelClick={vi.fn()}
          perfSummary={perfSummary([
            {
              model_name: 'active-model',
              avg_latency_ms: 1200,
              avg_tps: 42,
              success_rate: 99.8,
              recent_success_series: [{ ts: current, success_rate: 99.8 }],
            },
            {
              model_name: 'quiet-model',
              avg_latency_ms: 800,
              avg_tps: 20,
              success_rate: 50,
              recent_success_series: [
                { ts: current - 3600, success_rate: 0 },
                { ts: current, success_rate: 100 },
              ],
            },
          ])}
        />
      </QueryClientProvider>
    )

    expect(request).not.toHaveBeenCalled()
    const [active, quiet] = screen.getAllByLabelText(
      'Recent performance metrics'
    )
    expect(within(active).getByText('99.80%')).toBeVisible()
    expect(within(active).getByText('1.20s')).toBeVisible()
    const activeBars = statusBars(
      within(active).getByRole('img', { name: 'Success rate' })
    )
    // An unmeasured strip: 36 bars of 10 minutes over the six hours.
    expect(activeBars.bars).toHaveLength(36)
    expect(activeBars.rated).toHaveLength(1)
    expect(activeBars.rated[0]).toHaveClass('bg-emerald-400')
    const quietBars = statusBars(
      within(quiet).getByRole('img', { name: 'Success rate' })
    )
    expect(quietBars.rated.map((bar) => bar.className)).toEqual([
      expect.stringContaining('bg-red-500'),
      expect.stringContaining('bg-emerald-500'),
    ])
    expect(within(quiet).getByText('50.00%')).toBeVisible()
  })

  it.each([
    { ignoreCase: true, unreported: 'Success rate' },
    { ignoreCase: undefined, unreported: 'No performance data available' },
  ])(
    'gives a listed spelling the server did not report the strip named "$unreported" when model_names_ignore_case is $ignoreCase',
    ({ ignoreCase, unreported }) => {
      render(
        <QueryClientProvider client={queryClient}>
          <ModelCardGrid
            models={[
              pricingModel({ model_name: 'Chat-Pro' }),
              pricingModel({ id: 2, model_name: 'chat-pro' }),
              pricingModel({ id: 3, model_name: 'chat-mini' }),
            ]}
            onModelClick={vi.fn()}
            perfSummary={perfSummary(
              [
                {
                  model_name: 'chat-pro',
                  avg_latency_ms: 1200,
                  avg_tps: 42,
                  success_rate: 98.5,
                  recent_success_series: [
                    {
                      ts: Date.parse('2026-09-07T12:35:00Z') / 1000,
                      success_rate: 98.5,
                    },
                  ],
                },
              ],
              { model_names_ignore_case: ignoreCase }
            )}
          />
        </QueryClientProvider>
      )

      const strips = screen.getAllByRole('img')
      expect(strips[0]).toHaveAccessibleName(unreported)
      expect(strips[1]).toHaveAccessibleName('Success rate')
      expect(strips[2]).toHaveAccessibleName('No performance data available')
    }
  )

  it('keeps group, endpoint and tag overflow counts with their own metadata', () => {
    const groups = ['default-with-a-long-group-name', 'premium', 'internal']
    const endpoints = ['openai-response', 'openai', 'claude', 'gemini', 'jina']
    const tags = [
      'video-generation',
      'high-resolution',
      'fast',
      'batch',
      'hd',
      'pro',
    ]
    render(
      <ModelCard
        model={pricingModel({
          enable_groups: groups,
          supported_endpoint_types: endpoints,
          tags: tags.join(','),
        })}
        onClick={vi.fn()}
      />
    )

    const groupField = screen.getByText('Groups').parentElement
    const endpointField = screen.getByText('Endpoints').parentElement
    if (!groupField || !endpointField) {
      throw new Error('Expected labeled group and endpoint fields')
    }
    const tagField = screen.getByRole('group', { name: 'Tags' })
    expect(within(groupField).getByText(groups[0])).toBeVisible()
    expect(within(groupField).getByText('+2')).toHaveAttribute(
      'title',
      groups.slice(1).join(', ')
    )
    expect(
      within(endpointField).getByText('openai-response, openai')
    ).toHaveAttribute('title', endpoints.join(', '))
    expect(within(endpointField).getByText('+3')).toBeVisible()
    expect(
      within(tagField).getByText('video-generation, high-resolution')
    ).toHaveAttribute('title', tags.join(', '))
    expect(within(tagField).getByText('+4')).toBeVisible()
    expect(
      within(screen.getByRole('group', { name: 'Pricing' })).getByText(
        'Token-based'
      )
    ).toBeVisible()
  })

  it('omits metadata fields when the model has no groups, endpoints or tags', () => {
    render(
      <ModelCard
        model={pricingModel({ enable_groups: [] })}
        onClick={vi.fn()}
      />
    )
    expect(screen.queryByText('Groups')).not.toBeInTheDocument()
    expect(screen.queryByText('Endpoints')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('group', { name: 'Tags' })
    ).not.toBeInTheDocument()
  })

  it.each([
    { success_rate: 0, expected: '0.00%' },
    { success_rate: 99.8, expected: '99.80%' },
    { success_rate: Number.NaN, expected: '—' },
  ])(
    'shows $expected for the reported request success rate $success_rate',
    ({ success_rate, expected }) => {
      render(
        <ModelCard
          model={pricingModel()}
          onClick={vi.fn()}
          perf={{ avg_latency_ms: 1200, avg_tps: 42, success_rate }}
        />
      )
      const metrics = screen.getByLabelText('Recent performance metrics')
      expect(within(metrics).getAllByText(expected)[0]).toBeVisible()
      expect(within(metrics).getByText('Status')).toBeVisible()
      expect(within(metrics).getByText('1.20s')).toBeVisible()
      expect(within(metrics).getByText('42.0t/s')).toBeVisible()
    }
  )

  it('keeps group and recharge pricing correct when changing the token unit, including a free cache price', () => {
    const props = {
      model: pricingModel({ cache_ratio: 0 }),
      onClick: vi.fn(),
      selectedGroup: 'premium',
      showRechargePrice: true,
      priceRate: 3,
      usdExchangeRate: 6,
    }
    const { rerender } = render(<ModelCard {...props} tokenUnit='M' />)
    expect(screen.getByText('Input').parentElement).toHaveTextContent(
      /\$3\s*\/\s*1M/
    )
    expect(screen.getByText('Output').parentElement).toHaveTextContent(
      /\$9\s*\/\s*1M/
    )
    expect(screen.getByText('Cached').parentElement).toHaveTextContent(
      /\$0\s*\/\s*1M/
    )
    rerender(<ModelCard {...props} tokenUnit='K' />)
    expect(screen.getByText('Input').parentElement).toHaveTextContent(
      /\$0.003\s*\/\s*1K/
    )
    expect(screen.getByText('Output').parentElement).toHaveTextContent(
      /\$0.009\s*\/\s*1K/
    )
    expect(screen.getByText('Cached').parentElement).toHaveTextContent(
      /\$0\s*\/\s*1K/
    )
  })

  it('shows a per-request price with the selected group and recharge multiplier without a token unit', () => {
    render(
      <ModelCard
        model={pricingModel({ quota_type: 1, model_price: 0.4 })}
        onClick={vi.fn()}
        selectedGroup='premium'
        showRechargePrice
        priceRate={3}
        usdExchangeRate={6}
        tokenUnit='K'
      />
    )
    expect(screen.getByText(/\$0.6/)).toHaveTextContent(/\$0.6\s*\/\s*request/)
    expect(screen.queryByText(/1K|1M/)).not.toBeInTheDocument()
    expect(screen.getAllByText('Per Request')).toHaveLength(1)
    expect(screen.queryByText('Per-request')).not.toBeInTheDocument()
  })

  it('preserves expression prices and makes the selected token unit explicit', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("base", p * 3 + c * 15)',
        })}
        onClick={vi.fn()}
        tokenUnit='K'
        selectedGroup='premium'
        showRechargePrice
        priceRate={3}
        usdExchangeRate={6}
      />
    )
    expect(screen.getByText('Input').parentElement).toHaveTextContent(
      /\$0.0045\s*\/\s*1K/
    )
    expect(screen.getByText('Output').parentElement).toHaveTextContent(
      /\$0.0225\s*\/\s*1K/
    )
  })

  it('shows the cache read price of an expression model after its input and output prices', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("base", p * 0.15 + c * 0.6 + cr * 0.003)',
        })}
        onClick={vi.fn()}
        tokenUnit='M'
        selectedGroup='default'
      />
    )
    expect(screen.getByText('Input').parentElement).toHaveTextContent(
      /\$0.15\s*\/\s*1M/
    )
    expect(screen.getByText('Output').parentElement).toHaveTextContent(
      /\$0.6\s*\/\s*1M/
    )
    expect(screen.getByText('Cache Read').parentElement).toHaveTextContent(
      /\$0.003\s*\/\s*1M/
    )
  })

  it('shows the cache read price once when a plugin provider already lists it as a main price', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_plugin_variants: [
            {
              plugin_key: 'alpha',
              plugin_name: 'Alpha',
              billing_mode: 'tiered_expr',
              billing_expr: 'tier("base", p * 1 + c * 2 + cr * 0.5)',
              billing_usage_schema: {},
            },
          ],
        })}
        onClick={vi.fn()}
        tokenUnit='M'
        selectedGroup='default'
      />
    )
    expect(screen.getAllByText('Cache Read')).toHaveLength(1)
  })

  it('shows the cache read price of an expression model that prices nothing else', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("base", cr * 0.5)',
        })}
        onClick={vi.fn()}
        tokenUnit='M'
        selectedGroup='default'
      />
    )
    expect(screen.getByText('Cache Read').parentElement).toHaveTextContent(
      /\$0.5\s*\/\s*1M/
    )
  })

  it('keeps task price ranges in their actual usage unit instead of the selected token unit', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr:
            'u("mode") == "pro" ? tier("pro", u("seconds") * 0.8) : tier("std", u("seconds") * 0.4)',
          billing_usage_schema: {
            seconds: { type: 'number', unit: 'second' },
            mode: { enum: ['std', 'pro'] },
          },
          // One group: the per-group chips are covered on their own.
          enable_groups: ['default'],
        })}
        onClick={vi.fn()}
        tokenUnit='K'
      />
    )
    expect(screen.getByText(/0.4.*0.8/)).toHaveTextContent(/0.4 – \$0.8/)
    expect(screen.getByText(/^\/\s*s$/)).toBeVisible()
    expect(screen.queryByText(/1K|1M/)).not.toBeInTheDocument()
  })

  it('hides a task usage price left at zero while another usage price is set', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("base", u("count") * 0 + u("seconds") * 0.7)',
          billing_usage_schema: {
            count: {
              type: 'number',
              unit: 'count',
              description: { en: 'Per-task price' },
            },
            seconds: {
              type: 'number',
              unit: 'second',
              description: { en: 'Video generation unit price' },
            },
          },
        })}
        onClick={vi.fn()}
      />
    )
    expect(screen.getByText('Video generation unit price')).toBeVisible()
    expect(screen.queryByText('Per-task price')).not.toBeInTheDocument()
  })

  it('does not show the tier name of a single-tier task price', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("base", u("seconds") * 0.4)',
          billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
        })}
        onClick={vi.fn()}
      />
    )
    expect(screen.getByText(/^\$0\.4$/)).toBeVisible()
    expect(screen.queryByText('(base)')).not.toBeInTheDocument()
  })

  it('shows the unconfigured usage message without inventing a token price', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
        })}
        onClick={vi.fn()}
      />
    )
    expect(
      screen.getByText('Usage-based billing · price not configured')
    ).toBeVisible()
    expect(screen.queryByText('Input')).not.toBeInTheDocument()
  })

  it('shows a spaced task token range with its unit when an example price is present', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr:
            'u("mode") == "pro" ? tier("pro", u("tokens") * 70 / 1000000) : tier("std", u("tokens") * 42 / 1000000)',
          billing_usage_schema: {
            tokens: { type: 'number', unit: 'token' },
            mode: { enum: ['std', 'pro'] },
          },
          billing_usage_examples: [
            { label: '480p · 5s', facts: { tokens: 48000, mode: 'std' } },
          ],
        })}
        onClick={vi.fn()}
        tokenUnit='K'
      />
    )
    expect(screen.getByText('$42 – $70').parentElement).toHaveTextContent(
      '$42 – $70 / 1M token'
    )
    expect(screen.getByText(/480p · 5s ≈/)).toBeVisible()
  })

  it('keeps an unrecognized expression visible with the special billing message', () => {
    const expression =
      'u("seconds") > 30 ? tier("long", u("seconds") * 0.3) : tier("short", u("seconds") * 0.4)'
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: expression,
          billing_usage_schema: { seconds: { type: 'number', unit: 'second' } },
        })}
        onClick={vi.fn()}
      />
    )
    expect(screen.getByText('Special billing expression')).toBeVisible()
    expect(screen.getByText(expression)).toBeVisible()
  })

  it('keeps browsing and shows missing metric values when no summary came', async () => {
    const onModelClick = vi.fn()
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid models={[pricingModel()]} onModelClick={onModelClick} />
      </QueryClientProvider>
    )

    const metrics = screen.getByLabelText('Recent performance metrics')
    expect(within(metrics).getAllByText(/^—/)).toHaveLength(4)
    expect(
      within(metrics).getByRole('img', {
        name: 'No performance data available',
      })
    ).toBeVisible()
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Details' }))
    expect(onModelClick).toHaveBeenCalledWith('example-model')
  })

  it.each([
    { idleColor: 'green', name: 'No issues', className: 'bg-emerald-500' },
    {
      idleColor: 'gray',
      name: 'No performance data available',
      className: 'bg-muted-foreground/30',
    },
  ] as const)(
    'draws a $idleColor strip for a model the summary has no requests of',
    (testCase) => {
      render(
        <QueryClientProvider client={queryClient}>
          <ModelCardGrid
            models={[pricingModel()]}
            onModelClick={vi.fn()}
            perfSummary={perfSummary([], {
              idle_status_color: testCase.idleColor,
            })}
          />
        </QueryClientProvider>
      )

      const { bars } = statusBars(
        screen.getByRole('img', { name: testCase.name })
      )
      expect(bars).toHaveLength(36)
      bars.forEach((bar) => expect(bar).toHaveClass(testCase.className))
    }
  )

  it('shows a loading strip on every card while the summary is pending', () => {
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid
          models={[
            pricingModel(),
            pricingModel({ id: 2, model_name: 'other-model' }),
          ]}
          onModelClick={vi.fn()}
          perfPending
        />
      </QueryClientProvider>
    )

    expect(screen.getAllByRole('img', { name: 'Loading' })).toHaveLength(2)
    expect(
      screen.queryByRole('img', { name: 'No performance data available' })
    ).not.toBeInTheDocument()
  })

  it('paginates the model cards and disables navigation at both boundaries', async () => {
    const models = Array.from({ length: 21 }, (_, index) =>
      pricingModel({ id: index + 1, model_name: `model-${index + 1}` })
    )
    const now = Date.parse('2026-09-07T12:37:00Z') / 1000
    const summary = perfSummary(
      models.map((model) => ({
        model_name: model.model_name,
        avg_latency_ms: 1200,
        avg_tps: 40,
        success_rate: 100,
        recent_success_series: [{ ts: now - (now % 300), success_rate: 100 }],
      }))
    )
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid
          models={models}
          onModelClick={vi.fn()}
          perfSummary={summary}
        />
      </QueryClientProvider>
    )
    expect(screen.getByRole('button', { name: 'Previous page' })).toBeDisabled()
    expect(screen.getAllByRole('heading', { level: 3 })).toHaveLength(20)
    await user.click(screen.getByRole('button', { name: 'Next page' }))
    expect(screen.getAllByRole('heading', { level: 3 })).toHaveLength(1)
    expect(screen.getByRole('heading', { name: 'model-21' })).toBeVisible()
    // The second page reads the same summary.
    expect(screen.getByRole('img', { name: 'Success rate' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Next page' })).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Previous page' }))
    expect(screen.getByRole('heading', { name: 'model-1' })).toBeVisible()
  })

  it('shows every variant of a family page from the one summary, past 50 names', () => {
    // 20 families of 3 variants fill one page: 60 names.
    const models = Array.from({ length: 20 }, (_, family) =>
      ['', '-thinking', '-nothinking'].map((suffix, variant) =>
        pricingModel({
          id: family * 3 + variant + 1,
          model_name: `family-${family}${suffix}`,
        })
      )
    ).flat()
    const families = familiesOf(models, LEGACY)
    const summary = (model_name: string, success_rate: number) => ({
      model_name,
      success_rate,
      avg_latency_ms: 1200,
      avg_tps: 40,
      recent_success_series: [{ ts: 1789387200, success_rate: 100 }],
    })
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid
          models={models}
          families={families}
          onModelClick={vi.fn()}
          perfSummary={perfSummary([
            summary('family-19', 97.5),
            summary('family-18-thinking', 88),
          ])}
        />
      </QueryClientProvider>
    )

    const cardOf = (title: string) =>
      screen
        .getByRole('heading', { name: title })
        .closest<HTMLElement>('[data-slot="card"]') as HTMLElement
    expect(within(cardOf('family-19')).getByText('97.50%')).toBeVisible()
    expect(within(cardOf('family-18')).getByText('88.00%')).toBeVisible()
  })

  it('names the server status window on a card whose model has no data in it', () => {
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid
          models={[pricingModel()]}
          onModelClick={vi.fn()}
          perfSummary={perfSummary([], {
            status_window_hours: 24,
            status_point_seconds: 1200,
            status_point_count: 72,
          })}
        />
      </QueryClientProvider>
    )

    const card = screen
      .getByRole('heading', { name: 'example-model' })
      .closest<HTMLElement>('[data-slot="card"]') as HTMLElement
    expect(within(card).getByRole('img')).toHaveAccessibleName(
      'No performance data available'
    )
    expect(within(card).getByText('Status').closest('dt')).toHaveAttribute(
      'title',
      expect.stringMatching(
        /^Success rate over the last 24 h\..* Each bar covers 40 min and shows the average success rate of its 20 min periods with requests;/
      )
    )
  })

  it('switches the card grid to three columns at the xl breakpoint instead of 2xl', () => {
    render(
      <QueryClientProvider client={queryClient}>
        <ModelCardGrid models={[pricingModel()]} onModelClick={vi.fn()} />
      </QueryClientProvider>
    )
    const grid = screen
      .getByRole('heading', { name: 'example-model' })
      .closest('.grid')
    expect(grid).toHaveClass('xl:grid-cols-3')
    expect(grid).not.toHaveClass('2xl:grid-cols-3')
    expect(grid).not.toHaveClass('min-[1440px]:grid-cols-3')
  })

  it('places sparse samples at their own hours with grey hours between them', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-09-07T12:00:00.000Z'))
    const currentHourStart = Math.floor(Date.now() / 1000 / 3600) * 3600

    // An older server: hourly points over six hours, read now.
    render(
      <ModelCard
        model={pricingModel()}
        onClick={vi.fn()}
        perf={{
          avg_latency_ms: 1200,
          avg_tps: 42,
          success_rate: 100,
          recent_success_series: [
            { ts: currentHourStart, success_rate: 100 },
            { ts: currentHourStart - 5 * 3600, success_rate: 80 },
            { ts: currentHourStart - 3 * 3600, success_rate: 0 },
          ],
        }}
      />
    )

    const strip = screen.getByRole('img', { name: 'Success rate' })
    const { bars } = statusBars(strip)
    expect(bars.map((bar) => bar.className)).toEqual([
      expect.stringContaining('bg-amber-500'),
      expect.stringContaining('bg-muted-foreground/30'),
      expect.stringContaining('bg-red-500'),
      expect.stringContaining('bg-muted-foreground/30'),
      expect.stringContaining('bg-muted-foreground/30'),
      expect.stringContaining('bg-emerald-500'),
    ])
    vi.useRealTimers()
  })

  it('skips invalid samples and keeps a zero success rate', () => {
    const windowStart = Date.parse('2026-09-07T00:00:00.000Z') / 1000
    render(
      <ModelCard
        model={pricingModel()}
        onClick={vi.fn()}
        perf={{
          avg_latency_ms: 1200,
          avg_tps: 42,
          success_rate: 50,
          window_end: windowStart + 5 * 3600 + 60,
          recent_success_series: [
            { ts: windowStart, success_rate: 100 },
            { ts: windowStart + 3600, success_rate: Number.NaN },
            { ts: windowStart + 2 * 3600, success_rate: -1 },
            { ts: windowStart + 3 * 3600, success_rate: 101 },
            {
              ts: windowStart + 4 * 3600,
              success_rate: Number.POSITIVE_INFINITY,
            },
            { ts: windowStart + 5 * 3600, success_rate: 0 },
            { ts: Number.NaN, success_rate: 100 },
          ],
        }}
      />
    )

    const { bars, rated } = statusBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(bars).toHaveLength(6)
    expect(rated).toHaveLength(2)
    expect(bars[0]).toHaveClass('bg-emerald-500')
    expect(bars[5]).toHaveClass('bg-red-500')
  })

  it('draws samples given newest first at their times without changing the series', () => {
    const windowEnd = Date.parse('2026-09-07T12:37:00.000Z') / 1000
    const current = windowEnd - (windowEnd % 300)
    const recentSeries = Array.from({ length: 72 }, (_, index) => ({
      ts: current - index * 300,
      success_rate: 100,
    }))
    const originalSeries = [...recentSeries]
    render(
      <ModelCard
        model={pricingModel()}
        onClick={vi.fn()}
        perf={{
          avg_latency_ms: 1200,
          avg_tps: 42,
          success_rate: 100,
          window_end: windowEnd,
          bucket_seconds: 300,
          status_window_hours: 6,
          status_point_seconds: 300,
          status_point_count: 72,
          recent_success_series: recentSeries,
        }}
      />
    )

    const { bars, rated } = statusBars(
      screen.getByRole('img', { name: 'Success rate' })
    )
    expect(bars).toHaveLength(36)
    expect(rated).toHaveLength(36)
    rated.forEach((bar) => expect(bar).toHaveClass('bg-emerald-500'))
    expect(recentSeries).toEqual(originalSeries)
  })

  it.each([undefined, [], [{ ts: 3600, success_rate: Number.NaN }]])(
    'shows an empty state without bars when the series has no valid samples: %j',
    (series) => {
      render(
        <ModelCard
          model={pricingModel()}
          onClick={vi.fn()}
          perf={{
            avg_latency_ms: 1200,
            avg_tps: 42,
            success_rate: 100,
            recent_success_series: series,
          }}
        />
      )

      const statusStrip = screen.getByRole('img', {
        name: 'No performance data available',
      })
      expect(statusStrip).toHaveTextContent('—')
      expect(statusStrip.querySelectorAll('[aria-hidden]')).toHaveLength(0)
    }
  )

  it('places the bars by when the summary was read, not by the browser clock', () => {
    vi.useFakeTimers()
    // The browser clock is a day ahead of the server.
    vi.setSystemTime(new Date('2026-09-08T12:37:00.000Z'))
    const readAt = Date.parse('2026-09-07T12:37:00.000Z') / 1000
    const currentHourStart = readAt - (readAt % 3600)

    render(
      <ModelCard
        model={pricingModel()}
        onClick={vi.fn()}
        perf={{
          avg_latency_ms: 1200,
          avg_tps: 42,
          success_rate: 80,
          window_end: readAt,
          bucket_seconds: 3600,
          status_window_hours: 6,
          recent_success_series: [{ ts: currentHourStart, success_rate: 80 }],
        }}
      />
    )

    const strip = screen.getByRole('img', { name: 'Success rate' })
    const { bars, rated } = statusBars(strip)
    expect(bars).toHaveLength(6)
    expect(rated).toEqual([bars[5]])
    expect(bars[5]).toHaveClass('bg-amber-500')
    vi.useRealTimers()
  })

  it('lists each group price under the headline when the groups price the model differently', () => {
    render(<ModelCard model={pricingModel()} onClick={vi.fn()} />)

    const groupPricing = screen.getByRole('group', { name: 'Group Pricing' })
    expect(
      within(groupPricing)
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual(['defaultInput $2 / 1M', 'premiumInput $6 / 1M'])
  })

  it('keeps a task price range and its name in each group chip', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr:
            'u("mode") == "pro" ? tier("pro", u("seconds") * 0.8) : tier("std", u("seconds") * 0.4)',
          billing_usage_schema: {
            seconds: { type: 'number', unit: 'second' },
            mode: { enum: ['std', 'pro'] },
          },
        })}
        onClick={vi.fn()}
      />
    )

    const groupPricing = screen.getByRole('group', { name: 'Group Pricing' })
    expect(
      within(groupPricing)
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual([
      'defaultseconds $0.4 – $0.8 / s',
      'premiumseconds $1.2 – $2.4 / s',
    ])
  })

  it('names the input price in the group chips of an expression model', () => {
    render(
      <ModelCard
        model={pricingModel({
          billing_mode: 'tiered_expr',
          billing_expr: 'tier("standard", p * 2 + c * 6)',
        })}
        onClick={vi.fn()}
      />
    )

    const groupPricing = screen.getByRole('group', { name: 'Group Pricing' })
    expect(
      within(groupPricing)
        .getAllByRole('listitem')
        .map((chip) => chip.textContent)
    ).toEqual(['defaultInput $2 / 1M', 'premiumInput $6 / 1M'])
  })

  it('shows no group pricing for a free model whose groups have different ratios', () => {
    render(
      <ModelCard
        model={pricingModel({ quota_type: 1, model_price: 0 })}
        onClick={vi.fn()}
      />
    )
    expect(screen.queryByRole('group', { name: 'Group Pricing' })).toBeNull()
  })

  it('shows no group pricing when every group costs the same', () => {
    render(
      <ModelCard
        model={pricingModel({ group_ratio: { default: 1, premium: 1 } })}
        onClick={vi.fn()}
      />
    )
    expect(screen.queryByRole('group', { name: 'Group Pricing' })).toBeNull()
  })

  it('shows no group pricing while a group filter is selected', () => {
    render(
      <ModelCard
        model={pricingModel()}
        selectedGroup='premium'
        onClick={vi.fn()}
      />
    )
    expect(screen.queryByRole('group', { name: 'Group Pricing' })).toBeNull()
  })

  it('lets the details action wrap below the metrics instead of covering them', () => {
    render(<ModelCard model={pricingModel()} onClick={vi.fn()} />)

    const metrics = screen.getByLabelText('Recent performance metrics')
    const details = within(metrics).getByRole('button', { name: /Details/ })
    expect(metrics).toHaveClass('flex-wrap')
    expect(details).toHaveClass('ml-auto')
  })
})
