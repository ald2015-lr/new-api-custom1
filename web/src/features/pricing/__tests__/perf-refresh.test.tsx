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
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { InternalAxiosRequestConfig } from 'axios'
import type { ReactNode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'

import { Pricing } from '..'
import { ModelDetailsPerformance } from '../components/model-details-performance'
import type { PricingModel } from '../types'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

vi.mock('@/components/layout', () => ({
  PublicLayout: (props: { children: ReactNode }) => <div>{props.children}</div>,
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useSearch: () => ({}),
  useNavigate: () => vi.fn(),
  useRouter: () => ({ state: { location: { href: '/pricing' } } }),
}))

vi.mock('../lib/model-details-chunks', () => ({
  loadModelDetails: vi.fn(() => new Promise(() => undefined)),
  prefetchModelDetails: vi.fn(),
  prefetchModelDetailsWhenIdle: vi.fn(() => () => undefined),
}))

const model: PricingModel = {
  id: 1,
  model_name: 'example-model',
  quota_type: 0,
  model_ratio: 1,
  completion_ratio: 1,
  enable_groups: ['default'],
}

/** 21 models: twenty on the first page of cards, one on the second. */
const models: PricingModel[] = Array.from({ length: 21 }, (_, index) => ({
  ...model,
  id: index + 1,
  model_name: `model-${String(index + 1).padStart(2, '0')}`,
}))

const pricingPayload = {
  success: true,
  data: models,
  vendors: [],
  group_ratio: { default: 1 },
  usable_group: { default: { desc: 'Default', ratio: 1 } },
  supported_endpoint: {},
  auto_groups: [],
}

const WINDOW_END = 1798000323

/** The page summary: every model with one five-minute point at `rate`. */
function summaryPayload(rate = 100) {
  return {
    success: true,
    data: {
      window_end: WINDOW_END,
      bucket_seconds: 300,
      status_window_hours: 6,
      status_point_seconds: 300,
      status_point_count: 72,
      models: models.map((entry) => ({
        model_name: entry.model_name,
        avg_latency_ms: 1200,
        avg_tps: 40,
        success_rate: rate,
        recent_success_series: [{ ts: 1798000200, success_rate: rate }],
      })),
    },
  }
}

type Answer = (config: InternalAxiosRequestConfig) => unknown | Promise<unknown>

const originalAdapter = api.defaults.adapter
let client: QueryClient
let requests: InternalAxiosRequestConfig[]
let pricingAnswers: Answer[]
let summaryAnswers: Answer[]

beforeEach(() => {
  // Real time keeps passing, so testing-library's waits still settle.
  vi.useFakeTimers({ shouldAdvanceTime: true })
  client = createAppQueryClient(vi.fn())
  requests = []
  pricingAnswers = []
  summaryAnswers = []
  api.defaults.adapter = async (config) => {
    requests.push(config)
    const respond = (data: unknown) => ({
      data,
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    })
    if (config.url === '/api/pricing') {
      const answer = pricingAnswers.shift()
      return respond(answer ? await answer(config) : pricingPayload)
    }
    if (config.url === '/api/status') {
      return respond({ success: true, data: { price: 1 } })
    }
    if (config.url === '/api/perf-metrics/summary') {
      const answer = summaryAnswers.shift()
      return respond(answer ? await answer(config) : summaryPayload())
    }
    throw new Error(`unexpected request ${config.url}`)
  }
})

afterEach(() => {
  cleanup()
  api.defaults.adapter = originalAdapter
  client.clear()
  vi.useRealTimers()
})

function renderWithClient(children: ReactNode) {
  return render(
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
}

function requestsTo(url: string) {
  return requests.filter((config) => config.url === url)
}

/** An answer held until `release` is called. */
function heldAnswer<T>(data: T) {
  let release = () => undefined as void
  const answer = () =>
    new Promise<T>((resolve) => {
      release = () => resolve(data)
    })
  return { answer, release: () => release() }
}

/** The status strip of the card titled `name`. */
function stripOf(name: string) {
  const card = screen
    .getByRole('heading', { name })
    .closest<HTMLElement>('[data-slot="card"]') as HTMLElement
  return within(card).getByRole('img')
}

it('asks the status summary without model names while the prices are still on their way', async () => {
  const prices = heldAnswer(pricingPayload)
  pricingAnswers.push(prices.answer)
  renderWithClient(<Pricing />)

  await waitFor(() =>
    expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(1)
  )
  expect(requestsTo('/api/perf-metrics/summary')[0].params).toEqual({
    hours: 6,
  })
  expect(screen.queryByRole('heading', { name: 'model-01' })).toBeNull()

  prices.release()

  // The cards come with their bars: no wait, no dash.
  await screen.findByRole('heading', { name: 'model-01' })
  expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
})

it('shows a loading strip, not the no-data dash, until the summary arrives', async () => {
  const summary = heldAnswer(summaryPayload())
  summaryAnswers.push(summary.answer)
  renderWithClient(<Pricing />)

  await screen.findByRole('heading', { name: 'model-01' })
  expect(stripOf('model-01')).toHaveAccessibleName('Loading')

  summary.release()

  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
})

it('shows the strips of the next page from the same summary, without a new request', async () => {
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )

  await user.click(screen.getByRole('button', { name: 'Next page' }))

  expect(stripOf('model-21')).toHaveAccessibleName('Success rate')
  expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(1)
})

it('keeps the bars while the summary is read again every minute', async () => {
  renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
  const refresh = heldAnswer(summaryPayload(0))
  summaryAnswers.push(refresh.answer)

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(2)
  )
  const strip = stripOf('model-01')
  expect(strip).toHaveAccessibleName('Success rate')
  expect(strip.querySelector('.bg-emerald-500')).not.toBeNull()

  refresh.release()

  await waitFor(() =>
    expect(stripOf('model-01').querySelector('.bg-red-500')).not.toBeNull()
  )
})

