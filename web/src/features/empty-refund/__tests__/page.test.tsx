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
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { Route as EmptyRefundRoute } from '@/routes/_authenticated/empty-refund/index'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { EmptyRefund } from '..'
import type {
  RefundRecord,
  RefundScan,
  RefundScanItem,
  RefundSummary,
} from '../types'

const DAY = 24 * 60 * 60
const now = Math.floor(Date.now() / 1000)

const totals = { user_count: 1, refund_count: 1, log_count: 3, quota: 500000 }
const summary: RefundSummary = {
  max_days: 90,
  start_time: now - 400 * DAY,
  daily_limit: 150000000,
  refund_refused: true,
  refund_aborted: true,
  today: totals,
  total: { ...totals, quota: 2500000 },
}

function item(
  request_id: string,
  state: RefundScanItem['state'],
  quota: number
): RefundScanItem {
  return {
    request_id,
    state,
    quota,
    log_time: now - DAY,
    model_name: 'text-model',
    prompt_tokens: 1200,
  }
}

const emptyScan: RefundScan = {
  since: now - 30 * DAY,
  until: now - 10,
  daily_limit: 150000000,
  remaining: 149500000,
  quota: 0,
  count: 0,
  deferred_count: 0,
  too_large_count: 0,
  truncated: false,
  items: [],
}

const foundScan: RefundScan = {
  ...emptyScan,
  quota: 1500000,
  count: 2,
  deferred_count: 1,
  too_large_count: 1,
  truncated: true,
  items: [
    item('request-ok', 'ok', 1500000),
    item('request-later', 'deferred', 140000000),
    item('request-huge', 'too_large', 200000000),
  ],
}

const refund: RefundRecord = {
  id: 7,
  user_id: 5,
  status: 'granted',
  quota: 1500000,
  log_count: 2,
  created_at: now - DAY,
  revoked_at: 0,
  imported: false,
}

function success(data: unknown) {
  return { data: { success: true, message: '', data } }
}

function page<T>(items: T[]) {
  return { page: 1, page_size: 10, total: items.length, items }
}

/** Answers the page's reads; `scans` answers one search after the other. */
function mockReads(options: {
  summary?: Partial<RefundSummary>
  history?: RefundRecord[]
  scans?: (RefundScan | Error)[]
}) {
  const scans = [...(options.scans ?? [])]
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    switch (url) {
      case '/api/user/empty_refund':
        return success({ ...summary, ...options.summary })
      case '/api/user/empty_refund/history':
        return success(page(options.history ?? []))
      case '/api/user/empty_refund/history/7':
        return success(page([item('request-ok', 'ok', 1500000)]))
      case '/api/user/empty_refund/scan': {
        const scan = scans.shift()
        if (scan instanceof Error) throw scan
        return success(scan)
      }
      default:
        throw new Error(`Unexpected GET ${url}`)
    }
  })
}

let client: QueryClient

function renderPage() {
  client = createAppQueryClient()
  client.setDefaultOptions({ queries: { retry: false } })
  render(
    <QueryClientProvider client={client}>
      <EmptyRefund />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

async function search(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'Search' }))
}

function callsTo(mock: { mock: { calls: unknown[][] } }, url: string) {
  return mock.mock.calls.filter((call) => call[0] === url)
}

beforeEach(() => {
  useSystemConfigStore.getState().setConfig({
    currency: { ...DEFAULT_CURRENCY_CONFIG },
  })
})

afterEach(() => {
  client?.clear()
  localStorage.clear()
})

