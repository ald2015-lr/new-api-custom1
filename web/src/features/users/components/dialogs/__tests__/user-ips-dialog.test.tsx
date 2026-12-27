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
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'
import { formatLogQuota } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import type {
  IpUsage,
  IpUsersReport,
  UserIp,
  UserIpsReport,
} from '../../../types'
import { LazyUserIpsDialog } from '../../lazy-user-ips-dialog'

const NOW = 1_800_000_000
const HOUR = 3600
const DAY = 24 * HOUR

const usage: IpUsage = {
  requests: 10,
  errors: 0,
  quota: 500_000,
  first_at: NOW - 40 * DAY,
  last_at: NOW - HOUR,
}

function address(ip: string, fields: Partial<UserIp> = {}): UserIp {
  return {
    ...usage,
    ip,
    user_agent: 'client/1.0',
    other_users: 0,
    tokens: [{ ...usage, id: 1, name: 'main key', deleted: false }],
    ...fields,
  }
}

function report(
  ips: UserIp[],
  fields: Partial<UserIpsReport> = {}
): UserIpsReport {
  return {
    enabled: true,
    days: 30,
    recorded_since: NOW - 80 * DAY,
    first_at: NOW - 40 * DAY,
    totals: { ips: ips.length, requests: 1234, errors: 5, quota: 1_500_000 },
    ips,
    others: null,
    truncated: false,
    ...fields,
  }
}

type Get = (
  url: string,
  params: { ip?: string; days?: number; sort?: string }
) => unknown

/** Answers GET requests; an Error thrown by `get` fails the request. */
function serve(get: Get) {
  return vi.spyOn(api, 'get').mockImplementation(async (url, config) => ({
    data: { success: true, data: get(url, config?.params ?? {}) },
  }))
}

function Page() {
  const [open, setOpen] = useState(true)
  return (
    <>
      <p>Page</p>
      <LazyUserIpsDialog
        user={open ? { id: 7, username: 'customer' } : null}
        onClose={() => setOpen(false)}
      />
    </>
  )
}

