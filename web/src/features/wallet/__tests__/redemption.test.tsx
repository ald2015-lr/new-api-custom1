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
import { act, renderHook } from '@testing-library/react'
import { AxiosError, type AxiosResponse } from 'axios'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { useRedemption } from '../hooks/use-redemption'

const added = { data: { success: true, data: 500000 } }
const addedBefore = {
  data: { success: true, data: 0, already_redeemed: 500000 },
}
const refused = {
  data: {
    success: false,
    message: 'Redemption failed, please try again later',
  },
}

function answer(status: number) {
  return new AxiosError('failed', 'ERR_BAD_RESPONSE', undefined, undefined, {
    status,
    data: '',
  } as AxiosResponse)
}

/** Redeems a code; `answers` are what the server's answers become. */
async function redeem(...answers: unknown[]) {
  const post = vi.spyOn(api, 'post')
  for (const item of answers) {
    if (item instanceof Error) post.mockRejectedValueOnce(item)
    else post.mockResolvedValueOnce(item)
  }
  const success = vi.spyOn(toast, 'success')
  const error = vi.spyOn(toast, 'error')
  const { result } = renderHook(() => useRedemption())
  let redeemed: boolean | undefined
  await act(async () => {
    const pending = result.current.redeemCode(' synthetic-code\n')
    await vi.runAllTimersAsync()
    redeemed = await pending
  })
  expect(post.mock.calls).toEqual(
    answers.map(() => ['/api/user/topup', { key: 'synthetic-code' }])
  )
  return { redeemed, success, error }
}

describe('redeeming a code', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('says what was added', async () => {
    const shown = await redeem(added)

    expect(shown.redeemed).toBe(true)
    expect(shown.success.mock.calls).toEqual([
      ['Redemption successful! Added: $1'],
    ])
    expect(shown.error).not.toHaveBeenCalled()
  })

  it.each([
    ['the connection breaks', new AxiosError('Network Error', 'ERR_NETWORK')],
    ['a proxy gives up', answer(504)],
  ])(
    'asks again when %s and says that the code is in the balance',
    async (_name, lost) => {
      const shown = await redeem(lost, addedBefore)

      expect(shown.redeemed).toBe(true)
      expect(shown.success.mock.calls).toEqual([
        ['You have already redeemed this code: $1 is in your balance'],
      ])
      expect(shown.error).not.toHaveBeenCalled()
    }
  )

  it.each([
    ['the server refuses the code', refused],
    ['the server refuses the request', answer(429)],
  ])(
    'shows one failure and does not ask again when %s',
    async (_name, item) => {
      const shown = await redeem(item)

      expect(shown.redeemed).toBe(false)
      expect(shown.error).toHaveBeenCalledTimes(1)
      expect(shown.success).not.toHaveBeenCalled()
    }
  )
})
