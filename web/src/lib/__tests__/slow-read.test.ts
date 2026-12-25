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
import type { AxiosResponse, InternalAxiosRequestConfig } from 'axios'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api, SLOW_READ_MS } from '../http-client'

const originalAdapter = api.defaults.adapter

type Sent = {
  config: InternalAxiosRequestConfig
  answer: (data: unknown) => void
  fail: () => void
}
/** Every request sent, answered by the test. */
let sent: Sent[]

beforeEach(() => {
  vi.useFakeTimers()
  sent = []
  api.defaults.adapter = (config) =>
    new Promise<AxiosResponse>((resolve, reject) => {
      sent.push({
        config,
        answer: (data) =>
          resolve({ data, status: 200, statusText: 'OK', headers: {}, config }),
        fail: () => reject(new Error('Network Error')),
      })
    })
})

afterEach(() => {
  api.defaults.adapter = originalAdapter
  vi.useRealTimers()
})

it('sends a read that has no answer once more and takes the second answer', async () => {
  const read = api.get('/api/token/', { askAgainWhenSlow: true })
  await vi.advanceTimersByTimeAsync(SLOW_READ_MS - 1)
  expect(sent).toHaveLength(1)
  await vi.advanceTimersByTimeAsync(1)
  expect(sent).toHaveLength(2)

  sent[1].answer('second')

  await expect(read).resolves.toMatchObject({ data: 'second' })
  expect(sent[0].config.signal?.aborted).toBe(true)
  await vi.advanceTimersByTimeAsync(10 * SLOW_READ_MS)
  expect(sent).toHaveLength(2)
})

it('sends a read answered in time only once', async () => {
  const read = api.get('/api/token/', { askAgainWhenSlow: true })
  await vi.advanceTimersByTimeAsync(0)
  sent[0].answer('first')
  await expect(read).resolves.toMatchObject({ data: 'first' })
  await vi.advanceTimersByTimeAsync(10 * SLOW_READ_MS)
  expect(sent).toHaveLength(1)
})

it('reports a failure at once when it comes before the read was sent again', async () => {
  const read = api.get('/api/token/', { askAgainWhenSlow: true })
  const failure = expect(read).rejects.toThrow('Network Error')
  await vi.advanceTimersByTimeAsync(0)
  sent[0].fail()
  await failure
  await vi.advanceTimersByTimeAsync(10 * SLOW_READ_MS)
  expect(sent).toHaveLength(1)
})

it('waits for the other request when one of the two fails', async () => {
  const read = api.get('/api/token/', { askAgainWhenSlow: true })
  await vi.advanceTimersByTimeAsync(SLOW_READ_MS)
  sent[1].fail()
  await vi.advanceTimersByTimeAsync(0)
  sent[0].answer('first')
  await expect(read).resolves.toMatchObject({ data: 'first' })
})

it('sends a request that does not ask for it only once, however slow', async () => {
  const read = api.get('/api/channel/test/1')
  await vi.advanceTimersByTimeAsync(60 * SLOW_READ_MS)
  expect(sent).toHaveLength(1)
  sent[0].answer('first')
  await expect(read).resolves.toMatchObject({ data: 'first' })
})
