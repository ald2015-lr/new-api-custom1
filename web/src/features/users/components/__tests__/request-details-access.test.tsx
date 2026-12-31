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
import type { RequestDetailUser } from '@/features/request-details/types'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as UsersRoute } from '@/routes/_authenticated/users/index'
import { useAuthStore } from '@/stores/auth-store'

import { Users } from '../..'
import type { User } from '../../types'

const listed = (id: number, username: string): User => ({
  id,
  username,
  display_name: username,
  role: 1,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
})

const recorded = (
  user_id: number,
  username: string,
  enabled: boolean
): RequestDetailUser => ({
  user_id,
  username,
  enabled,
  enabled_at: enabled ? 1_798_000_000 : 0,
  records: 1,
  latest_at: 1_798_000_000,
})

/** The first user is switched on, the second has old records, the last none. */
async function renderUsers(role: number, canView: boolean) {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    permissions: {
      admin_permissions: { request_detail: { read: canView } },
    },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const data: Record<string, unknown> = {
      '/api/user/': {
        items: [listed(7, 'watched'), listed(8, 'earlier'), listed(9, 'other')],
        total: 3,
      },
      '/api/request_details/users': [
        recorded(7, 'watched', true),
        recorded(8, 'earlier', false),
      ],
      '/api/request_details': { items: [], next: 0 },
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
  await screen.findByRole('checkbox', { name: 'Select all' })
  const user = userEvent.setup()
  const rowOf = async (username: string) => {
    const [name] = await screen.findAllByText(username)
    const row = name.closest('tr')
    if (!row) throw new Error('no row')
    return within(row)
  }
  return {
    user,
    rowOf,
    /** Opens the menu of a user and finds the entry, if there is one. */
    menuEntry: async (username: string) => {
      await user.click(
        (await rowOf(username)).getByRole('button', { name: 'Open menu' })
      )
      await screen.findByRole('menuitem', { name: 'Manage Bindings' })
      return screen.queryByRole('menuitem', { name: 'Detailed logs' })
    },
    asked: () => get.mock.calls.some(([url]) => /request_details/.test(url)),
  }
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

const mark = { name: 'Detailed logs are on' }

it('root sees who is recorded and opens the detailed logs of any user', async () => {
  const page = await renderUsers(ROLE.SUPER_ADMIN, false)
  expect(
    await (await page.rowOf('watched')).findByRole('img', mark)
  ).toBeVisible()
  expect(
    (await page.rowOf('earlier')).queryByRole('img', mark)
  ).not.toBeInTheDocument()

  const entry = await page.menuEntry('other')
  if (!entry) throw new Error('no entry')
  await page.user.click(entry)

  const dialog = await screen.findByRole('dialog', { name: 'Detailed logs' })
  expect(dialog).toHaveAccessibleDescription('other (ID: 9)')
  expect(await within(dialog).findByRole('switch')).not.toBeChecked()
})

it('an administrator with the permission finds the entry only on users who have detailed logs', async () => {
  const page = await renderUsers(ROLE.ADMIN, true)
  expect(
    await (await page.rowOf('watched')).findByRole('img', mark)
  ).toBeVisible()

  expect(await page.menuEntry('other')).toBeNull()
  await page.user.keyboard('{Escape}')
  expect(await page.menuEntry('watched')).toBeVisible()
  await page.user.keyboard('{Escape}')
  const entry = await page.menuEntry('earlier')
  if (!entry) throw new Error('no entry')
  await page.user.click(entry)

  const dialog = await screen.findByRole('dialog', { name: 'Detailed logs' })
  expect(
    await within(dialog).findByText(
      'Detailed logs are off. New requests are not saved.'
    )
  ).toBeVisible()
  expect(within(dialog).queryByRole('switch')).toBeNull()
})

it('an administrator without it sees nothing of it and asks the server nothing', async () => {
  const page = await renderUsers(ROLE.ADMIN, false)
  expect(await page.menuEntry('watched')).toBeNull()
  expect(screen.queryByRole('img', { ...mark, hidden: true })).toBeNull()
  expect(page.asked()).toBe(false)
})