function renderDialog() {
  const root = createRootRoute()
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({
        getParentRoute: () => root,
        path: '/',
        component: Page,
      }),
      createRoute({
        getParentRoute: () => root,
        path: '/system-settings/operations/$section',
        component: () => <p>Log settings</p>,
      }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

const entries = () =>
  within(screen.getByRole('list', { name: 'IP addresses' }))
    .getAllByRole('listitem')
    // The keys of an address are a list of their own.
    .filter((item) => within(item).queryByRole('button', { name: /^Who used/ }))

const entryOf = (ip: string) => {
  const entry = entries().find((item) => within(item).queryByText(ip))
  if (!entry) throw new Error(`${ip} is not listed`)
  return within(entry)
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'], now: NOW * 1000 })
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
})

describe('the addresses of the API calls of a user', () => {
  it('are listed with what each spent, its keys and its client', async () => {
    const get = serve(() =>
      report([
        address('192.0.2.10', {
          requests: 1200,
          errors: 3,
          quota: 750_000,
          tokens: [
            { ...usage, id: 1, name: 'main key', deleted: false },
            { ...usage, id: 9, name: '', deleted: true, requests: 1190 },
            { ...usage, id: 0, name: '', deleted: false },
          ],
        }),
      ])
    )
    renderDialog()

    expect(
      await screen.findByRole('dialog', { name: 'API call addresses' })
    ).toHaveAccessibleDescription('customer (ID: 7)')
    await screen.findByRole('list', { name: 'IP addresses' })
    expect(get).toHaveBeenCalledWith(
      '/api/user/7/ips',
      expect.objectContaining({ params: { days: 30, sort: 'quota' } })
    )
    const entry = entryOf('192.0.2.10')
    expect(entry.getByText(formatLogQuota(750_000))).toBeVisible()
    expect(entry.getByText(/Failed 3/)).toBeVisible()
    expect(entry.getByText('client/1.0')).toBeVisible()
    const keys = entry.getAllByRole('listitem').map((key) => key.textContent)
    expect(keys[0]).toContain('main key')
    expect(keys[1]).toMatch(/^#9 \(Deleted\) .*1,190 requests/)
    expect(keys[2]).toContain('Playground')
    // The sums of the period.
    expect(screen.getByText(formatLogQuota(1_500_000))).toBeVisible()
    expect(screen.getByText('1,234')).toBeVisible()
  })

  it('are marked as new within 72 hours, but not when the whole account is that recent', async () => {
    const recent = address('198.51.100.7', { first_at: NOW - 71 * HOUR })
    const old = address('192.0.2.10', { first_at: NOW - 73 * HOUR })
    let answer = report([recent, old])
    serve(() => answer)
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })

    expect(
      entryOf('198.51.100.7').getByText('New in the last 3 days')
    ).toBeVisible()
    expect(
      entryOf('192.0.2.10').queryByText('New in the last 3 days')
    ).toBeNull()

    cleanup()
    answer = report([recent], { first_at: NOW - 71 * HOUR })
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })
    expect(screen.queryByText('New in the last 3 days')).toBeNull()
  })

  it('say when a key was only tried out', async () => {
    serve(() => report([address('192.0.2.10', { requests: 0, quota: 0 })]))
    renderDialog()
    expect(
      await screen.findByText(/only checked models, balance or tasks/)
    ).toBeVisible()
  })

  it('lead to the other users of the address, and back with the keyboard', async () => {
    const user = userEvent.setup()
    const others: IpUsersReport = {
      ip: '2001:db8:1:2::/64',
      days: 30,
      users: [
        {
          ...usage,
          user_id: 7,
          username: 'customer',
          user_agent: 'client/1.0',
        },
        { ...usage, user_id: 8, username: '', user_agent: 'other/2.0' },
      ],
      truncated: false,
    }
    const get = serve((url) =>
      url === '/api/user_ips'
        ? others
        : report([address('2001:db8:1:2::/64', { other_users: 1 })])
    )
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })
    const entry = entryOf('2001:db8:1:2::/64')
    expect(entry.getByText('Also used by other users: 1')).toBeVisible()
    expect(get).toHaveBeenCalledTimes(1)

    const button = entry.getByRole('button', {
      name: /^Who used 2001:db8:1:2::/,
    })
    button.focus()
    await user.keyboard('{Enter}')

    const dialog = await screen.findByRole('dialog', {
      name: /^Who used 2001:db8:1:2::/,
    })
    const users = within(
      await within(dialog).findByRole('list', { name: 'Users' })
    ).getAllByRole('listitem')
    expect(get).toHaveBeenLastCalledWith(
      '/api/user_ips',
      expect.objectContaining({
        params: { ip: '2001:db8:1:2::/64', days: 30 },
      })
    )
    expect(users[0]).toHaveTextContent('customer (ID: 7)This user')
    expect(users[1]).toHaveTextContent('Deleted (ID: 8)')
    expect(users[1]).not.toHaveTextContent('This user')

    await user.keyboard('{Escape}')
    await vi.waitFor(() => expect(button).toHaveFocus())
    expect(
      screen.getByRole('dialog', { name: 'API call addresses' })
    ).toBeVisible()
  })

  it('are asked for again when another period is chosen', async () => {
    const user = userEvent.setup()
    const get = serve((_url, params) =>
      report([address(params.days === 7 ? '192.0.2.7' : '192.0.2.30')], {
        days: Number(params.days),
      })
    )
    renderDialog()
    expect(await screen.findByText('192.0.2.30')).toBeVisible()

    await user.click(screen.getByRole('tab', { name: '7 days' }))

    expect(await screen.findByText('192.0.2.7')).toBeVisible()
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/7/ips',
      expect.objectContaining({ params: { days: 7, sort: 'quota' } })
    )
  })

  it('show the one that spent the most first, with its part of the total, and the last used on request', async () => {
    const user = userEvent.setup()
    const thief = address('198.51.100.77', { quota: 73_400, requests: 9 })
    const phone = address('192.0.2.10', { quota: 26_500 })
    const tried = address('192.0.2.11', { quota: 100 })
    const get = serve((_url, params) =>
      report(
        params.sort === 'quota' ? [thief, phone, tried] : [tried, phone, thief],
        {
          totals: { ips: 3, requests: 29, errors: 0, quota: 100_000 },
          truncated: true,
        }
      )
    )
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })
    expect(entries()[0]).toHaveTextContent('198.51.100.77')
    expect(entries()[0]).toHaveTextContent('73% of the total')
    // The translations of the tests, not those of the page, escape the "<".
    expect(entries()[2]).toHaveTextContent(/(<|&lt;)1% of the total/)
    expect(
      screen.getByText('Only the 3 addresses that spent the most are listed.')
    ).toBeVisible()

    await user.click(screen.getByRole('tab', { name: 'Latest use' }))

    await vi.waitFor(() => expect(entries()[0]).toHaveTextContent('192.0.2.11'))
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/7/ips',
      expect.objectContaining({ params: { days: 30, sort: 'last_at' } })
    )
    expect(
      screen.getByText('Only the 3 addresses used last are listed.')
    ).toBeVisible()
  })

  it('lead to the logs of the calls from there, unless there were none', async () => {
    const network = '2001:db8:1:2::/64'
    serve(() =>
      report([
        address(network, {
          first_at: NOW - 40 * DAY,
          last_at: NOW - 20 * DAY,
        }),
        address('192.0.2.10', { first_at: NOW - 3 * DAY }),
        address('192.0.2.11', { requests: 0 }),
      ])
    )
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })
    const logsOf = (ip: string) => {
      const link = entryOf(ip).getByRole('button', { name: 'View logs' })
      expect(link).toHaveAttribute('target', '_blank')
      const { pathname, searchParams } = new URL(
        link.getAttribute('href') ?? '',
        'http://localhost'
      )
      expect(pathname).toBe('/usage-logs/common')
      return Object.fromEntries(searchParams)
    }

    // A long request can be logged before it is counted.
    expect(logsOf(network)).toEqual({
      ip: network,
      username: 'customer',
      startTime: String((NOW - 30 * DAY) * 1000),
      endTime: String((NOW - 20 * DAY + HOUR) * 1000),
    })
    expect(logsOf('192.0.2.10')).toEqual({
      ip: '192.0.2.10',
      username: 'customer',
      startTime: String((NOW - 3 * DAY - HOUR) * 1000),
      endTime: String(NOW * 1000),
    })
    expect(
      entryOf('192.0.2.11').queryByRole('button', { name: 'View logs' })
    ).toBeNull()
  })

  it('come 50 at a time, with a note when the server listed only a part', async () => {
    const user = userEvent.setup()
    const ips = Array.from({ length: 120 }, (_, index) =>
      address(`192.0.2.${index}`)
    )
    serve(() =>
      report(ips, {
        truncated: true,
        others: { ...usage, requests: 77 },
      })
    )
    renderDialog()
    await screen.findByRole('list', { name: 'IP addresses' })
    expect(entries()).toHaveLength(50)

    await user.click(
      screen.getByRole('button', { name: 'Show more (70 left)' })
    )
    expect(entries()).toHaveLength(100)
    await user.click(
      screen.getByRole('button', { name: 'Show more (20 left)' })
    )
    expect(entries()).toHaveLength(120)
    expect(screen.queryByRole('button', { name: /^Show more/ })).toBeNull()
    expect(
      screen.getByText('Only the 120 addresses that spent the most are listed.')
    ).toBeVisible()
    expect(screen.getByText('Other addresses')).toBeVisible()
    expect(screen.getByText('77')).toBeVisible()
  })

  it('show three keys of an address first', async () => {
    const user = userEvent.setup()
    serve(() =>
      report([
        address('192.0.2.10', {
          tokens: [1, 2, 3, 4].map((id) => ({
            ...usage,
            id,
            name: `key ${id}`,
            deleted: false,
          })),
        }),
      ])
    )
    renderDialog()
    expect(await screen.findByText('key 3')).toBeVisible()
    expect(screen.queryByText('key 4')).toBeNull()

    const all = screen.getByRole('button', { name: 'Show all 4 API keys' })
    expect(all).toHaveAttribute('aria-expanded', 'false')
    await user.click(all)
    expect(screen.getByText('key 4')).toBeVisible()
  })
})

