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
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as UsersRoute } from '@/routes/_authenticated/users/index'
import { useAuthStore } from '@/stores/auth-store'

import { Users } from '../..'
import type { User, UserIpsReport } from '../../types'

const customer: User = {
  id: 7,
  username: 'customer',
  display_name: 'Customer',
  role: 1,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
}

const addresses: UserIpsReport = {
  enabled: true,
  days: 30,
  recorded_since: 1,
  first_at: 1,
  totals: { ips: 1, requests: 1, errors: 0, quota: 1 },
  ips: [
    {
      ip: '192.0.2.10',
      requests: 1,
      errors: 0,
      quota: 1,
      first_at: 1,
      last_at: 1,
      user_agent: '',
      other_users: 0,
      tokens: [],
    },
  ],
  others: null,
  truncated: false,
}

async function renderUsers(role: number) {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    permissions: {
      admin_permissions: { billing: { read: true, write: true } },
    },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const data: Record<string, unknown> = {
      '/api/user/': { items: [customer], total: 1 },
      '/api/user/7': customer,
      '/api/user/7/ips': addresses,
      '/api/authz/catalog': { resources: [], roles: [] },
    }
    return { data: { success: true, data: data[url] ?? [] } }
  })
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const users = createRoute({
    getParentRoute: () => auth,
    path: 'users/',
    validateSearch: UsersRoute.options.validateSearch,
    component: () => (
      <TooltipProvider>
        <Users />
      </TooltipProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([users])]),
    history: createMemoryHistory({ initialEntries: ['/users/'] }),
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
  const row = (await screen.findByText('customer')).closest('tr')
  if (!row) throw new Error('no row')
  const requestedIps = () => get.mock.calls.some(([url]) => /ips/.test(url))
  return { row: within(row), requestedIps, user: userEvent.setup() }
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

it('root opens the addresses of a user from the menu of the row', async () => {
  const { row, requestedIps, user } = await renderUsers(ROLE.SUPER_ADMIN)
  await user.click(row.getByRole('button', { name: 'Open menu' }))
  expect(requestedIps()).toBe(false)
  await user.click(
    await screen.findByRole('menuitem', { name: 'API call addresses' })
  )

  const dialog = await screen.findByRole('dialog', {
    name: 'API call addresses',
  })
  expect(dialog).toHaveAccessibleDescription('customer (ID: 7)')
  expect(await within(dialog).findByText('192.0.2.10')).toBeVisible()
})

it('root opens them over the edit drawer, which stays open with its changes', async () => {
  const { row, user } = await renderUsers(ROLE.SUPER_ADMIN)
  await user.click(row.getByRole('button', { name: 'Edit' }))
  const name = await screen.findByDisplayValue('Customer')
  await user.type(name, ' Ltd')
  await user.click(screen.getByRole('button', { name: 'Show addresses' }))

  const dialog = await screen.findByRole('dialog', {
    name: 'API call addresses',
  })
  expect(await within(dialog).findByText('192.0.2.10')).toBeVisible()
  await user.click(within(dialog).getByRole('button', { name: 'Close' }))

  await vi.waitFor(() =>
    expect(
      screen.queryByRole('dialog', { name: 'API call addresses' })
    ).toBeNull()
  )
  expect(screen.getByDisplayValue('Customer Ltd')).toBeVisible()
})

it('an administrator finds them neither in the menu nor in the drawer', async () => {
  const { row, requestedIps, user } = await renderUsers(ROLE.ADMIN)
  await user.click(row.getByRole('button', { name: 'Open menu' }))
  expect(
    await screen.findByRole('menuitem', { name: 'Manage Bindings' })
  ).toBeVisible()
  expect(
    screen.queryByRole('menuitem', { name: 'API call addresses' })
  ).toBeNull()
  await user.keyboard('{Escape}')

  await user.click(row.getByRole('button', { name: 'Edit' }))
  await screen.findByDisplayValue('Customer')
  expect(screen.queryByText('API call addresses')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Show addresses' })).toBeNull()
  expect(requestedIps()).toBe(false)
})
