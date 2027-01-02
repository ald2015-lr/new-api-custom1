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
import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { getTopupInfo } from '../api'
import { usePromotionRefresh } from '../hooks/use-promotion-refresh'
import { useTopupInfo } from '../hooks/use-topup-info'
import type { TopupInfoResponse, TopupPromotionActivity } from '../types'

vi.mock('../api', () => ({ getTopupInfo: vi.fn() }))

const handleServerError = vi.hoisted(() => vi.fn())
vi.mock('@/lib/handle-server-error', () => ({ handleServerError }))

function promotion(endsAt: number): TopupPromotionActivity {
  return {
    id: `p${endsAt}`,
    name: 'Double 12',
    enabled: true,
    starts_at: 0,
    ends_at: endsAt,
    offers: [
      {
        id: 'o1',
        kind: 'discount',
        min_amount: 10,
        max_amount: 0,
        rate: 0.8,
        bonus: 0,
        once_per_user: false,
        new_users_only: true,
        user_status: 'available',
      },
    ],
  }
}

/** A tab the user left (for the payment tab) and came back to. */
function returnToPage() {
  for (const state of ['hidden', 'visible'] as const) {
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => state,
    })
    document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))
  }
}

function deferred() {
  let resolve: () => void = () => undefined
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

afterEach(() => {
  // Back to the document's own visibilityState getter.
  Reflect.deleteProperty(document, 'visibilityState')
  vi.useRealTimers()
})

describe('promotion refresh on the wallet', () => {
  it('reads the offers and quotes again when the user comes back to the page', async () => {
    const refresh = vi.fn().mockResolvedValue(undefined)
    const onRefreshed = vi.fn()
    renderHook(() =>
      usePromotionRefresh([promotion(0)], { refresh, onRefreshed })
    )

    act(returnToPage)

    await waitFor(() => expect(onRefreshed).toHaveBeenCalledTimes(1))
    expect(refresh).toHaveBeenCalledTimes(1)
  })

  it('reads once when the page is shown and focused together', async () => {
    const pending = deferred()
    const refresh = vi.fn().mockReturnValue(pending.promise)
    const onRefreshed = vi.fn()
    renderHook(() =>
      usePromotionRefresh([promotion(0)], { refresh, onRefreshed })
    )

    act(() => {
      returnToPage()
      window.dispatchEvent(new Event('focus'))
    })
    await act(async () => pending.resolve())

    expect(refresh).toHaveBeenCalledTimes(1)
    expect(onRefreshed).toHaveBeenCalledTimes(1)
  })

  it('quotes the amount in the field when the read finishes, not the one it started with', async () => {
    const pending = deferred()
    const quoted: number[] = []
    const { rerender } = renderHook(
      (props: { amount: number }) =>
        usePromotionRefresh([promotion(0)], {
          refresh: () => pending.promise,
          onRefreshed: () => quoted.push(props.amount),
        }),
      { initialProps: { amount: 10 } }
    )

    act(returnToPage)
    rerender({ amount: 50 })
    await act(async () => pending.resolve())

    expect(quoted).toEqual([50])
  })

  it('reads the price again when no promotion is listed', async () => {
    const refresh = vi.fn().mockResolvedValue(undefined)
    const onRefreshed = vi.fn()
    renderHook(() => usePromotionRefresh([], { refresh, onRefreshed }))

    act(returnToPage)

    await waitFor(() => expect(onRefreshed).toHaveBeenCalledTimes(1))
    expect(refresh).toHaveBeenCalledTimes(1)
  })

  it('does not read again before the info was read for the first time', () => {
    const refresh = vi.fn().mockResolvedValue(undefined)
    renderHook(() =>
      usePromotionRefresh(null, { refresh, onRefreshed: vi.fn() })
    )

    act(() => {
      returnToPage()
      window.dispatchEvent(new Event('focus'))
    })

    expect(refresh).not.toHaveBeenCalled()
  })

  it('reads again once the earliest listed promotion has ended', async () => {
    vi.useFakeTimers({ now: 1_000_000_000 })
    const now = 1_000_000
    const refresh = vi.fn().mockResolvedValue(undefined)
    const onRefreshed = vi.fn()
    renderHook(() =>
      usePromotionRefresh([promotion(now + 3600), promotion(now + 60)], {
        refresh,
        onRefreshed,
      })
    )

    await act(async () => vi.advanceTimersByTimeAsync(59_000))
    expect(refresh).not.toHaveBeenCalled()

    await act(async () => vi.advanceTimersByTimeAsync(2_000))
    expect(refresh).toHaveBeenCalledTimes(1)
    expect(onRefreshed).toHaveBeenCalledTimes(1)
  })

  it('does not read at once for an end too far away for a timer', async () => {
    vi.useFakeTimers({ now: 1_000_000_000 })
    const refresh = vi.fn().mockResolvedValue(undefined)
    renderHook(() =>
      usePromotionRefresh([promotion(4_102_444_800)], {
        refresh,
        onRefreshed: vi.fn(),
      })
    )

    await act(async () => vi.advanceTimersByTimeAsync(10))

    expect(refresh).not.toHaveBeenCalled()
  })
})

describe('quiet top-up info refresh', () => {
  function topupInfoResponse(
    userStatus: 'available' | 'not_new'
  ): TopupInfoResponse {
    const listed = promotion(0)
    return {
      success: true,
      message: '',
      data: {
        enable_online_topup: true,
        enable_stripe_topup: false,
        pay_methods: [],
        min_topup: 1,
        stripe_min_topup: 1,
        amount_options: [10],
        discount: {},
        promotions: [
          {
            ...listed,
            offers: [{ ...listed.offers[0], user_status: userStatus }],
          },
        ],
      },
    } as unknown as TopupInfoResponse
  }

  it('keeps the page without a loading state and replaces the offers', async () => {
    vi.mocked(getTopupInfo).mockResolvedValueOnce(
      topupInfoResponse('available')
    )
    const { result } = renderHook(() => useTopupInfo())
    await waitFor(() => expect(result.current.loading).toBe(false))

    const pending = deferred()
    vi.mocked(getTopupInfo).mockReturnValueOnce(
      pending.promise.then(() => topupInfoResponse('not_new'))
    )
    let refreshed: Promise<unknown> = Promise.resolve()
    act(() => {
      refreshed = result.current.refresh()
    })

    expect(result.current.loading).toBe(false)
    await act(async () => {
      pending.resolve()
      await refreshed
    })
    expect(
      result.current.topupInfo?.promotions?.[0].offers[0].user_status
    ).toBe('not_new')
  })

  it('keeps the info shown and reports nothing when the read fails', async () => {
    vi.mocked(getTopupInfo).mockResolvedValueOnce(
      topupInfoResponse('available')
    )
    const { result } = renderHook(() => useTopupInfo())
    await waitFor(() => expect(result.current.loading).toBe(false))
    vi.mocked(getTopupInfo).mockRejectedValueOnce(new Error('offline'))

    await act(async () => {
      await result.current.refresh()
    })

    expect(handleServerError).not.toHaveBeenCalled()
    expect(result.current.topupInfo?.promotions).toHaveLength(1)
  })
})
