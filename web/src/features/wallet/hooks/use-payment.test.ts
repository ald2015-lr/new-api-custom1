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
import { describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { PAYMENT_TYPES } from '../constants'
import type { AmountResponse } from '../types'
import { requestPaymentQuote, usePayment } from './use-payment'

const BONUS_PROMOTION = {
  activity_id: '3f2a9c1e7b6d4a10',
  activity_name: 'Double 12',
  offer_id: '8c1d2e3f4a5b6c7d',
  kind: 'bonus',
  rate: 0,
  bonus: 5,
  bonus_quota: 2500000,
  once_per_user: false,
  new_users_only: false,
  ends_at: 1765584000,
  regular_money: '50.00',
} as const

function answer(data: string, promotion?: typeof BONUS_PROMOTION) {
  return async (): Promise<AmountResponse> => ({
    message: 'success',
    data,
    ...(promotion ? { promotion } : {}),
  })
}

describe('payment amount routing', () => {
  test('uses the dedicated Waffo amount calculator', async () => {
    const calls: string[] = []
    const quote = await requestPaymentQuote(120, PAYMENT_TYPES.WAFFO, {
      regular: async () => {
        calls.push('regular')
        return { success: true, data: '1' }
      },
      stripe: async () => {
        calls.push('stripe')
        return { success: true, data: '2' }
      },
      waffo: async (request) => {
        calls.push(`waffo:${request.amount}`)
        return { success: true, data: '18.75' }
      },
      waffoPancake: async () => {
        calls.push('pancake')
        return { success: true, data: '4' }
      },
    })

    expect(quote).toEqual({ amount: 18.75, promotion: null })
    expect(calls).toEqual(['waffo:120'])
  })

  test('a quote with an applied activity offer carries that offer', async () => {
    const calculator = answer('50.00', BONUS_PROMOTION)
    const quote = await requestPaymentQuote(50, PAYMENT_TYPES.ALIPAY, {
      regular: calculator,
      stripe: calculator,
      waffo: calculator,
      waffoPancake: calculator,
    })

    expect(quote).toEqual({ amount: 50, promotion: BONUS_PROMOTION })
  })

  test('a refused quote is an error with the reason of the server', async () => {
    const refusal = {
      message: 'error',
      data: 'Payment amount is too low',
      message_key: 'Payment amount is too low',
    }
    const failed = async (): Promise<AmountResponse> => refusal
    const quote = requestPaymentQuote(1, PAYMENT_TYPES.ALIPAY, {
      regular: failed,
      stripe: failed,
      waffo: failed,
      waffoPancake: failed,
    })

    await expect(quote).rejects.toThrow('Payment amount is too low')
  })
})

describe('payment quote state', () => {
  test('an older quote answering after a newer one does not replace it', async () => {
    const pending = new Map<number, (data: AmountResponse) => void>()
    vi.spyOn(api, 'post').mockImplementation(
      (_url: string, body?: unknown) =>
        new Promise((resolve) => {
          const amount = (body as { amount: number }).amount
          pending.set(amount, (data) => resolve({ data }))
        })
    )
    const { result } = renderHook(() => usePayment())

    let first: Promise<number | null> = Promise.resolve(0)
    let second: Promise<number | null> = Promise.resolve(0)
    act(() => {
      first = result.current.calculatePaymentAmount(10, PAYMENT_TYPES.ALIPAY)
      second = result.current.calculatePaymentAmount(50, PAYMENT_TYPES.ALIPAY)
    })
    await waitFor(() => expect(pending.size).toBe(2))

    await act(async () => {
      pending.get(50)?.({
        message: 'success',
        data: '50.00',
        promotion: BONUS_PROMOTION,
      })
      await second
    })
    await act(async () => {
      pending.get(10)?.({ message: 'success', data: '10.00' })
      await first
    })

    expect(result.current.amount).toBe(50)
    expect(result.current.promotion).toEqual(BONUS_PROMOTION)
    expect(result.current.calculating).toBe(false)
  })
})

test.each(['success', 'failure'])(
  'ignores a late %s after a newer channel quote',
  async (outcome) => {
    let release!: () => void
    const pending = new Promise<void>((resolve) => {
      release = resolve
    })
    vi.spyOn(api, 'post')
      .mockImplementationOnce(async () => {
        await pending
        if (outcome === 'failure') throw new Error('earlier request failed')
        return { data: { success: true, data: '12.00' } }
      })
      .mockResolvedValueOnce({ data: { success: true, data: '1.50' } })
    const { result } = renderHook(usePayment)
    let first!: Promise<number | null>
    await act(async () => {
      first = result.current.calculatePaymentAmount(
        2500000,
        PAYMENT_TYPES.ALIPAY
      )
      await result.current.calculatePaymentAmount(
        750000,
        PAYMENT_TYPES.WAFFO_PANCAKE
      )
    })
    expect(result.current.amount).toBe(1.5)
    await act(async () => {
      release()
      await first
    })
    expect(result.current.amount).toBe(1.5)
    expect(result.current.calculating).toBe(false)
  }
)

test('clears the preview without requesting a quote below all channel minimums', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValueOnce({
    data: { success: true, data: '1.50' },
  })
  const { result } = renderHook(usePayment)
  await act(async () => {
    await result.current.calculatePaymentAmount(750000, PAYMENT_TYPES.ALIPAY)
  })
  expect(result.current.amount).toBe(1.5)
  await act(async () => {
    await result.current.calculatePaymentAmount(1, undefined)
  })
  expect(result.current.amount).toBe(0)
  expect(post).toHaveBeenCalledTimes(1)
})
