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
import { act, render, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'

import { ModelCardGrid } from '../components/model-card-grid'
import { ModelDetailsPerformance } from '../components/model-details-performance'
import type { PricingModel } from '../types'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))

const model: PricingModel = {
  id: 1,
  model_name: 'example-model',
  quota_type: 0,
  model_ratio: 1,
  completion_ratio: 1,
  enable_groups: ['default'],
}

let client: QueryClient

beforeEach(() => {
  // Real time keeps passing, so testing-library's waits still settle.
  vi.useFakeTimers({ shouldAdvanceTime: true })
  client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
})

afterEach(() => {
  client.clear()
  vi.useRealTimers()
})

function renderWithClient(children: ReactNode) {
  render(<QueryClientProvider client={client}>{children}</QueryClientProvider>)
}

function callsTo(url: string) {
  return vi.mocked(api.get).mock.calls.filter(([called]) => called === url)
}

it('asks the card summary of the last 6 hours again every minute while the page is open', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { models: [], bucket_seconds: 300 } },
  })
  renderWithClient(<ModelCardGrid models={[model]} onModelClick={vi.fn()} />)
  await waitFor(() =>
    expect(callsTo('/api/perf-metrics/summary')).toHaveLength(1)
  )
  expect(callsTo('/api/perf-metrics/summary')[0][1]).toEqual({
    params: { hours: 6, recent_model: ['example-model'] },
    paramsSerializer: { indexes: null },
    disableDuplicate: true,
  })

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(callsTo('/api/perf-metrics/summary')).toHaveLength(2)
  )
})

it('reads the drawer metrics again every minute while the drawer is open', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { model_name: 'example-model', groups: [], summary: null },
    },
  })
  renderWithClient(<ModelDetailsPerformance model={model} />)
  await waitFor(() => expect(callsTo('/api/perf-metrics')).toHaveLength(1))

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() => expect(callsTo('/api/perf-metrics')).toHaveLength(2))
})

it('shows no toast when a minute refresh of the card summary fails', async () => {
  const toastError = vi.spyOn(toast, 'error').mockReturnValue('toast')
  client = createAppQueryClient()
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      data: { success: true, data: { models: [], bucket_seconds: 300 } },
    })
    .mockRejectedValue(new Error('Network Error'))
  renderWithClient(<ModelCardGrid models={[model]} onModelClick={vi.fn()} />)
  await waitFor(() =>
    expect(callsTo('/api/perf-metrics/summary')).toHaveLength(1)
  )

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(
      client.getQueryState(['perf-metrics-summary', 6, ['example-model']])
        ?.status
    ).toBe('error')
  )
  expect(toastError).not.toHaveBeenCalled()
})

it('shows no toast when a minute refresh of the drawer metrics fails', async () => {
  const toastError = vi.spyOn(toast, 'error').mockReturnValue('toast')
  client = createAppQueryClient()
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      data: {
        success: true,
        data: { model_name: 'example-model', groups: [], summary: null },
      },
    })
    .mockRejectedValue(new Error('Network Error'))
  renderWithClient(<ModelDetailsPerformance model={model} />)
  await waitFor(() => expect(callsTo('/api/perf-metrics')).toHaveLength(1))

  await act(() => vi.advanceTimersByTimeAsync(60_000))

  await waitFor(() =>
    expect(
      client.getQueryState(['perf-metrics', 'example-model'])?.status
    ).toBe('error')
  )
  expect(toastError).not.toHaveBeenCalled()
})