describe('empty response refund page', () => {
  it('shows the limits and totals and does not search on its own', async () => {
    const get = mockReads({})
    renderPage()

    expect(
      await screen.findByText(
        'Up to $300 per day; the limit resets at 00:00 Beijing time. Older requests are refunded first.'
      )
    ).toBeInTheDocument()
    expect(
      screen
        .getAllByRole('term')
        .map((term) => [term.textContent, term.nextElementSibling?.textContent])
    ).toEqual([
      ['Refunded today', '$1'],
      ['Left today', '$299'],
      ['Refunded in total', '$5'],
    ])
    // Cut off on a phone, "Refunded today" and "Refunded in total" look alike.
    expect(screen.getByText('Refunded today')).not.toHaveClass('truncate')
    expect(screen.queryByText(/^Requests before /)).toBeNull()
    expect(await screen.findByText('No refunds yet')).toBeInTheDocument()
    expect(callsTo(get, '/api/user/empty_refund/scan')).toHaveLength(0)
  })

  it('names the start time when a search could reach it, and offers periods up to the longest', async () => {
    mockReads({ summary: { max_days: 14, start_time: now - 2 * DAY } })
    renderPage()

    expect(await screen.findByText(/^Requests before /)).toBeInTheDocument()
    const period = screen.getByRole('combobox', { name: 'Period' })
    expect(
      within(period)
        .getAllByRole('option')
        .map((option) => option.textContent)
    ).toEqual(['Last 1 days', 'Last 7 days', 'Last 14 days'])
    expect(period).toHaveValue('14')
  })

  it('offers half a year and a whole one when the longest period is 365 days', async () => {
    mockReads({ summary: { max_days: 365 } })
    renderPage()

    const period = await screen.findByRole('combobox', { name: 'Period' })
    expect(
      within(period)
        .getAllByRole('option')
        .slice(-3)
        .map((option) => option.textContent)
    ).toEqual(['Last 90 days', 'Last 180 days', 'Last 365 days'])
    expect(period).toHaveValue('30')
  })

  it('refunds the times and the sum of the shown result', async () => {
    const get = mockReads({ scans: [foundScan] })
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValue(success({ refund, scan: null }))
    const toastSuccess = vi.spyOn(toast, 'success')
    const user = renderPage()

    await search(user)
    expect(
      await screen.findByText('2 requests can be refunded now, $3 in total.')
    ).toBeInTheDocument()
    expect(callsTo(get, '/api/user/empty_refund/scan')).toEqual([
      ['/api/user/empty_refund/scan', { params: { days: 30 } }],
    ])
    for (const [requestId, state] of [
      ['request-ok', 'Refundable'],
      ['request-later', 'Another day'],
      ['request-huge', 'Over the daily limit'],
    ]) {
      const row = screen.getByRole('row', { name: new RegExp(requestId) })
      expect(within(row).getByText(state)).toBeInTheDocument()
    }
    expect(screen.getByRole('alert')).toHaveTextContent(
      "1 more requests exceed today's limit. You can refund them on another day.1 requests cost more than the daily limit each. Contact the administrator.There are more requests than one search covers. Refund these first or choose a shorter period."
    )
    expect(
      screen.getByText('Only the latest 3 of 4 requests are listed.')
    ).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Refund $3' }))
    expect(post).not.toHaveBeenCalled()
    const dialog = await screen.findByRole('alertdialog', {
      name: 'Refund $3 to your balance?',
    })
    await user.click(within(dialog).getByRole('button', { name: 'Refund $3' }))

    await waitFor(() =>
      expect(toastSuccess).toHaveBeenCalledWith('Refunded $3 to your balance')
    )
    expect(post.mock.calls).toEqual([
      [
        '/api/user/empty_refund',
        {
          since: foundScan.since,
          until: foundScan.until,
          expected_quota: 1500000,
        },
      ],
    ])
    expect(
      screen.getByText(
        'Choose a period and search for requests without output.'
      )
    ).toBeInTheDocument()
    // The totals and the history show the refund.
    await waitFor(() => {
      expect(callsTo(get, '/api/user/empty_refund')).toHaveLength(2)
      expect(callsTo(get, '/api/user/empty_refund/history')).toHaveLength(2)
    })
  })

  it('sends one request for a double click on the confirmation', async () => {
    mockReads({ scans: [foundScan] })
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValue(success({ refund, scan: null }))
    const toastSuccess = vi.spyOn(toast, 'success')
    const user = renderPage()

    await search(user)
    await user.click(await screen.findByRole('button', { name: 'Refund $3' }))
    const confirm = within(await screen.findByRole('alertdialog')).getByRole(
      'button',
      { name: 'Refund $3' }
    )
    fireEvent.click(confirm)
    fireEvent.click(confirm)

    await waitFor(() => expect(toastSuccess).toHaveBeenCalled())
    expect(post).toHaveBeenCalledTimes(1)
  })

  it('shows the new result of a changed sum and waits for another confirmation', async () => {
    mockReads({ scans: [foundScan] })
    const post = vi.spyOn(api, 'post').mockResolvedValue(
      success({
        refund: null,
        scan: {
          ...emptyScan,
          quota: 500000,
          count: 1,
          items: [item('request-new', 'ok', 500000)],
        },
      })
    )
    const warning = vi.spyOn(toast, 'warning')
    const user = renderPage()

    await search(user)
    await user.click(await screen.findByRole('button', { name: 'Refund $3' }))
    await user.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Refund $3',
      })
    )

    expect(
      await screen.findByText('1 requests can be refunded now, $1 in total.')
    ).toBeInTheDocument()
    expect(warning).toHaveBeenCalledWith(
      'The amount changed since your search. Check it and confirm again.'
    )
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
    expect(screen.getByRole('row', { name: /request-new/ })).toBeInTheDocument()
    expect(post).toHaveBeenCalledTimes(1)
  })

  it('offers no refund when nothing fits into the limit of today', async () => {
    mockReads({
      scans: [
        {
          ...emptyScan,
          deferred_count: 1,
          items: [item('request-later', 'deferred', 140000000)],
        },
      ],
    })
    const user = renderPage()

    await search(user)

    expect(
      await screen.findByRole('button', { name: /^Refund/ })
    ).toBeDisabled()
  })

  it('says that nothing was found, without what an old server adds', async () => {
    mockReads({
      scans: [{ ...emptyScan, skipped: { refused: 1200 } } as RefundScan],
    })
    const user = renderPage()

    await search(user)

    expect(await screen.findByText('Nothing to refund')).toBeInTheDocument()
    expect(screen.queryByText(/1,?200|refused/i)).toBeNull()
    expect(screen.queryByRole('button', { name: /^Refund/ })).toBeNull()
  })

  it('keeps the shown result when a search fails, until the period changes', async () => {
    mockReads({ scans: [foundScan, new Error('Network Error')] })
    const error = vi.spyOn(toast, 'error')
    const user = renderPage()

    await search(user)
    await screen.findByRole('button', { name: 'Refund $3' })
    await search(user)

    await waitFor(() => expect(error).toHaveBeenCalledWith('Network Error'))
    expect(error).toHaveBeenCalledTimes(1)
    expect(
      await screen.findByRole('button', { name: 'Refund $3' })
    ).toBeEnabled()

    await user.selectOptions(
      screen.getByRole('combobox', { name: 'Period' }),
      'Last 7 days'
    )
    expect(screen.queryByRole('button', { name: 'Refund $3' })).toBeNull()
  })

  it('lists imported refunds with their code and what became of it', async () => {
    mockReads({
      history: [
        refund,
        {
          ...refund,
          id: 6,
          imported: true,
          code: 'open-code',
          code_usable: true,
        },
        { ...refund, id: 5, imported: true, code: 'used-code' },
        { ...refund, id: 4, status: 'revoked', revoked_at: now },
      ],
    })
    renderPage()

    await screen.findByText('open-code')
    const rows = screen.getAllByRole('row').slice(1)
    expect(rows).toHaveLength(4)
    expect(rows[0]).toHaveTextContent('Refunded to balance')
    expect(
      within(rows[0]).queryByRole('button', { name: 'Copy redemption code' })
    ).toBeNull()
    expect(rows[1]).toHaveTextContent('Not redeemed yetopen-code')
    expect(
      within(rows[1]).getByRole('button', { name: 'Copy redemption code' })
    ).toBeInTheDocument()
    expect(rows[2]).toHaveTextContent('Redeemed or no longer validused-code')
    expect(rows[3]).toHaveTextContent('Taken back')
  })

  it('shows the history as cards on a phone, with every button in view', async () => {
    const originalMatchMedia = window.matchMedia
    vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
      ...originalMatchMedia(query),
      matches: query.includes('max-width'),
    }))
    mockReads({
      history: [
        { ...refund, imported: true, code: 'open-code', code_usable: true },
      ],
    })
    const user = renderPage()

    expect(await screen.findByText('Not redeemed yet')).toBeInTheDocument()
    expect(screen.queryByRole('table')).toBeNull()
    expect(
      screen.getByRole('button', { name: 'Copy redemption code' })
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Details' }))
    expect(
      within(await screen.findByRole('dialog')).getByText('request-ok')
    ).toBeInTheDocument()
  })

  it('pages the history by 10', async () => {
    const get = mockReads({})
    const answer = get.getMockImplementation()
    get.mockImplementation(async (url, config) => {
      if (url !== '/api/user/empty_refund/history') return answer?.(url, config)
      const current = (config as { params: { p: number } }).params.p
      return success({
        page: current,
        page_size: 10,
        total: 11,
        items:
          current === 2
            ? [{ ...refund, id: 1, status: 'revoked' }]
            : Array.from({ length: 10 }, (_, index) => ({
                ...refund,
                id: 11 - index,
              })),
      })
    })
    const user = renderPage()

    expect(await screen.findAllByText('Refunded to balance')).toHaveLength(10)
    await user.click(screen.getByRole('button', { name: 'Go to next page' }))

    expect(await screen.findByText('Taken back')).toBeInTheDocument()
    expect(screen.queryByText('Refunded to balance')).toBeNull()
    expect(
      callsTo(get, '/api/user/empty_refund/history').map(
        ([, config]) => (config as { params: unknown }).params
      )
    ).toEqual([
      { p: 1, page_size: 10 },
      { p: 2, page_size: 10 },
    ])
  })

  it('lists the requests of a refund in its details', async () => {
    const get = mockReads({ history: [refund] })
    const user = renderPage()

    await user.click(await screen.findByRole('button', { name: 'Details' }))

    const dialog = await screen.findByRole('dialog', { name: 'Refund Details' })
    const row = await within(dialog).findByRole('row', { name: /request-ok/ })
    expect(row).toHaveTextContent('text-model1,200$3')
    expect(callsTo(get, '/api/user/empty_refund/history/7')).toEqual([
      ['/api/user/empty_refund/history/7', { params: { p: 1, page_size: 10 } }],
    ])
  })

  it('shows why the page could not be loaded', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: false,
        message: 'Empty response refunds are turned off',
        message_key: 'Empty response refunds are turned off',
      },
    })
    const error = vi.spyOn(toast, 'error')
    renderPage()

    // The error replaces the whole page, the history included.
    await waitFor(() => expect(screen.queryByText('Refund history')).toBeNull())
    expect(
      screen.getByText('Empty response refunds are turned off')
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Search' })).toBeNull()
    expect(error).not.toHaveBeenCalled()
  })
})

