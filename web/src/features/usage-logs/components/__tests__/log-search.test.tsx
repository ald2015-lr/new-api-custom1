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
import { QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { PageFooterProvider } from '@/components/layout/components/page-footer'
import { api, type ApiRequestConfig } from '@/lib/api'
import { formatLogQuota } from '@/lib/format'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { usageLogSchema } from '../../data/schema'
import { CommonLogsStats } from '../common-logs-stats'
import { UsageLogsProvider } from '../usage-logs-provider'
import { UsageLogsTable } from '../usage-logs-table'

const DAY = 24 * 3600
const NOW = 1_800_000_000
const PERIOD = `startTime=${(NOW - 30 * DAY) * 1000}&endTime=${NOW * 1000}`

/** A request the page made, answered by the test. */
type Asked = {
  path: string
  params: URLSearchParams
  signal?: AbortSignal
  answer: (data: unknown) => Promise<void>
  fail: () => Promise<void>
}

function logsNamed(...models: string[]) {
  return models.map((model, index) =>
    usageLogSchema.parse({
      id: index + 1,
      user_id: 1,
      created_at: NOW - 60,
      type: 2,
      content: '',
      model_name: model,
    })
  )
}

function step(models: string[], next = '', searchedTo = 0) {
  return { items: logsNamed(...models), next, searched_to: searchedTo }
}

function Page() {
  const [footer, setFooter] = useState<HTMLDivElement | null>(null)
  return (
    <PageFooterProvider container={footer}>
      <UsageLogsProvider>
        <UsageLogsTable logCategory='common' />
      </UsageLogsProvider>
      <div ref={setFooter} />
    </PageFooterProvider>
  )
}

function StatsPage() {
  return (
    <UsageLogsProvider>
      <CommonLogsStats />
    </UsageLogsProvider>
  )
}

/** Renders the page; every request for logs waits for the test's answer. */
function renderPage(search: string, component: typeof Page = Page) {
  vi.useFakeTimers({ toFake: ['Date'], now: NOW * 1000 })
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'tester',
    role: ROLE.USER,
  })
  const asked: Asked[] = []
  vi.spyOn(api, 'get').mockImplementation(
    (url: string, config?: ApiRequestConfig) => {
      const [path, query] = url.split('?')
      if (!path.startsWith('/api/log/self')) {
        const data =
          path === '/api/subscription/self' ? { subscriptions: [] } : {}
        return Promise.resolve({ data: { success: true, data } })
      }
      return new Promise((resolve, reject) => {
        const signal = config?.signal as AbortSignal | undefined
        signal?.addEventListener('abort', () => reject(new Error('aborted')))
        asked.push({
          path,
          params: new URLSearchParams(query),
          signal,
          answer: (data) =>
            act(async () => resolve({ data: { success: true, data } })),
          fail: () => act(async () => reject(new Error('Network Error'))),
        })
      })
    }
  )
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const logs = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    component,
    validateSearch: (values: Record<string, unknown>) => values,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([logs])]),
    history: createMemoryHistory({
      initialEntries: [`/usage-logs/common?${PERIOD}&${search}`],
    }),
  })
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const list = () =>
    asked.filter(
      ({ path, params }) => path === '/api/log/self' && !params.has('count')
    )
  const totals = () => asked.filter(({ params }) => params.has('count'))
  const stats = () => asked.filter(({ path }) => path.endsWith('/stat'))
  /** Waits for the page's request number index of one of these kinds. */
  const request = async (kind: () => Asked[], index: number) => {
    await waitFor(() => expect(kind().length).toBeGreaterThan(index))
    return kind()[index]
  }
  return { router, list, totals, stats, request }
}

const nextButton = () => screen.getByRole('button', { name: 'Go to next page' })
const previousButton = () =>
  screen.getByRole('button', { name: 'Go to previous page' })
const wait = (seconds: number) =>
  act(async () => vi.setSystemTime(Date.now() + seconds * 1000))
