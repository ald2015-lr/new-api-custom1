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
import type { AnyRoute, AnyRouter } from '@tanstack/react-router'

import type { FileRoutesById } from '@/routeTree.gen'

import { resolveLegacyRoute } from './legacy-route'
import { getModuleAccess, type HeaderNavModule } from './nav-modules'
import { hasSessionHint } from './session-hint'

/** The layout route of the console pages, behind the session guard. */
const CONSOLE_LAYOUT_ROUTE_ID = '/_authenticated' satisfies keyof FileRoutesById

/**
 * The public pages behind a header-nav module switch (HeaderNavModules), by
 * route id. Their guards send the visitor home when the module is off, and to
 * sign-in when it requires an account and nobody is signed in.
 */
const NAV_MODULE_PAGES: Partial<Record<string, HeaderNavModule>> = {
  '/pricing/': 'pricing',
  '/pricing/$modelId/': 'pricing',
  '/rankings/': 'rankings',
} satisfies Partial<Record<keyof FileRoutesById, HeaderNavModule>>

/**
 * The routes whose code the page at `href` needs: every route its path
 * matches, layouts included. A section index route without a page of its own
 * (`/dashboard`, `/usage-logs`, ...) only redirects to its default section, so
 * the `$section` route next to it, the page the user ends on, is added. An
 * href that matches no page needs nothing.
 */
function routesForHref(router: AnyRouter, href: string): AnyRoute[] {
  const pathname = href.split(/[?#]/, 1)[0] || '/'
  const [matched, , page] = router.getMatchedRoutes(pathname)
  if (!page) return []
  const section = page.options.component
    ? undefined
    : router.routesById[`${page.id}$section`]
  return section ? [...matched, section] : [...matched]
}

/**
 * Download the code of the page at `href` without opening it: the lazy chunks
 * of its routes, through the router's loadRouteChunk. Unlike preloadRoute and
 * the router's preload on intent, this runs no beforeLoad and no loader, so it
 * sends no API request, never redirects or navigates and leaves the session
 * alone. Never rejects: a chunk that fails to download is left to the
 * navigation, which loads it again and handles a failure as before (no toast,
 * no reload from here).
 */
export async function prefetchRouteChunks(
  router: AnyRouter,
  href: string
): Promise<void> {
  try {
    await Promise.allSettled(
      routesForHref(router, href).map((route) => router.loadRouteChunk(route))
    )
  } catch {
    // Left to the navigation, see above.
  }
}

/**
 * Download the code of the page the visit opened while the locale bundle
 * loads, instead of after the first render: the router itself asks for a
 * page's chunks only once the app has rendered and every guard of the page
 * has run. Same rules as prefetchRouteChunks (no guard, loader or request;
 * the router's own load reuses the downloads; never rejects). An old URL is
 * mapped to the page it now opens (`/console` -> `/dashboard`).
 *
 * A page the visitor will not see is skipped, as its code would only slow
 * down the page they end on: a console page when the server's session hint
 * is missing (that visitor is almost always sent to sign-in), and a page
 * behind a module switch (model square, rankings) when the last known status
 * says the module is off, or requires sign-in and the session hint is
 * missing. Without a known status (a first visit) the module's default
 * applies, open to everyone: waiting for /api/status would hold back the
 * page's code by a round trip on every site that keeps the default.
 */
export async function prefetchBootRouteChunks(
  router: AnyRouter
): Promise<void> {
  try {
    const href = router.latestLocation.href
    const target = resolveLegacyRoute(href) ?? href
    const routes = routesForHref(router, target)
    const signedIn = hasSessionHint()
    if (
      !signedIn &&
      routes.some((route) => route.id === CONSOLE_LAYOUT_ROUTE_ID)
    ) {
      return
    }
    const navModule = routes
      .map((route) => NAV_MODULE_PAGES[route.id])
      .find((name) => name !== undefined)
    if (navModule) {
      const access = getModuleAccess(navModule)
      if (!access.enabled || (access.requireAuth && !signedIn)) return
    }
    await prefetchRouteChunks(router, target)
  } catch {
    // Left to the navigation, see prefetchRouteChunks.
  }
}
