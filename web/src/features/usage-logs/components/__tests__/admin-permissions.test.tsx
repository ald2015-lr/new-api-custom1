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
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { AdminPermissionMatrix } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import { formatLogQuota } from '@/lib/format'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { Route as UsageLogsRoute } from '@/routes/_authenticated/usage-logs/$section'
import { useAuthStore } from '@/stores/auth-store'

import { UsageLogs } from '../..'
import { usageLogSchema } from '../../data/schema'
import type { LogOtherData } from '../../types'

const ALL_QUOTA = 7_000_000
const OWN_QUOTA = 3_000_000
const GONE = 'This request has no detailed log. It may have been deleted'

const log = (id: number, username: string, other: LogOtherData) =>
  usageLogSchema.parse({
    id,
    user_id: 10 + id,
    created_at: 1_800_000_000,
    type: 2,
    content: '',
    username,
    model_name: 'model-a',
    request_id: `request-${id}`,
    other: JSON.stringify(other),
  })

const logs = [
  log(1, 'recorded', { root_info: { request_detail: true } }),
  log(2, 'plain', {}),
  log(3, 'deleted', { root_info: { request_detail: true } }),
]

function renderLogs(role: number, permissions: AdminPermissionMatrix = {}) {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    permissions: { admin_permissions: permissions },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const path = url.split('?')[0]
    if (path === '/api/request_details/by_request/request-3') {
      throw Object.assign(new Error('Request failed with status code 404'), {
        isAxiosError: true,
        response: {
          status: 404,
          data: { success: false, message: GONE, message_key: GONE },
        },
      })
    }
    const data: Record<string, unknown> = {
      '/api/log/': { items: logs, next: '', searched_to: 0 },
      '/api/log/self': { items: [], next: '', searched_to: 0 },
      '/api/log/stat': { quota: ALL_QUOTA, rpm: 11, tpm: 12 },
      '/api/log/self/stat': { quota: OWN_QUOTA, rpm: 1, tpm: 2 },
      '/api/request_details/by_request/request-1': {
        username: 'recorded',
        user_id: 11,
        model_name: 'model-a',
        channel_id: 0,
        request_id: 'request-1',
        response_type: 'application/json',
        status_code: 200,
        request: '{"model":"asked"}',
        response: '{"answer":"given"}',
      },
    }
    return { data: { success: true, data: data[path] ?? [] } }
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
    history: createMemoryHistory({ initialEntries: ['/usage-logs/common'] }),
  })
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return {
    user: userEvent.setup(),
    paths: () => get.mock.calls.map(([url]) => url.split('?')[0]),
  }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

describe('the totals above the logs of all users', () => {
  it.each<[string, number, AdminPermissionMatrix]>([
    ['root', ROLE.SUPER_ADMIN, {}],
    [
      'an administrator with the permission',
      ROLE.ADMIN,
      { log_totals: { read: true } },
    ],
  ])('are there for %s', async (_, role, permissions) => {
    renderLogs(role, permissions)
    expect(await screen.findByText(formatLogQuota(ALL_QUOTA))).toBeVisible()
    expect(screen.getByText('RPM')).toBeVisible()
    expect(screen.getByText('TPM')).toBeVisible()
  })

  it('are not there for another administrator, who still has those of the own logs', async () => {
    const { user, paths } = renderLogs(ROLE.ADMIN, { ops: { read: true } })
    await screen.findByText('recorded')
    expect(screen.queryByText('RPM')).toBeNull()
    expect(screen.queryByText('TPM')).toBeNull()

    await user.click(screen.getByRole('tab', { name: 'Only Mine' }))

    expect(await screen.findByText(formatLogQuota(OWN_QUOTA))).toBeVisible()
    expect(screen.getByText('RPM')).toBeVisible()
    expect(paths()).not.toContain('/api/log/stat')
  })
})

describe('the request and response of a log', () => {
  async function openDetails(
    username: string,
    role: number,
    permissions?: AdminPermissionMatrix
  ) {
    const page = renderLogs(role, permissions)
    const row = (await screen.findByText(username)).closest('tr')
    if (!row) throw new Error('no row')
    await page.user.click(within(row).getByTitle('Click to view full details'))
    const details = await screen.findByRole('dialog', { name: /^Log Details/ })
    return {
      ...page,
      button: () =>
        within(details).queryByRole('button', {
          name: 'View request and response',
        }),
    }
  }

  it.each<[string, number, AdminPermissionMatrix]>([
    ['root', ROLE.SUPER_ADMIN, {}],
    [
      // The upstream diagnostics are another permission.
      'an administrator with the permission alone',
      ROLE.ADMIN,
      { request_detail: { read: true } },
    ],
  ])('open for %s', async (_, role, permissions) => {
    const page = await openDetails('recorded', role, permissions)
    const button = page.button()
    if (!button) throw new Error('no button')
    await page.user.click(button)

    const shown = await screen.findByRole('dialog', { name: 'model-a' })
    expect(shown).toHaveAccessibleDescription('recorded (ID: 11)')
    expect(shown).toHaveTextContent('{"answer":"given"}')
  })

  it('that were deleted are explained by the message of the server', async () => {
    const page = await openDetails('deleted', ROLE.SUPER_ADMIN)
    const button = page.button()
    if (!button) throw new Error('no button')
    await page.user.click(button)

    expect(await screen.findByText(GONE)).toBeVisible()
  })

  it('have no button on a log without them, nor without the permission', async () => {
    const plain = await openDetails('plain', ROLE.SUPER_ADMIN)
    expect(plain.button()).toBeNull()
    cleanup()

    const page = await openDetails('recorded', ROLE.ADMIN, {
      ops: { read: true },
    })
    expect(page.button()).toBeNull()
    expect(page.paths().some((path) => /request_details/.test(path))).toBe(
      false
    )
  })
})
