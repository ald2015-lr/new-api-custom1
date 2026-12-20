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
  createLazyRoute,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  isRedirect,
  lazyRouteComponent,
  Outlet,
  redirect,
} from '@tanstack/react-router'
import { toast } from 'sonner'
import { afterEach, describe, expect, test, vi } from 'vitest'

import { DEFAULT_AUTH_REDIRECT } from '@/features/auth/lib/auth-redirect'
import { SESSION_HINT_COOKIE_NAME } from '@/lib/session-hint'
import { STATUS_STORAGE_KEY } from '@/lib/status-query'
import { Route as appDashboardIndexRoute } from '@/routes/_authenticated/dashboard/index'
import type { FileRoutesById } from '@/routeTree.gen'

import {
  prefetchBootRouteChunks,
  prefetchRouteChunks,
} from '../route-chunk-prefetch'

/**
 * The routes of the page a sign-in lands on by default (DEFAULT_AUTH_REDIRECT)
 * in the app's route tree, which the test router below copies. `satisfies`
 * makes the type check fail when the generated tree (routeTree.gen.ts) no
 * longer has them, for example after the section route was renamed: the
 * prefetch would then no longer find the dashboard page (see routesForHref).
 */
const APP_DASHBOARD_ROUTE_IDS = {
  index: '/_authenticated/dashboard/',
  section: '/_authenticated/dashboard/$section',
} as const satisfies Record<string, keyof FileRoutesById>

/** Where the guard of a route that takes no arguments redirects to. */
function redirectTarget(route: { options: { beforeLoad?: unknown } }) {
  try {
    ;(route.options.beforeLoad as () => void)()
  } catch (error) {
    if (isRedirect(error)) return error.options.to
  }
  return undefined
}

type Page = { default: () => null }

const page = (): Promise<Page> => Promise.resolve({ default: () => null })

/** A failed chunk download, as the rspack chunk loader rejects it. */
function chunkLoadError(chunk: string) {
  return Object.assign(new Error(`Loading chunk ${chunk} failed.`), {
    name: 'ChunkLoadError',
    request: `http://localhost/static/js/async/${chunk}.js`,
  })
}

/**
 * A router shaped like the app's: the sign-in page, the model square (a
 * public page behind a module switch) and console pages behind a layout route
 * with a session guard. Every page is a lazy chunk, as in a production build;
 * the spies record each guard, loader and download. The router starts at
 * `initialEntry`, the URL the visit opened.
 */
