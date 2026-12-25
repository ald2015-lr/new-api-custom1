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
import { useQuery } from '@tanstack/react-query'

import { getPerfMetricsSummary } from '@/features/performance-metrics/api'
import { requireServerSuccess } from '@/lib/server-error-message'

/**
 * Hours asked of the model square's summary. The server summarizes the
 * status window whatever is asked; older nodes of a rolling update read
 * these hours.
 */
const PERF_SUMMARY_HOURS = 6

/** The status bars follow new traffic and probes while the page is open. */
const PERF_SUMMARY_REFRESH_MS = 60 * 1000

/** While there is nothing to show, as when the server restarts. */
const PERF_SUMMARY_FIRST_RETRY_MS = 10 * 1000

/**
 * How long the summary stays in memory after the square is left: coming
 * back shows the last strips at once and refreshes them in place.
 */
const PERF_SUMMARY_GC_MS = 30 * 60 * 1000

/**
 * The model square's performance summary: every model over the status
 * window in one request, shared by every page, sort, filter and family view,
 * so it is asked when the square mounts, together with the prices.
 */
export function useModelSquarePerfSummary(enabled: boolean) {
  return useQuery({
    queryKey: ['perf-metrics-summary', PERF_SUMMARY_HOURS],
    queryFn: async () =>
      requireServerSuccess(await getPerfMetricsSummary(PERF_SUMMARY_HOURS)),
    enabled,
    staleTime: PERF_SUMMARY_REFRESH_MS,
    refetchInterval: (query) =>
      query.state.data ? PERF_SUMMARY_REFRESH_MS : PERF_SUMMARY_FIRST_RETRY_MS,
    // A hidden tab does not refresh; coming back to it must not show old bars
    // for up to another minute.
    refetchOnWindowFocus: true,
    gcTime: PERF_SUMMARY_GC_MS,
    retry: false,
    // A background refresh that fails keeps the bars it had, and badges
    // without data show "—"; a toast every minute would only be noise.
    meta: { errorPage: false, errorToast: false },
  })
}
