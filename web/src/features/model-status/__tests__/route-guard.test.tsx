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
import { QueryClient } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as ModelStatusRoute } from '@/routes/_authenticated/model-status/index'
import { useAuthStore } from '@/stores/auth-store'

type RouterContext = { queryClient: QueryClient }
type Guard = (match: { context: RouterContext }) => Promise<void>

afterEach(() => {
  useAuthStore.getState().auth.reset()
  window.localStorage.clear()
})

/** Where a hard load of /model-status ends up, through the real guard. */
async function landingPath() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const root = createRootRouteWithContext<RouterContext>()()
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({
        getParentRoute: () => root,
        path: '/model-status',
        beforeLoad: ModelStatusRoute.options.beforeLoad as Guard,
      }),
      createRoute({ getParentRoute: () => root, path: '/403' }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/model-status'] }),
    context: { queryClient },
  })
  await router.load()
  return router.state.location.pathname
}

function signInAs(role: number) {
  useAuthStore.getState().auth.setUser({ id: 2, username: 'someone', role })
}

function answerStatus(status: Record<string, unknown>) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: status },
  })
}

describe('model status route guard', () => {
  it('sends a user to 403 when the status request fails', async () => {
    signInAs(ROLE.USER)
    vi.spyOn(api, 'get').mockRejectedValue(new Error('Network Error'))

    expect(await landingPath()).toBe('/403')
  })

  it('sends a user to 403 while the user page is off', async () => {
    signInAs(ROLE.USER)
    answerStatus({ fingerprint_public_status_enabled: false })

    expect(await landingPath()).toBe('/403')
  })

  it('lets a user in while the user page is on', async () => {
    signInAs(ROLE.USER)
    answerStatus({ fingerprint_public_status_enabled: true })

    expect(await landingPath()).toBe('/model-status')
  })

  it('does not read the status again when only the filters in the address change', async () => {
    signInAs(ROLE.USER)
    answerStatus({ fingerprint_public_status_enabled: true })
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const root = createRootRouteWithContext<RouterContext>()()
    const router = createRouter({
      routeTree: root.addChildren([
        createRoute({
          getParentRoute: () => root,
          path: '/model-status',
          validateSearch: ModelStatusRoute.options.validateSearch,
          beforeLoad: ModelStatusRoute.options.beforeLoad as Guard,
        }),
        createRoute({ getParentRoute: () => root, path: '/403' }),
      ]),
      history: createMemoryHistory({ initialEntries: ['/model-status'] }),
      context: { queryClient },
    })
    await router.load()
    // The status read is cached as fresh; drop it so a second guard run
    // would have to read it again.
    queryClient.removeQueries({ queryKey: ['status'] })
    const reads = vi.mocked(api.get).mock.calls.length

    await router.navigate({
      to: '/model-status',
      search: { status: 'pending_review' },
    } as never)

    expect(router.state.location.pathname).toBe('/model-status')
    expect(vi.mocked(api.get).mock.calls.length).toBe(reads)
  })

  it('lets root in while the user page is off', async () => {
    signInAs(ROLE.SUPER_ADMIN)
    answerStatus({ fingerprint_public_status_enabled: false })

    expect(await landingPath()).toBe('/model-status')
  })
})
