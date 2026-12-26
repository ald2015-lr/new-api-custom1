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
  AxiosError,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from 'axios'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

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
        fail: () =>
          reject(new AxiosError('Network Error', 'ERR_NETWORK', config)),
      })
    })
})

afterEach(() => {
  api.defaults.adapter = originalAdapter
  useAuthStore.getState().auth.reset('idle')
  vi.useRealTimers()
})

function signIn(id: number) {
  const bundle: AuthBundle = {
    access_token: `token-${id}`,
    token_type: 'Bearer',
    access_expires_at: 1_900_000_000,
    user: { id, username: `user-${id}`, role: 1 },
    session: {
      sid: `session-${id}`,
      current: true,
      login_method: 'password',
      ip: '192.0.2.1',
      user_agent: 'test',
      created_at: 1,
      last_active_at: 1,
      expires_at: 1_900_000_000,
    },
  }
  useAuthStore.getState().auth.setBundle(bundle)
}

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

it.each([
  ['signed out', () => useAuthStore.getState().auth.reset('complete')],
  ['changed', () => signIn(2)],
])('does not send a read again after its user %s', async (_, change) => {
  signIn(1)
  const read = api.get('/api/token/', { askAgainWhenSlow: true })
  const dropped = expect(read).rejects.toThrow('The signed-in account changed')
  await vi.advanceTimersByTimeAsync(0)
  change()
  await vi.advanceTimersByTimeAsync(10 * SLOW_READ_MS)
  expect(sent).toHaveLength(1)
  sent[0].answer('first')
  await dropped
})

it.each([
  ['before it is sent again', 0, 1],
  ['after it was sent again', SLOW_READ_MS, 2],
])('ends a read its caller gave up %s', async (_, wait, requests) => {
  const caller = new AbortController()
  const read = api.get('/api/token/', {
    askAgainWhenSlow: true,
    signal: caller.signal,
  })
  const ended = expect(read).rejects.toThrow('canceled')
  await vi.advanceTimersByTimeAsync(wait)
  expect(sent).toHaveLength(requests)

  caller.abort()
  for (const request of sent) {
    expect(request.config.signal?.aborted).toBe(true)
    request.fail()
  }

  await ended
  await vi.advanceTimersByTimeAsync(10 * SLOW_READ_MS)
  expect(sent).toHaveLength(requests)
})

it('sends a public read again when the session was restored meanwhile', async () => {
  const read = api.get('/api/status', { askAgainWhenSlow: true })
  await vi.advanceTimersByTimeAsync(0)
  signIn(1)
  await vi.advanceTimersByTimeAsync(SLOW_READ_MS)
  expect(sent).toHaveLength(2)
  sent[1].answer('second')
  await expect(read).resolves.toMatchObject({ data: 'second' })
})

it('shares the answer of a read only with one that asks for the same', async () => {
  const read = (...names: string[]) =>
    api.get('/api/option/model_pricing', {
      params: new URLSearchParams(names.map((name) => ['model', name])),
    })
  const reads = [read('a', 'b'), read('c'), read(), read('c')]
  await vi.advanceTimersByTimeAsync(0)
  expect(sent.map(({ config }) => String(config.params))).toEqual([
    'model=a&model=b',
    'model=c',
    '',
  ])

  for (const { config, answer } of sent) answer(String(config.params))
  const answers = await Promise.all(reads)
  expect(answers.map((answer) => answer.data)).toEqual([
    'model=a&model=b',
    'model=c',
    '',
    'model=c',
  ])
})

it.each([
  ['stored', () => sent[1].answer({ success: true })],
  ['failed', () => sent[1].fail()],
])(
  'reads again after a change is %s, although the same read is under way',
  async (_, settle) => {
    const before = api.get('/api/channel/')
    const change = api.put('/api/channel/', { id: 1 }).catch(() => null)
    await vi.advanceTimersByTimeAsync(0)
    settle()
    await change

    const after = api.get('/api/channel/')
    const joined = api.get('/api/channel/')
    await vi.advanceTimersByTimeAsync(0)
    expect(sent).toHaveLength(3)

    // The old answer comes late and must not end the sharing of the new read.
    sent[0].answer('before')
    await expect(before).resolves.toMatchObject({ data: 'before' })
    const joinedLater = api.get('/api/channel/')
    await vi.advanceTimersByTimeAsync(0)
    expect(sent).toHaveLength(3)
    sent[2].answer('after')
    for (const read of [after, joined, joinedLater]) {
      await expect(read).resolves.toMatchObject({ data: 'after' })
    }
  }
)
