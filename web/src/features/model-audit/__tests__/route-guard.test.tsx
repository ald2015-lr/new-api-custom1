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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { afterEach, describe, expect, it } from 'vitest'

import { ROLE } from '@/lib/roles'
import { Route as SectionRoute } from '@/routes/_authenticated/model-audit/$section'
import { Route as IndexRoute } from '@/routes/_authenticated/model-audit/index'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

type SectionGuard = (context: { params: { section: string } }) => void

const ROOT: AuthUser = { id: 1, username: 'root', role: ROLE.SUPER_ADMIN }
const ADMIN: AuthUser = { id: 2, username: 'admin', role: ROLE.ADMIN }
const AUDIT_ADMIN: AuthUser = {
  ...ADMIN,
  permissions: { admin_permissions: { model_audit: { read: true } } },
}

afterEach(() => {
  useAuthStore.getState().auth.reset()
})

/** Where a hard load of path ends up, through the real model audit guards. */
async function landingPath(path: string) {
  const root = createRootRoute()
  const audit = createRoute({
    getParentRoute: () => root,
    path: '/model-audit',
  })
  const router = createRouter({
    routeTree: root.addChildren([
      audit.addChildren([
        createRoute({
          getParentRoute: () => audit,
          path: '/',
          beforeLoad: IndexRoute.options.beforeLoad as () => void,
        }),
        createRoute({
          getParentRoute: () => audit,
          path: '/$section',
          beforeLoad: SectionRoute.options.beforeLoad as SectionGuard,
        }),
      ]),
      createRoute({ getParentRoute: () => root, path: '/403' }),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  await router.load()
  return router.state.location.pathname
}

describe('model audit routes', () => {
  it('sends an admin without model audit read to 403 from a section and from the index', async () => {
    useAuthStore.getState().auth.setUser(ADMIN)

    expect(await landingPath('/model-audit/status')).toBe('/403')
    expect(await landingPath('/model-audit')).toBe('/403')
  })

  it('lets an admin with model audit read open a section and sends the index to the status section', async () => {
    useAuthStore.getState().auth.setUser(AUDIT_ADMIN)

    expect(await landingPath('/model-audit/runs')).toBe('/model-audit/runs')
    expect(await landingPath('/model-audit')).toBe('/model-audit/status')
  })

  it('sends an admin whose model audit read root removed to 403', async () => {
    useAuthStore.getState().auth.setUser({
      ...ADMIN,
      permissions: {
        admin_permissions: { model_audit: { read: false, write: true } },
      },
    })

    expect(await landingPath('/model-audit/status')).toBe('/403')
  })

  it('sends a common user holding a stale model audit cell to 403', async () => {
    useAuthStore.getState().auth.setUser({
      ...AUDIT_ADMIN,
      role: ROLE.USER,
    })

    expect(await landingPath('/model-audit/status')).toBe('/403')
  })

  it('sends a signed-out visitor to 403', async () => {
    expect(await landingPath('/model-audit/runs')).toBe('/403')
  })

  it('lets root open every section', async () => {
    useAuthStore.getState().auth.setUser(ROOT)

    for (const section of [
      'status',
      'quick-checks',
      'runs',
      'references',
      'keys',
      'setup',
      'alarms',
    ]) {
      expect(await landingPath(`/model-audit/${section}`)).toBe(
        `/model-audit/${section}`
      )
    }
  })

  it('sends root from the index and from an unknown section to the status section', async () => {
    useAuthStore.getState().auth.setUser(ROOT)

    expect(await landingPath('/model-audit')).toBe('/model-audit/status')
    expect(await landingPath('/model-audit/no-such-section')).toBe(
      '/model-audit/status'
    )
  })
})
