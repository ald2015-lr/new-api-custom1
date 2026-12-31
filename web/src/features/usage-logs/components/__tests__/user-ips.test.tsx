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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { Route as UsageLogsRoute } from '@/routes/_authenticated/usage-logs/$section'
import { useAuthStore } from '@/stores/auth-store'

import { UsageLogs } from '../..'
import { usageLogSchema } from '../../data/schema'
import type { LogOtherData } from '../../types'

const ADDRESS = '2001:db8:1:2:3:4:5:6'

function log(id: number, username: string, ip: string, other: LogOtherData) {
  return usageLogSchema.parse({
    id,
    user_id: 10 + id,
    created_at: 1_800_000_000,
    type: 2,
    content: '',
    username,
    model_name: 'model-a',
    ip,
    other: JSON.stringify(other),
  })
}

/** What the server sends to root; to administrators it sends no address. */
const logs = [
  log(1, 'customer', ADDRESS, { root_info: { site_ip: true } }),
  log(2, 'open-user', '192.0.2.2', {}),
]

function isPhone(phone: boolean) {
  vi.spyOn(window, 'matchMedia').mockImplementation(
    (query) =>
      ({
        matches: phone,
        media: query,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
        addListener: () => undefined,
        removeListener: () => undefined,
      }) as unknown as MediaQueryList
  )
}

function renderLogs(role: number, search = '', phone = false) {
  isPhone(phone)
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    // An administrator who reads the diagnostics gets the root tier.
    permissions: {
      admin_permissions: {
        ops: { read: true },
        billing: { read: true, write: true },
        log_totals: { read: true },
      },
    },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const path = url.split('?')[0]
    let data: unknown = []
    if (path === '/api/log/') {
      data = { items: logs, next: '', searched_to: 0 }
    } else if (path === '/api/log/self') {
      data = { items: [], next: '', searched_to: 0 }
    } else if (path.endsWith('/stat')) {
      data = { quota: 0, rpm: 0, tpm: 0 }
    } else if (/^\/api\/user\/\d+\/ips$/.test(path)) {
      data = {
        enabled: true,
        days: 30,
        recorded_since: 1,
        first_at: 1,
        totals: { ips: 0, requests: 0, errors: 0, quota: 0 },
        ips: [],
        others: null,
        truncated: false,
      }
    }
    return { data: { success: true, data } }
  })
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const page = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    component: UsageLogs,
    validateSearch: UsageLogsRoute.options.validateSearch,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([page])]),
    history: createMemoryHistory({
      initialEntries: [`/usage-logs/common${search}`],
    }),
  })
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  /** The addresses the requests to one path were filtered by. */
  const filters = (path: string) =>
    get.mock.calls
      .map(([url]) => url)
      .filter((url) => url.split('?')[0] === path)
      .map((url) => new URLSearchParams(url.split('?')[1]).get('ip'))
  const urls = () => get.mock.calls.map(([url]) => url)
  return { router, filters, urls, user: userEvent.setup() }
}

const allAddresses = (ip: string) =>
  screen.getByRole('button', { name: `${ip}: All addresses of this user` })

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

describe('the address in the list of the usage logs', () => {
  it('leads root to all addresses of the user', async () => {
    const { urls, user } = renderLogs(ROLE.SUPER_ADMIN)
    expect(await screen.findByText('192.0.2.2')).toBeVisible()
    await user.click(allAddresses(ADDRESS))

    expect(
      await screen.findByRole('dialog', { name: 'API call addresses' })
    ).toHaveAccessibleDescription('customer (ID: 11)')
    await vi.waitFor(() => expect(urls()).toContain('/api/user/11/ips'))
  })

  it('is hidden with the other sensitive data', async () => {
    const { user } = renderLogs(ROLE.SUPER_ADMIN)
    await screen.findByText(ADDRESS)
    await user.click(screen.getByRole('button', { name: 'Hide' }))
    expect(screen.queryByText(ADDRESS)).toBeNull()
    expect(document.body.innerHTML).not.toContain(ADDRESS)
  })

  it('is not there for an administrator with the diagnostics', async () => {
    renderLogs(ROLE.ADMIN)
    await screen.findByText('customer')
    expect(screen.queryByText('192.0.2.2')).toBeNull()
    expect(
      screen.queryByRole('button', { name: /All addresses of this user/ })
    ).toBeNull()
  })

  it('is a field of the card on a phone', async () => {
    const { user } = renderLogs(ROLE.SUPER_ADMIN, '', true)
    await user.click(
      await screen.findByRole('button', { name: `IP address: ${ADDRESS}` })
    )
    const field = await screen.findByRole('dialog', { name: 'IP address' })
    expect(within(field).getByText(ADDRESS)).toBeVisible()
    await user.click(
      within(field).getByRole('button', { name: 'All addresses of this user' })
    )
    expect(
      await screen.findByRole('dialog', { name: 'API call addresses' })
    ).toHaveAccessibleDescription('customer (ID: 11)')
  })
})

