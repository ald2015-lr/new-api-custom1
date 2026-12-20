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
import { getHomePageContent } from '../api'
import type { HomePageContentResponse } from '../types'

let prefetched: Promise<HomePageContentResponse> | null = null

/**
 * Start the home page content request ahead of the page: the `/` route's
 * loader calls this while the page's code is still downloading, and
 * useHomePageContent takes the request instead of sending its own. A newer
 * call replaces a request nobody took.
 */
export function prefetchHomePageContent(): void {
  const request = getHomePageContent()
  // The hook reports a failure; one nobody takes is not an unhandled rejection.
  request.catch(() => undefined)
  prefetched = request
}

/**
 * The request prefetchHomePageContent started, handed out once; `null` when
 * there is none, and the caller then sends its own.
 */
export function takePrefetchedHomePageContent(): Promise<HomePageContentResponse> | null {
  const request = prefetched
  prefetched = null
  return request
}