it('shows the kept strips with the cards when the square is opened again 6 minutes later, and reads them anew', async () => {
  const view = renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
  view.unmount()
  // Past the five minutes the prices are kept, within the summary's 30.
  await act(() => vi.advanceTimersByTimeAsync(6 * 60_000))
  const refresh = heldAnswer(summaryPayload(0))
  summaryAnswers.push(refresh.answer)

  renderWithClient(<Pricing />)

  await screen.findByRole('heading', { name: 'model-01' })
  expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  expect(stripOf('model-01').querySelector('.bg-emerald-500')).not.toBeNull()
  expect(requestsTo('/api/pricing')).toHaveLength(2)
  await waitFor(() =>
    expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(2)
  )
  refresh.release()
  await waitFor(() =>
    expect(stripOf('model-01').querySelector('.bg-red-500')).not.toBeNull()
  )
})

it('keeps the no-data dash while a summary that never arrived is asked again after ten seconds', async () => {
  const fails = () => {
    throw new Error('Network Error')
  }
  summaryAnswers.push(fails)
  renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName(
      'No performance data available'
    )
  )
  const retry = heldAnswer(summaryPayload())
  summaryAnswers.push(retry.answer)

  await act(() => vi.advanceTimersByTimeAsync(10_000))

  await waitFor(() =>
    expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(2)
  )
  // The retry is under way: no loading placeholder in between.
  expect(stripOf('model-01')).toHaveAccessibleName(
    'No performance data available'
  )

  retry.release()

  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
})

it('sends the summary request again when the first one hangs', async () => {
  summaryAnswers.push(() => new Promise(() => undefined))
  renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  expect(stripOf('model-01')).toHaveAccessibleName('Loading')

  await act(() => vi.advanceTimersByTimeAsync(5_000))

  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
  expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(2)
})

it('reads the summary at once when the tab is shown again after a while in the background', async () => {
  const visibility = vi.spyOn(document, 'visibilityState', 'get')
  try {
    renderWithClient(<Pricing />)
    await screen.findByRole('heading', { name: 'model-01' })
    await waitFor(() =>
      expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
    )
    visibility.mockReturnValue('hidden')
    fireEvent(document, new Event('visibilitychange', { bubbles: true }))
    await act(() => vi.advanceTimersByTimeAsync(5 * 60_000 + 30_000))
    expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(1)

    visibility.mockReturnValue('visible')
    fireEvent(document, new Event('visibilitychange', { bubbles: true }))

    await waitFor(() =>
      expect(requestsTo('/api/perf-metrics/summary')).toHaveLength(2)
    )
  } finally {
    visibility.mockRestore()
  }
})

it('shows no toast and keeps the bars when a minute refresh of the summary fails', async () => {
  const toastError = vi.spyOn(toast, 'error').mockReturnValue('toast')
  renderWithClient(<Pricing />)
  await screen.findByRole('heading', { name: 'model-01' })
  await waitFor(() =>
    expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
  )
  summaryAnswers.push(() => {
    throw new Error('Network Error')
  })

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(client.getQueryState(['perf-metrics-summary', 6])?.status).toBe(
      'error'
    )
  )
  expect(toastError).not.toHaveBeenCalled()
  expect(stripOf('model-01')).toHaveAccessibleName('Success rate')
})

it('reads the drawer metrics again every minute while the drawer is open', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { model_name: 'example-model', groups: [], summary: null },
    },
  })
  renderWithClient(<ModelDetailsPerformance model={model} />)
  await waitFor(() => expect(getCallsTo('/api/perf-metrics')).toHaveLength(1))

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() => expect(getCallsTo('/api/perf-metrics')).toHaveLength(2))
})

it('shows no toast when a minute refresh of the drawer metrics fails', async () => {
  const toastError = vi.spyOn(toast, 'error').mockReturnValue('toast')
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      data: {
        success: true,
        data: { model_name: 'example-model', groups: [], summary: null },
      },
    })
    .mockRejectedValue(new Error('Network Error'))
  renderWithClient(<ModelDetailsPerformance model={model} />)
  await waitFor(() => expect(getCallsTo('/api/perf-metrics')).toHaveLength(1))

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(
      client.getQueryState(['perf-metrics', 'example-model'])?.status
    ).toBe('error')
  )
  expect(toastError).not.toHaveBeenCalled()
})

function getCallsTo(url: string) {
  return vi.mocked(api.get).mock.calls.filter(([called]) => called === url)
}
