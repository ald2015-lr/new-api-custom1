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
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import {
  AxiosError,
  AxiosHeaders,
  type AxiosAdapter,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from 'axios'
import type { ReactNode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/http-client'
import { createAppQueryClient } from '@/lib/query-client'
import { Route } from '@/routes/pricing/index'

import { Pricing } from '..'
import type { PricingModel } from '../types'

// The `/pricing` route's loader starts the pricing request while the page's
// code downloads; the page's query must join it, and a failure must still be
// reported exactly once, by the page.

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

const models: PricingModel[] = [
  {
    id: 1,
    model_name: 'alpha-model',
    quota_type: 0,
    model_ratio: 1,
    completion_ratio: 1,
    enable_groups: ['default'],
  },
]

const pricingPayload = {
  success: true,
  data: models,
  vendors: [],
  group_ratio: { default: 1 },
  usable_group: { default: { desc: 'Default', ratio: 1 } },
  supported_endpoint: {},
  auto_groups: [],
}

type Answer = {
  ok: (data: unknown) => void
  fail: (status: number, message: string) => void
}

const originalAdapter = api.defaults.adapter
let client: QueryClient
let pricingRequests: number
let heldAnswers: Answer[]

/** The next pricing request stays open until the returned answer is given. */
function holdPricingRequest(): Answer {
  const answer: Answer = { ok: () => undefined, fail: () => undefined }
  heldAnswers.push(answer)
  return answer
}

function runLoader(cause: 'enter' | 'preload' | 'stay') {
  const loader = Route.options.loader as (context: {
    context: { queryClient: QueryClient }
    cause: string
  }) => void
  loader({ context: { queryClient: client }, cause })
}

function renderPricing() {
  return render(
    <QueryClientProvider client={client}>
      <Pricing />
    </QueryClientProvider>
  )
}

beforeEach(() => {
  pricingRequests = 0
  heldAnswers = []
  client = createAppQueryClient(vi.fn())
  vi.spyOn(toast, 'error').mockReturnValue('toast')
  const adapter: AxiosAdapter = (config: InternalAxiosRequestConfig) => {
    const respond = (data: unknown): AxiosResponse => ({
      data,
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    })
    if (config.url === '/api/status') {
      return Promise.resolve(respond({ success: true, data: { price: 1 } }))
    }
    if (config.url?.startsWith('/api/perf-metrics')) {
      return Promise.resolve(respond({ success: true, data: { models: [] } }))
    }
    if (config.url !== '/api/pricing') {
      return Promise.reject(new Error(`unexpected request ${config.url}`))
    }
    pricingRequests += 1
    const held = heldAnswers.shift()
    if (!held) return Promise.resolve(respond(pricingPayload))
    return new Promise((resolve, reject) => {
      held.ok = (data) => resolve(respond(data))
      held.fail = (status, message) =>
        reject(
          new AxiosError(
            `Request failed with status code ${status}`,
            'ERR_BAD_RESPONSE',
            config,
            undefined,
            {
              data: { success: false, message },
              status,
              statusText: '',
              headers: new AxiosHeaders(),
              config,
            }
          )
        )
    })
  }
  api.defaults.adapter = adapter
})

afterEach(() => {
  cleanup()
  api.defaults.adapter = originalAdapter
  client.clear()
})

describe('/pricing route loader', () => {
  test('on entry it starts the pricing request, and the page joins it instead of sending a second one', async () => {
    const answer = holdPricingRequest()

    runLoader('enter')
    expect(client.getQueryState(['pricing'])?.fetchStatus).toBe('fetching')
    renderPricing()
    await waitFor(() => expect(pricingRequests).toBe(1))
    await act(async () => answer.ok(pricingPayload))

    expect(await screen.findByText('alpha-model')).toBeVisible()
    expect(pricingRequests).toBe(1)
    expect(toast.error).not.toHaveBeenCalled()
  })

  test('a failed request started on entry shows no toast; the page fetches again and reports its own failure once', async () => {
    const started = holdPricingRequest()
    runLoader('enter')
    await waitFor(() => expect(pricingRequests).toBe(1))
    await act(async () => started.fail(500, 'database is busy'))
    await waitFor(() =>
      expect(client.getQueryState(['pricing'])?.status).toBe('error')
    )
    expect(toast.error).not.toHaveBeenCalled()

    const refetch = holdPricingRequest()
    renderPricing()
    await waitFor(() => expect(pricingRequests).toBe(2))
    await act(async () => refetch.fail(500, 'database is still busy'))

    expect(
      await screen.findByText('Failed to load model pricing')
    ).toBeVisible()
    expect(toast.error).toHaveBeenCalledTimes(1)
    expect(toast.error).toHaveBeenCalledWith('database is still busy')
  })

  test('a request started on entry that fails while the page waits for it is reported once, without a second request', async () => {
    const started = holdPricingRequest()
    runLoader('enter')
    renderPricing()
    await waitFor(() => expect(pricingRequests).toBe(1))

    await act(async () => started.fail(500, 'database is busy'))

    expect(
      await screen.findByText('Failed to load model pricing')
    ).toBeVisible()
    expect(toast.error).toHaveBeenCalledTimes(1)
    expect(pricingRequests).toBe(1)
  })

  test.each([
    { cause: 'preload', label: 'a preload on hover' },
    { cause: 'stay', label: 'a change of the filters in the URL' },
  ] as const)('$label (cause $cause) starts no request', ({ cause }) => {
    runLoader(cause)

    expect(client.getQueryState(['pricing'])).toBeUndefined()
  })
})