const time = (at: number) => {
  const date = new Date(at * 1000)
  const two = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${two(date.getMonth() + 1)}-${two(date.getDate())} ${two(date.getHours())}:${two(date.getMinutes())}:${two(date.getSeconds())}`
}

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
  localStorage.clear()
})

describe('the total of the usage logs', () => {
  it('is counted after the logs are shown, and once for all pages', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=2&model=a')
    const first = await page.request(page.list, 0)
    expect(first.params.get('fast')).toBe('1')
    expect(page.totals()).toHaveLength(0)

    await first.answer(step(['model-1', 'model-2'], 'after-2'))

    expect(await screen.findByText('model-1')).toBeVisible()
    expect(screen.getByText('Counting…')).toBeVisible()
    expect(nextButton()).toBeEnabled()
    const count = await page.request(page.totals, 0)
    expect(count.params.get('model_name')).toBe('a')
    await count.answer({ total: 10000, total_capped: true })
    expect(
      await screen.findByText(/^10[,.\s\u00a0\u202f]?000\+$/)
    ).toBeVisible()

    await user.click(nextButton())
    await (
      await page.request(page.list, 1)
    ).answer(step(['model-3', 'model-4'], 'after-4'))
    expect(await screen.findByText('model-3')).toBeVisible()
    expect(page.totals()).toHaveLength(1)
  })

  it('needs no counting when the first page has every log', async () => {
    const page = renderPage('pageSize=10')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1', 'model-2']))

    expect(await screen.findByText('model-1')).toBeVisible()
    expect(screen.getByText('2', { selector: 'span' })).toBeVisible()
    expect(nextButton()).toBeDisabled()
    expect(page.totals()).toHaveLength(0)
  })

  it('is what the page knows when the count fails, and paging goes on', async () => {
    const page = renderPage('pageSize=2')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1', 'model-2'], 'after-2'))
    await (await page.request(page.totals, 0)).fail()

    expect(await screen.findByText('3+')).toBeVisible()
    expect(nextButton()).toBeEnabled()
  })
})

describe('the pages of the usage logs', () => {
  it('begin right after the page before, also when they are read again', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=2')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1', 'model-2'], 'after-2'))
    await screen.findByText('model-1')

    await user.click(nextButton())
    const second = await page.request(page.list, 1)
    expect([second.params.get('p'), second.params.get('cursor')]).toEqual([
      '2',
      'after-2',
    ])
    await second.answer(step(['model-3', 'model-4'], 'after-4'))
    await screen.findByText('model-3')
    await user.click(nextButton())
    const third = await page.request(page.list, 2)
    expect(third.params.get('cursor')).toBe('after-4')
    await third.answer(step(['model-5']))

    // The end is known now: five logs.
    await screen.findByText('model-5')
    expect(screen.getByText('5', { selector: 'span' })).toBeVisible()
    expect(nextButton()).toBeDisabled()

    await wait(20)
    await user.click(previousButton())
    const again = await page.request(page.list, 3)
    expect([again.params.get('p'), again.params.get('cursor')]).toEqual([
      '2',
      'after-2',
    ])
  })

  it('leave out no log when newer ones arrive between going back and forth', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=2')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1', 'model-2'], 'after-2'))
    await screen.findByText('model-1')
    await wait(12)
    await user.click(nextButton())
    await (
      await page.request(page.list, 1)
    ).answer(step(['model-3', 'model-4'], 'after-4'))
    await screen.findByText('model-3')

    // The first page is old by now and is read again, the second is not.
    await wait(3)
    await user.click(previousButton())
    await (
      await page.request(page.list, 2)
    ).answer(step(['new-1', 'new-2'], 'after-new-2'))
    await screen.findByText('new-1')
    await wait(3)
    await user.click(nextButton())

    const second = await page.request(page.list, 3)
    expect([second.params.get('p'), second.params.get('cursor')]).toEqual([
      '2',
      'after-new-2',
    ])
    await second.answer(step(['model-1', 'model-2'], 'after-2'))
    expect(await screen.findByText('model-1')).toBeVisible()
    expect(screen.queryByText('model-3')).toBeNull()
  })

  it('are found by their number when a link opens one', async () => {
    const page = renderPage('pageSize=2&page=7')
    const seventh = await page.request(page.list, 0)
    expect([seventh.params.get('p'), seventh.params.get('cursor')]).toEqual([
      '7',
      null,
    ])
    // The list became shorter meanwhile.
    await seventh.answer(step([]))
    expect((await page.request(page.list, 1)).params.get('p')).toBe('1')
  })

  it('are not searched any more once another search begins', async () => {
    const page = renderPage('pageSize=2&model=a')
    const first = await page.request(page.list, 0)
    expect(first.signal?.aborted).toBe(false)

    await act(() =>
      page.router.navigate({
        to: '/usage-logs/$section',
        params: { section: 'common' },
        search: { pageSize: 2, model: 'b' },
      } as never)
    )

    const second = await page.request(page.list, 1)
    expect(second.params.get('model_name')).toBe('b')
    expect(first.signal?.aborted).toBe(true)
    expect(page.list()).toHaveLength(2)
  })
})

describe('a search that takes longer than one request', () => {
  it('goes on by itself while nothing is found, and says how far it is', async () => {
    const page = renderPage('pageSize=2')
    await (
      await page.request(page.list, 0)
    ).answer(step([], 'back-15', NOW - 15 * DAY))

    expect(
      await screen.findByText(
        `Searching older logs, nothing found back to ${time(NOW - 15 * DAY)} so far…`
      )
    ).toBeVisible()
    expect(screen.getByRole('progressbar')).toHaveAttribute(
      'aria-valuenow',
      '50'
    )
    expect(screen.queryByText('No Logs Found')).toBeNull()
    const second = await page.request(page.list, 1)
    expect([second.params.get('cursor'), second.params.get('limit')]).toEqual([
      'back-15',
      '2',
    ])
    await second.answer(step([]))

    // Now all was searched.
    expect(await screen.findByText('No Logs Found')).toBeVisible()
    expect(screen.queryByRole('progressbar')).toBeNull()
    expect(page.list()).toHaveLength(2)
  })

  it('can be replaced by a new search at any time, which begins with the newest logs', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=2')
    expect(await screen.findByRole('button', { name: 'Search' })).toBeDisabled()
    await (
      await page.request(page.list, 0)
    ).answer(step([], 'back-1', NOW - DAY))
    await (
      await page.request(page.list, 1)
    ).answer(step([], 'back-2', NOW - 2 * DAY))
    const third = await page.request(page.list, 2)

    await user.click(screen.getByRole('button', { name: 'Search' }))

    expect(third.signal?.aborted).toBe(true)
    await waitFor(() =>
      expect(page.list().at(-1)?.params.has('cursor')).toBe(false)
    )
    await page
      .list()
      .at(-1)
      ?.answer(step(['model-1']))
    expect(await screen.findByText('model-1')).toBeVisible()
    expect(screen.queryByRole('progressbar')).toBeNull()
  })

  it('stops when asked to, does not pretend that there is nothing, and can go on', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=2')
    await (
      await page.request(page.list, 0)
    ).answer(step([], 'back-1', NOW - DAY))
    const second = await page.request(page.list, 1)

    await user.click(await screen.findByRole('button', { name: 'Stop' }))

    expect(second.signal?.aborted).toBe(true)
    expect(await screen.findByText('Nothing found yet')).toBeVisible()
    expect(
      screen.getByText(
        `No matching log since ${time(NOW - DAY)}. Older logs were not searched yet.`
      )
    ).toBeVisible()
    expect(screen.queryByText('No Logs Found')).toBeNull()
    // Neither is the total none.
    expect(screen.queryByText(/^0\+?$/)).toBeNull()
    expect(page.list()).toHaveLength(2)

    await user.click(
      screen.getByRole('button', { name: 'Search further back' })
    )
    const third = await page.request(page.list, 2)
    expect(third.params.get('cursor')).toBe('back-1')
    await third.answer(step(['model-1']))
    expect(await screen.findByText('model-1')).toBeVisible()
  })

  it('shows what it found and waits for the reader when that is not a full page', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=3')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1', 'model-2'], 'back-1', NOW - DAY))

    expect(await screen.findByText('model-1')).toBeVisible()
    expect(
      screen.getByText(
        `These are the matching logs since ${time(NOW - DAY)}. Older logs were not searched yet.`
      )
    ).toBeVisible()
    expect(screen.getByText('2+')).toBeVisible()
    expect(nextButton()).toBeDisabled()
    expect(page.list()).toHaveLength(1)
    expect(page.totals()).toHaveLength(0)

    await user.click(
      screen.getByRole('button', { name: 'Search further back' })
    )
    const second = await page.request(page.list, 1)
    expect([
      second.params.get('page_size'),
      second.params.get('limit'),
      second.params.get('cursor'),
    ]).toEqual(['3', '1', 'back-1'])
    expect(screen.getByText('model-1')).toBeVisible()
    await second.answer(step(['model-3'], 'after-3'))

    expect(await screen.findByText('model-3')).toBeVisible()
    expect(screen.getByText('model-1')).toBeVisible()
    expect(
      screen.queryByRole('button', { name: 'Search further back' })
    ).toBeNull()
    expect(nextButton()).toBeEnabled()

    await user.click(nextButton())
    const next = await page.request(page.list, 2)
    expect([next.params.get('p'), next.params.get('cursor')]).toEqual([
      '2',
      'after-3',
    ])
  })

  it('shows each log once when an older server answers the rest', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=4')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1'], 'back-1', NOW - DAY))
    await user.click(
      await screen.findByRole('button', { name: 'Search further back' })
    )
    // It knows no cursor, and sends the page from its beginning.
    await (
      await page.request(page.list, 1)
    ).answer({
      items: logsNamed('model-1', 'model-2', 'model-3'),
      total: 3,
      page: 1,
      page_size: 4,
    })

    expect(await screen.findByText('model-3')).toBeVisible()
    expect(screen.getAllByText('model-1')).toHaveLength(1)
    expect(screen.getByText('3', { selector: 'span' })).toBeVisible()
    expect(
      screen.queryByRole('button', { name: 'Search further back' })
    ).toBeNull()
  })

  it('keeps what it found when going on fails', async () => {
    const user = userEvent.setup()
    const page = renderPage('pageSize=3')
    await (
      await page.request(page.list, 0)
    ).answer(step(['model-1'], 'back-1', NOW - DAY))
    await user.click(
      await screen.findByRole('button', { name: 'Search further back' })
    )
    await (await page.request(page.list, 1)).fail()

    expect(
      await screen.findByRole('button', { name: 'Search further back' })
    ).toBeEnabled()
    expect(screen.getByText('model-1')).toBeVisible()
    expect(screen.queryByText('Failed to load logs')).toBeNull()
  })
})

describe('the statistics of the usage logs', () => {
  it('add up part after part, and say since when when it takes too long', async () => {
    const page = renderPage('', StatsPage)
    const first = await page.request(page.stats, 0)
    expect(first.params.get('fast')).toBe('1')
    await first.answer({
      quota: 500000,
      rpm: 3,
      tpm: 40,
      next: 'n1',
      searched_to: NOW - DAY,
    })

    expect(await screen.findByText(`${formatLogQuota(500000)}+`)).toBeVisible()
    expect(screen.getByText('Adding up…')).toBeVisible()
    expect(screen.getByText('3')).toBeVisible()
    for (let part = 1; part < 5; part++) {
      const request = await page.request(page.stats, part)
      expect(request.params.get('cursor')).toBe(`n${part}`)
      await request.answer({
        quota: 500000,
        rpm: 0,
        tpm: 0,
        next: `n${part + 1}`,
        searched_to: NOW - (part + 1) * DAY,
      })
    }

    expect(await screen.findByText(`${formatLogQuota(2500000)}+`)).toBeVisible()
    expect(screen.getByText(`since ${time(NOW - 5 * DAY)}`)).toBeVisible()
    expect(screen.getByText('3')).toBeVisible()
    expect(page.stats()).toHaveLength(5)
  })

  it('show no amount before the first part is added up', async () => {
    const page = renderPage('', StatsPage)
    await (
      await page.request(page.stats, 0)
    ).answer({ quota: 0, rpm: 0, tpm: 0, next: 'n1', searched_to: NOW })

    expect(await screen.findByText('Adding up…')).toBeVisible()
    expect(screen.getByText('—')).toBeVisible()
    expect(screen.queryByText(`${formatLogQuota(0)}+`)).toBeNull()
  })

  it('are those of an older server alone when one answers the rest', async () => {
    const page = renderPage('', StatsPage)
    await (
      await page.request(page.stats, 0)
    ).answer({
      quota: 5000000,
      rpm: 1,
      tpm: 2,
      next: 'n1',
      searched_to: NOW - DAY,
    })
    // It knows no parts, and sends the sum of all logs.
    await (
      await page.request(page.stats, 1)
    ).answer({ quota: 6000000, rpm: 3, tpm: 4 })

    expect(await screen.findByText(formatLogQuota(6000000))).toBeVisible()
    expect(screen.getByText('3')).toBeVisible()
    expect(screen.queryByText(/since|Adding up/)).toBeNull()
    expect(page.stats()).toHaveLength(2)
  })

  it('are complete without a note when nothing is left', async () => {
    const page = renderPage('', StatsPage)
    await (
      await page.request(page.stats, 0)
    ).answer({
      quota: 500000,
      rpm: 0,
      tpm: 0,
      next: 'n1',
      searched_to: NOW - DAY,
    })
    await (
      await page.request(page.stats, 1)
    ).answer({ quota: 250000, rpm: 0, tpm: 0, next: '', searched_to: 0 })

    expect(await screen.findByText(formatLogQuota(750000))).toBeVisible()
    expect(screen.queryByText(/since|Adding up/)).toBeNull()
  })
})