describe('the filter by address', () => {
  it('goes from the field of root to the list and to the sum', async () => {
    const { router, filters, user } = renderLogs(ROLE.SUPER_ADMIN)
    await screen.findByText(ADDRESS)
    expect(filters('/api/log/')).toEqual([null])

    await user.click(screen.getByRole('button', { name: 'Expand' }))
    const field = screen.getByRole('textbox', { name: 'IP address' })
    await user.type(field, '192.0.2')
    expect(field).toHaveAttribute('aria-invalid', 'true')
    vi.spyOn(toast, 'error').mockReturnValue('toast')
    await user.type(field, '{Enter}')
    expect(toast.error).toHaveBeenCalledWith('Enter a valid IP address')
    expect(filters('/api/log/')).toEqual([null])

    await user.type(field, '.2 {Enter}')

    await vi.waitFor(() =>
      expect(filters('/api/log/').at(-1)).toBe('192.0.2.2')
    )
    expect(filters('/api/log/stat').at(-1)).toBe('192.0.2.2')
    expect(field).toHaveAttribute('aria-invalid', 'false')
    expect(router.state.location.search).toMatchObject({ ip: '192.0.2.2' })
  })

  it('takes an IPv6 network as the list of addresses shows it, and no other', async () => {
    const { filters, user } = renderLogs(ROLE.SUPER_ADMIN)
    await screen.findByText(ADDRESS)
    await user.click(screen.getByRole('button', { name: 'Expand' }))
    const field = screen.getByRole('textbox', { name: 'IP address' })
    const refused = vi.spyOn(toast, 'error').mockReturnValue('toast')
    for (const other of ['2001:db8:1:2::/48', '192.0.2.0/64', '/64']) {
      await user.clear(field)
      await user.type(field, `${other}{Enter}`)
      expect(field).toHaveAttribute('aria-invalid', 'true')
    }
    expect(refused).toHaveBeenCalledTimes(3)
    expect(filters('/api/log/')).toEqual([null])

    await user.clear(field)
    await user.type(field, '2001:db8:1:2::/64{Enter}')
    await vi.waitFor(() =>
      expect(filters('/api/log/').at(-1)).toBe('2001:db8:1:2::/64')
    )
    expect(refused).toHaveBeenCalledTimes(3)
  })

  it('of a shared link does nothing for an administrator', async () => {
    const { filters, user } = renderLogs(ROLE.ADMIN, '?ip=192.0.2.2')
    await screen.findByText('customer')
    expect(filters('/api/log/')).toEqual([null])
    expect(filters('/api/log/stat')).toEqual([null])
    await user.click(screen.getByRole('button', { name: 'Expand' }))
    expect(screen.queryByRole('textbox', { name: 'IP address' })).toBeNull()
  })

  it('is not sent for the own logs of root', async () => {
    const { filters, user } = renderLogs(ROLE.SUPER_ADMIN, '?ip=192.0.2.2')
    await vi.waitFor(() => expect(filters('/api/log/')).toEqual(['192.0.2.2']))
    await user.click(screen.getByRole('tab', { name: 'Only Mine' }))
    await vi.waitFor(() => expect(filters('/api/log/self')).toEqual([null]))
  })
})

describe('the details of a log', () => {
  async function openDetails(role: number, username: string) {
    const page = renderLogs(role)
    const row = (await screen.findByText(username)).closest('tr')
    if (!row) throw new Error('no row')
    await page.user.click(within(row).getByTitle('Click to view full details'))
    return {
      ...page,
      details: within(
        await screen.findByRole('dialog', { name: /^Log Details/ })
      ),
    }
  }

  it('tell root who sees the address, and lead to all of the user', async () => {
    const { details, user } = await openDetails(ROLE.SUPER_ADMIN, 'customer')
    expect(details.getByText(ADDRESS)).toBeVisible()
    expect(details.getByText('Only root sees this address.')).toBeVisible()
    // The mark alone is no diagnostic of the upstream.
    expect(details.queryByText('Upstream diagnostics')).toBeNull()

    await user.click(
      details.getByRole('button', { name: 'All addresses of this user' })
    )
    expect(
      await screen.findByRole('dialog', { name: 'API call addresses' })
    ).toHaveAccessibleDescription('customer (ID: 11)')
  })

  it('do not claim that when the user shows addresses himself', async () => {
    const { details } = await openDetails(ROLE.SUPER_ADMIN, 'open-user')
    expect(details.getByText('192.0.2.2')).toBeVisible()
    expect(details.queryByText('Only root sees this address.')).toBeNull()
  })

  it('keep showing an administrator the address of such a user, without a way further', async () => {
    const { details } = await openDetails(ROLE.ADMIN, 'open-user')
    expect(details.getByText('192.0.2.2')).toBeVisible()
    expect(
      details.queryByRole('button', { name: 'All addresses of this user' })
    ).toBeNull()
  })
})