it('the mark of the user an address was opened from cannot be read as the one signed in', () => {
  // 当前 and 目前 are also said of the account that is signed in.
  for (const locale of [zh, zhTW]) {
    expect(locale.translation['This user']).toMatch(/正在查看/)
  }
})

describe('a user without recorded addresses', () => {
  it('reads that nothing was recorded, and since when there are records', async () => {
    serve(() => report([], { recorded_since: NOW - 2 * DAY, first_at: 0 }))
    renderDialog()
    expect(await screen.findByText('No calls recorded yet')).toBeVisible()
    expect(
      screen.getByText(
        /^No API call of this user was recorded in the last 30 days\. The records begin on /
      )
    ).toBeVisible()
  })

  it('leads to the settings when recording is off', async () => {
    const user = userEvent.setup()
    serve(() => report([], { enabled: false, recorded_since: 0, first_at: 0 }))
    renderDialog()
    expect(await screen.findByText('IP recording is off')).toBeVisible()
    await user.click(screen.getByRole('button', { name: 'Open settings' }))
    expect(await screen.findByText('Log settings')).toBeVisible()
  })

  it('is not mistaken for a failed request, which can be repeated', async () => {
    const user = userEvent.setup()
    let fails = true
    serve(() => {
      if (fails) throw new Error('the database is away')
      return report([address('192.0.2.10')])
    })
    renderDialog()
    expect(await screen.findByText('Failed to load')).toBeVisible()
    expect(screen.queryByText('No calls recorded yet')).toBeNull()

    fails = false
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('192.0.2.10')).toBeVisible()
  })
})

it('an administrator below root gets no dialog and asks the server nothing', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 2, username: 'admin', role: ROLE.ADMIN })
  const get = serve(() => report([address('192.0.2.10')]))
  renderDialog()
  expect(await screen.findByText('Page')).toBeVisible()
  // Neither the dialog nor the notice that its code is loading.
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByRole('status')).toBeNull()
  expect(get).not.toHaveBeenCalled()
})