describe('empty response refund route', () => {
  /** Where a hard load of the page ends up, through the real guard. */
  async function landingPath() {
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const root = createRootRouteWithContext<{ queryClient: QueryClient }>()()
    const router = createRouter({
      routeTree: root.addChildren([
        createRoute({
          getParentRoute: () => root,
          path: '/empty-refund',
          beforeLoad: EmptyRefundRoute.options.beforeLoad as (match: {
            context: { queryClient: QueryClient }
          }) => Promise<void>,
        }),
        createRoute({ getParentRoute: () => root, path: '/403' }),
      ]),
      history: createMemoryHistory({ initialEntries: ['/empty-refund'] }),
      context: { queryClient: client },
    })
    await router.load()
    return router.state.location.pathname
  }

  it.each([
    [{ empty_refund_enabled: true }, '/empty-refund'],
    [{ empty_refund_enabled: false }, '/403'],
    [{}, '/403'],
  ])('with the status %j opens %s', async (status, path) => {
    vi.spyOn(api, 'get').mockResolvedValue(success(status))

    expect(await landingPath()).toBe(path)
  })

  it('sends the user to 403 when the status cannot be read', async () => {
    vi.spyOn(api, 'get').mockRejectedValue(new Error('Network Error'))

    expect(await landingPath()).toBe('/403')
  })
})