function createTestRouter(
  load: {
    section?: () => Promise<Page>
    keys?: () => Promise<{ options: object }>
  } = {},
  initialEntry = '/sign-in'
) {
  const spies = {
    guard: vi.fn(),
    loader: vi.fn(),
    indexGuard: vi.fn(() => {
      throw redirect({
        to: '/dashboard/$section',
        params: { section: 'overview' },
      })
    }),
    layout: vi.fn(page),
    pricing: vi.fn(page),
    section: vi.fn(load.section ?? page),
    keys: vi.fn(
      load.keys ??
        (() =>
          Promise.resolve(
            createLazyRoute('/_authenticated/keys/')({ component: () => null })
          ))
    ),
  }
  const root = createRootRoute({ component: Outlet })
  const auth = createRoute({ getParentRoute: () => root, id: '(auth)' })
  const signIn = createRoute({
    getParentRoute: () => auth,
    path: 'sign-in',
    component: () => null,
  })
  const pricing = createRoute({
    getParentRoute: () => root,
    path: 'pricing/',
    beforeLoad: spies.guard,
    loader: spies.loader,
    component: lazyRouteComponent(spies.pricing),
  })
  const layout = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
    beforeLoad: spies.guard,
    loader: spies.loader,
    component: lazyRouteComponent(spies.layout),
  })
  const dashboardIndex = createRoute({
    getParentRoute: () => layout,
    path: 'dashboard/',
    beforeLoad: spies.indexGuard,
  })
  const dashboardSection = createRoute({
    getParentRoute: () => layout,
    path: 'dashboard/$section',
    beforeLoad: spies.guard,
    loader: spies.loader,
    component: lazyRouteComponent(spies.section),
  })
  const keys = createRoute({
    getParentRoute: () => layout,
    path: 'keys/',
    beforeLoad: spies.guard,
    loader: spies.loader,
  }).lazy(spies.keys as never)
  const router = createRouter({
    routeTree: root.addChildren([
      auth.addChildren([signIn]),
      pricing,
      layout.addChildren([dashboardIndex, dashboardSection, keys]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  return { router, spies }
}

afterEach(() => {
  sessionStorage.clear()
  localStorage.clear()
  document.cookie = `${SESSION_HINT_COOKIE_NAME}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/`
})

/** The cookie the server sets next to a login session (see session-hint.ts). */
function setSessionHint() {
  document.cookie = `${SESSION_HINT_COOKIE_NAME}=1; path=/`
}

/** The last /api/status the app saw, as it keeps it in localStorage. */
function setCachedStatus(headerNavModules: object) {
  localStorage.setItem(
    STATUS_STORAGE_KEY,
    JSON.stringify({ HeaderNavModules: JSON.stringify(headerNavModules) })
  )
}

describe('prefetchRouteChunks', () => {
  test('downloads the chunks of every route of the page, without running a guard or loader', async () => {
    const { router, spies } = createTestRouter()
    await router.load()
    const navigations = vi.fn()
    router.subscribe('onBeforeNavigate', navigations)

    await prefetchRouteChunks(router, '/dashboard/overview')

    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
    expect(spies.keys).not.toHaveBeenCalled()
    expect(spies.guard).not.toHaveBeenCalled()
    expect(spies.loader).not.toHaveBeenCalled()
    expect(navigations).not.toHaveBeenCalled()
    expect(router.state.location.href).toBe('/sign-in')
    expect(router.history.location.pathname).toBe('/sign-in')
    expect(router.state.matches.map((match) => match.routeId)).toEqual([
      '__root__',
      '/(auth)',
      '/(auth)/sign-in',
    ])
  })

  test('a section index route also downloads the section it redirects to', async () => {
    const { router, spies } = createTestRouter()

    await prefetchRouteChunks(router, '/dashboard')

    expect(spies.indexGuard).not.toHaveBeenCalled()
    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
  })

  test('downloads the lazy file of a lazy route, whatever the query and hash', async () => {
    const { router, spies } = createTestRouter()

    await prefetchRouteChunks(router, '/keys?page=2#top')

    expect(spies.keys).toHaveBeenCalledTimes(1)
    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).not.toHaveBeenCalled()
    expect(spies.guard).not.toHaveBeenCalled()
    expect(spies.loader).not.toHaveBeenCalled()
  })

  test('an href that matches no page downloads nothing', async () => {
    const { router, spies } = createTestRouter()

    await prefetchRouteChunks(router, '/no-such-page')

    expect(spies.layout).not.toHaveBeenCalled()
    expect(spies.section).not.toHaveBeenCalled()
    expect(spies.keys).not.toHaveBeenCalled()
  })

  test('a failed download stays silent, and the navigation loads the chunk again', async () => {
    const consoleError = vi.spyOn(console, 'error')
    const storageWrite = vi.spyOn(Storage.prototype, 'setItem')
    const toastCount = toast.getHistory().length
    const { router, spies } = createTestRouter({
      section: vi
        .fn<() => Promise<Page>>()
        .mockRejectedValueOnce(chunkLoadError('42'))
        .mockImplementation(page),
      keys: () => Promise.reject(chunkLoadError('43')),
    })
    await router.load()

    await expect(
      prefetchRouteChunks(router, '/dashboard/overview')
    ).resolves.toBeUndefined()
    await expect(prefetchRouteChunks(router, '/keys')).resolves.toBeUndefined()

    expect(spies.section).toHaveBeenCalledTimes(1)
    expect(spies.keys).toHaveBeenCalledTimes(1)
    expect(consoleError).not.toHaveBeenCalled()
    expect(toast.getHistory().slice(toastCount)).toEqual([])
    // No reload: both reload-once guards write their marker first.
    expect(storageWrite).not.toHaveBeenCalled()
    expect(router.state.location.href).toBe('/sign-in')

    await router.navigate({ to: '/dashboard' })

    expect(router.state.location.href).toBe('/dashboard/overview')
    expect(spies.section).toHaveBeenCalledTimes(2)
    expect(router.state.matches.at(-1)).toMatchObject({
      routeId: '/_authenticated/dashboard/$section',
      status: 'success',
    })
  })
})

describe('prefetchBootRouteChunks', () => {
  test('at a console page with the session hint, downloads the layout and the page before the first load, which reuses them', async () => {
    setSessionHint()
    const { router, spies } = createTestRouter({}, '/dashboard/overview')

    await prefetchBootRouteChunks(router)

    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
    expect(spies.keys).not.toHaveBeenCalled()
    expect(spies.guard).not.toHaveBeenCalled()
    expect(spies.loader).not.toHaveBeenCalled()
    expect(router.state.matches).toEqual([])

    await router.load()

    expect(router.state.matches.at(-1)).toMatchObject({
      routeId: '/_authenticated/dashboard/$section',
      status: 'success',
    })
    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
  })

  test('at a console page without the session hint, downloads nothing', async () => {
    const { router, spies } = createTestRouter({}, '/dashboard/overview')

    await prefetchBootRouteChunks(router)

    expect(spies.layout).not.toHaveBeenCalled()
    expect(spies.section).not.toHaveBeenCalled()
    expect(spies.guard).not.toHaveBeenCalled()
  })

  test.each([
    {
      when: 'requires sign-in and there is no session hint',
      pricing: { enabled: true, requireAuth: true },
      signedIn: false,
      downloads: 0,
    },
    {
      when: 'requires sign-in and there is a session hint',
      pricing: { enabled: true, requireAuth: true },
      signedIn: true,
      downloads: 1,
    },
    {
      when: 'is off',
      pricing: { enabled: false, requireAuth: false },
      signedIn: true,
      downloads: 0,
    },
    {
      when: 'is open to everyone',
      pricing: { enabled: true, requireAuth: false },
      signedIn: false,
      downloads: 1,
    },
    {
      when: 'is not known yet (first visit: the default, open to everyone)',
      pricing: undefined,
      signedIn: false,
      downloads: 1,
    },
  ])(
    'at a page whose module (last known status) $when, downloads it $downloads time(s)',
    async ({ pricing, signedIn, downloads }) => {
      if (pricing) setCachedStatus({ pricing })
      if (signedIn) setSessionHint()
      const { router, spies } = createTestRouter({}, '/pricing?view=table')

      await prefetchBootRouteChunks(router)

      expect(spies.pricing).toHaveBeenCalledTimes(downloads)
      expect(spies.guard).not.toHaveBeenCalled()
      expect(spies.loader).not.toHaveBeenCalled()
    }
  )

  test('at an old console URL, downloads the page it now opens', async () => {
    setSessionHint()
    const { router, spies } = createTestRouter({}, '/console?from=bookmark')

    await prefetchBootRouteChunks(router)

    expect(spies.indexGuard).not.toHaveBeenCalled()
    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
    expect(spies.keys).not.toHaveBeenCalled()
  })
})

describe('the page a sign-in lands on by default', () => {
  test('is a section index in the app, so the prefetch adds its section page', async () => {
    // In the app, the index has no page of its own: it redirects to its
    // default section, the `$section` route next to it.
    expect(appDashboardIndexRoute.options.component).toBeUndefined()
    expect(redirectTarget(appDashboardIndexRoute)).toBe('/dashboard/$section')
    const { router, spies } = createTestRouter()
    expect(Object.keys(router.routesById)).toEqual(
      expect.arrayContaining(Object.values(APP_DASHBOARD_ROUTE_IDS))
    )

    await prefetchRouteChunks(router, DEFAULT_AUTH_REDIRECT)

    expect(spies.layout).toHaveBeenCalledTimes(1)
    expect(spies.section).toHaveBeenCalledTimes(1)
  })
})
