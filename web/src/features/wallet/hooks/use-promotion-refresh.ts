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
import { focusManager } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'

import type { TopupPromotionActivity } from '../types'

/** setTimeout keeps delays up to 2^31 − 1 ms (about 24.8 days). */
const MAX_TIMER_DELAY_MS = 2 ** 31 - 1

/** After an end, so the server no longer counts the activity as running. */
const END_MARGIN_MS = 1000

type PromotionRefreshCallbacks = {
  /** Reads the top-up info again without a loading state */
  refresh: () => Promise<unknown>
  /** Runs after each refresh, e.g. to quote the amount in the field again */
  onRefreshed: () => void
}

/**
 * Keeps the price and the promotions on the wallet current. The price can
 * change while the page is open, a payment finished in its own tab can use up
 * a once-per-user offer or end the user's new-user standing, and an activity
 * can end, so the info is read again when the page is shown or focused again
 * and once the earliest listed activity has ended. `promotions` is null until
 * the info was read for the first time. One refresh runs at a time; the latest
 * callbacks are used, so `onRefreshed` sees the amount in the field now.
 */
export function usePromotionRefresh(
  promotions: readonly TopupPromotionActivity[] | null,
  callbacks: PromotionRefreshCallbacks
): void {
  const callbacksRef = useRef(callbacks)
  const runningRef = useRef(false)
  const mountedRef = useRef(false)
  useEffect(() => {
    callbacksRef.current = callbacks
  })
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    if (!promotions) return

    // The refresh itself replaces the promotions and so this effect; the
    // running flag and the follow-up outlive it.
    const run = async () => {
      if (runningRef.current) return
      runningRef.current = true
      try {
        await callbacksRef.current.refresh()
      } catch {
        // Nothing to report: the info on screen stays, the next focus asks again.
      } finally {
        runningRef.current = false
      }
      if (mountedRef.current) callbacksRef.current.onRefreshed()
    }
    const runOnShow = (focused: boolean) => {
      if (focused) void run()
    }
    const runOnFocus = () => void run()

    const unsubscribeVisibility = focusManager.subscribe(runOnShow)
    window.addEventListener('focus', runOnFocus)

    const now = Date.now()
    const upcomingEnds = promotions
      .map((promotion) => promotion.ends_at * 1000)
      .filter((end) => end > now)
    const delay =
      upcomingEnds.length > 0
        ? Math.min(...upcomingEnds) - now + END_MARGIN_MS
        : Number.POSITIVE_INFINITY
    // A later end is reached through a focus or a reload: a longer delay
    // would overflow and fire at once, again on every refresh.
    const timer =
      delay <= MAX_TIMER_DELAY_MS ? window.setTimeout(runOnFocus, delay) : null

    return () => {
      unsubscribeVisibility()
      window.removeEventListener('focus', runOnFocus)
      if (timer !== null) window.clearTimeout(timer)
    }
  }, [promotions])
}
