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
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'

import type { AdminPermissionMatrix } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { Route as SectionRoute } from '@/routes/_authenticated/dashboard/$section'
import { useAuthStore } from '@/stores/auth-store'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: () => undefined },
}))

/** Opens a section of the dashboard and keeps the paths it asks for. */
async function openSection(
  section: string,
  role: number,
  permissions: AdminPermissionMatrix = {}
) {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    permissions: { admin_permissions: permissions },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: { success: true, data: url.startsWith('/api/data/') ? [] : {} },
  }))
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const page = createRoute({
    getParentRoute: () => auth,
    path: '/dashboard/$section',
    beforeLoad: (options) =>
      SectionRoute.options.beforeLoad?.(options as never),
    component: SectionRoute.options.component,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([page])]),
    history: createMemoryHistory({
      initialEntries: [`/dashboard/${section}`],
    }),
  })
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByRole('heading', { level: 2 })
  return {
    user: userEvent.setup(),
    address: () => router.state.location.pathname,
    usagePaths: () =>
      get.mock.calls
        .map(([url]) => url)
        .filter((url) => /^\/api\/data\/(?!perf-metrics)/.test(url)),
    performancePaths: () =>
      get.mock.calls.filter(([url]) => /perf-metrics/.test(url)),
  }
}

beforeAll(() => {
  // jsdom has no animations; the scroll area of the filter asks for them.
  Element.prototype.getAnimations = () => []
})

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

describe('for root and an administrator who may see the totals', () => {
  it.each<[string, number, AdminPermissionMatrix]>([
    ['root', ROLE.SUPER_ADMIN, {}],
    ['the administrator', ROLE.ADMIN, { log_totals: { read: true } }],
  ])('the sections of %s are about all users', async (_, role, permissions) => {
    const page = await openSection('models', role, permissions)
    await waitFor(() => expect(page.usagePaths()).toEqual(['/api/data/']))

    await page.user.click(screen.getByRole('button', { name: 'Filter' }))
    expect(
      await screen.findByRole('textbox', { name: 'Username' })
    ).toBeVisible()
    await page.user.keyboard('{Escape}')

    await page.user.click(await screen.findByRole('tab', { name: 'Flow' }))
    await waitFor(() => expect(page.usagePaths()).toContain('/api/data/flow'))
    expect(
      await screen.findByRole('combobox', { name: 'All users' })
    ).toBeVisible()

    await page.user.click(screen.getByRole('tab', { name: 'User Analytics' }))
    await waitFor(() => expect(page.usagePaths()).toContain('/api/data/users'))
    expect(page.address()).toBe('/dashboard/users')
  })
})

describe('for another administrator', () => {
  // The node breakdown of the flow comes with this one, for all users only.
  const permissions = { ops: { read: true } }

  it('the sections are about the own usage, and the performance stays', async () => {
    const page = await openSection('models', ROLE.ADMIN, permissions)
    await waitFor(() => expect(page.usagePaths()).toEqual(['/api/data/self']))
    await waitFor(() => expect(page.performancePaths()).toHaveLength(1))
    expect(screen.getAllByRole('tab').map((tab) => tab.textContent)).toEqual(
      expect.not.arrayContaining(['User Analytics'])
    )

    await page.user.click(screen.getByRole('button', { name: 'Filter' }))
    expect(
      await screen.findByRole('dialog', { name: 'Model Analytics Filters' })
    ).toBeVisible()
    expect(screen.queryByRole('textbox', { name: 'Username' })).toBeNull()
    expect(screen.queryByText('Admin Only')).toBeNull()
    await page.user.keyboard('{Escape}')

    await page.user.click(await screen.findByRole('tab', { name: 'Flow' }))
    await waitFor(() =>
      expect(page.usagePaths()).toEqual([
        '/api/data/self',
        '/api/data/flow/self',
      ])
    )
    expect(screen.getByRole('button', { name: 'Token' })).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Node' })).toBeNull()
    expect(screen.queryByRole('combobox', { name: 'All users' })).toBeNull()
  })

  it('the address of the user analytics leads to the overview', async () => {
    const page = await openSection('users', ROLE.ADMIN, permissions)
    await waitFor(() => expect(page.address()).toBe('/dashboard/overview'))
    expect(page.usagePaths()).not.toContain('/api/data/users')
  })
})
