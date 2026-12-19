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
import axios, {
  AxiosError,
  type AxiosAdapter,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from 'axios'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { getUserProfile } from '@/features/profile/api'
import { api, getSelf } from '@/lib/api'
import { refreshAuthentication } from '@/lib/auth-session'
import {
  AUTH_RESPONSE_USER_MISMATCH,
  reportResponseUserMismatch,
  subscribeResponseUserMismatch,
} from '@/lib/response-identity'
import { isRetryableQueryError } from '@/lib/server-error-message'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

// http-client asks auth-session for a new session after a 401; these tests
// decide what that refresh answers.
vi.mock('@/lib/auth-session', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/auth-session')>()
  return {
    ...actual,
    refreshAuthentication: vi.fn(actual.refreshAuthentication),
  }
})

function bundleFor(id: number): AuthBundle {
  return {
    access_token: `token-${id}`,
    token_type: 'Bearer',
    access_expires_at: Math.floor(Date.now() / 1000) + 600,
    user: { id, username: `user-${id}`, role: 1 },
    session: {
      sid: `session-${id}`,
      current: true,
      login_method: 'password',
      ip: '127.0.0.1',
      user_agent: 'test',
      created_at: 1,
      last_active_at: 1,
      expires_at: 1_900_000_000,
    },
  }
}

function reply(
  config: InternalAxiosRequestConfig,
  data: unknown,
  headers: Record<string, string> = {}
): AxiosResponse {
  return { data, status: 200, statusText: 'OK', headers, config }
}

function unauthorized(config: InternalAxiosRequestConfig): never {
  throw new AxiosError(
    'Request failed with status code 401',
    'ERR_BAD_REQUEST',
    config,
    undefined,
    {
      data: { success: false, message: 'unauthorized' },
      status: 401,
      statusText: 'Unauthorized',
      headers: {},
      config,
    }
  )
}

const originalAdapter = api.defaults.adapter

beforeEach(() => {
  useAuthStore.getState().auth.setBundle(bundleFor(1))
})

afterEach(() => {
  api.defaults.adapter = originalAdapter
  useAuthStore.getState().auth.reset('idle')
  vi.unstubAllGlobals()
})

describe('responses that name the user they were answered for', () => {
  test('a response echoing another user id is retried once with a cache-buster and the matching retry is returned', async () => {
    const adapter = vi
      .fn<AxiosAdapter>()
      .mockImplementationOnce(async (config) =>
        reply(
          config,
          { success: true, data: { owner: 2 } },
          { 'x-auth-user-id': '2' }
        )
      )
      .mockImplementationOnce(async (config) =>
        reply(
          config,
          { success: true, data: { owner: 1 } },
          { 'x-auth-user-id': '1' }
        )
      )
    api.defaults.adapter = adapter

    const response = await api.get('/api/token/', { params: { p: 1 } })

    expect(response.data).toEqual({ success: true, data: { owner: 1 } })
    expect(adapter).toHaveBeenCalledTimes(2)
    const [first] = adapter.mock.calls[0]
    const [retry] = adapter.mock.calls[1]
    expect(first.params).toEqual({ p: 1 })
    expect(retry.params).toEqual({ p: 1, _nc: expect.any(String) })
    expect(retry.headers.get('Authorization')).toBe('Bearer token-1')
  })

  test('a cache-busting retry keeps repeated query parameters', async () => {
    const adapter = vi
      .fn<AxiosAdapter>()
      .mockImplementationOnce(async (config) =>
        reply(config, { success: true }, { 'x-auth-user-id': '2' })
      )
      .mockImplementationOnce(async (config) =>
        reply(config, { success: true }, { 'x-auth-user-id': '1' })
      )
    api.defaults.adapter = adapter
    const params = new URLSearchParams([
      ['model', 'a'],
      ['model', 'b'],
    ])

    await api.get('/api/option/model_pricing', { params })

    const [retry] = adapter.mock.calls[1]
    expect(retry.params.getAll('model')).toEqual(['a', 'b'])
    expect(retry.params.get('_nc')).toEqual(expect.any(String))
  })

  test('a response that still names another user after the retry rejects without its data and notifies the mismatch listeners', async () => {
    const adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(
        config,
        { success: true, data: { username: 'someone-else' } },
        { 'x-auth-user-id': '2' }
      )
    )
    api.defaults.adapter = adapter
    const listener = vi.fn()
    const unsubscribe = subscribeResponseUserMismatch(listener)

    try {
      const error: unknown = await api.get('/api/user/self').catch((e) => e)

      expect(error).toMatchObject({ code: AUTH_RESPONSE_USER_MISMATCH })
      expect(error).not.toHaveProperty('response')
      expect(error).not.toHaveProperty('data')
      expect((error as Error).cause).toBeUndefined()
      expect(JSON.stringify(error)).not.toContain('someone-else')
      expect(listener).toHaveBeenCalledTimes(1)
      expect(adapter).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribe()
    }
  })

  test('a response echoing the signed-in user passes through unchanged', async () => {
    const adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(config, { success: true }, { 'x-auth-user-id': '1' })
    )
    api.defaults.adapter = adapter

    const response = await api.get('/api/token/')

    expect(response.data).toEqual({ success: true })
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(adapter.mock.calls[0][0].params).toBeUndefined()
  })

  test('a response without the header is accepted', async () => {
    const adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(config, { success: true })
    )
    api.defaults.adapter = adapter

    await expect(api.get('/api/status')).resolves.toMatchObject({
      data: { success: true },
    })
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  test('a write whose response names another user is rejected without being sent again', async () => {
    const adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(config, { success: true }, { 'x-auth-user-id': '2' })
    )
    api.defaults.adapter = adapter

    await expect(
      api.put('/api/user/setting', { notify_type: 'email' })
    ).rejects.toMatchObject({ code: AUTH_RESPONSE_USER_MISMATCH })
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  test.each(['01', '1, 2', '-1', '1.0'])(
    'a malformed X-Auth-User-Id %j is treated as another user',
    async (value) => {
      const adapter = vi.fn<AxiosAdapter>(async (config) =>
        reply(config, { success: true }, { 'x-auth-user-id': value })
      )
      api.defaults.adapter = adapter

      await expect(api.get('/api/token/')).rejects.toMatchObject({
        code: AUTH_RESPONSE_USER_MISMATCH,
      })
      expect(adapter).toHaveBeenCalledTimes(2)
    }
  )

  test('an anonymous read whose response names a user is retried once, still anonymous, and the clean retry is returned', async () => {
    // Only a cache can answer a request without credentials with a user id.
    useAuthStore.getState().auth.reset('complete')
    const adapter = vi
      .fn<AxiosAdapter>()
      .mockImplementationOnce(async (config) =>
        reply(
          config,
          { success: true, data: { usable_group: { vip: 'VIP' } } },
          { 'x-auth-user-id': '42' }
        )
      )
      .mockImplementationOnce(async (config) =>
        reply(config, { success: true, data: { usable_group: {} } })
      )
    api.defaults.adapter = adapter

    const response = await api.get('/api/pricing')

    expect(response.data).toEqual({ success: true, data: { usable_group: {} } })
    expect(adapter).toHaveBeenCalledTimes(2)
    const [retry] = adapter.mock.calls[1]
    expect(retry.params).toEqual({ _nc: expect.any(String) })
    expect(retry.headers.get('Authorization')).toBeFalsy()
  })

  test('an anonymous read that still names a user after the retry is rejected without its data', async () => {
    useAuthStore.getState().auth.reset('complete')
    const adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(
        config,
        { success: true, data: { usable_group: { vip: 'VIP' } } },
        { 'x-auth-user-id': '42' }
      )
    )
    api.defaults.adapter = adapter
    const listener = vi.fn()
    const unsubscribe = subscribeResponseUserMismatch(listener)

    try {
      const error: unknown = await api.get('/api/pricing').catch((e) => e)

      expect(error).toMatchObject({ code: AUTH_RESPONSE_USER_MISMATCH })
      expect(JSON.stringify(error)).not.toContain('VIP')
      expect(adapter).toHaveBeenCalledTimes(2)
      expect(listener).toHaveBeenCalledTimes(1)
    } finally {
      unsubscribe()
    }
  })

  test('an anonymous request whose error response names a user is rejected as a mismatch', async () => {
    useAuthStore.getState().auth.reset('complete')
    api.defaults.adapter = vi.fn<AxiosAdapter>(async (config) => {
      throw new AxiosError(
        'Request failed with status code 403',
        'ERR_BAD_REQUEST',
        config,
        undefined,
        {
          data: { success: false, message: 'group 42 only' },
          status: 403,
          statusText: 'Forbidden',
          headers: { 'x-auth-user-id': '42' },
          config,
        }
      )
    })

    await expect(api.get('/api/pricing')).rejects.toMatchObject({
      code: AUTH_RESPONSE_USER_MISMATCH,
    })
  })

  test('getSelf and getUserProfile reject a body whose id is not the signed-in user', async () => {
    api.defaults.adapter = vi.fn<AxiosAdapter>(async (config) =>
      reply(config, { success: true, data: { id: 2, username: 'user-2' } })
    )
    const listener = vi.fn()
    const unsubscribe = subscribeResponseUserMismatch(listener)

    try {
      await expect(getSelf()).rejects.toMatchObject({
        code: AUTH_RESPONSE_USER_MISMATCH,
      })
      await expect(getUserProfile()).rejects.toMatchObject({
        code: AUTH_RESPONSE_USER_MISMATCH,
      })
      expect(listener).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribe()
    }
  })

  test('a mismatch error is never retried by React Query', () => {
    const error = reportResponseUserMismatch()

    expect(isRetryableQueryError(error, 0)).toBe(false)
    expect(
      isRetryableQueryError(new Error('wrapped', { cause: error }), 0)
    ).toBe(false)
  })
})

describe('requests after the signed-in account changed', () => {
  test('a 401 is not replayed when the refreshed session belongs to another user', async () => {
    vi.mocked(refreshAuthentication).mockImplementationOnce(async () => {
      useAuthStore.getState().auth.setBundle(bundleFor(2))
      return { kind: 'authenticated', bundle: bundleFor(2) }
    })
    const adapter = vi.fn<AxiosAdapter>(async (config) => unauthorized(config))
    api.defaults.adapter = adapter

    const error: unknown = await api
      .put('/api/user/setting', { notify_type: 'email' })
      .catch((e) => e)

    expect(axios.isCancel(error)).toBe(true)
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  test('a 401 on an account-change mismatch is not replayed and shows no session-expired toast', async () => {
    const replace = vi.fn()
    vi.stubGlobal('location', {
      ...window.location,
      pathname: '/dashboard',
      replace,
    })
    const toastError = vi.spyOn(toast, 'error')
    vi.mocked(refreshAuthentication).mockResolvedValueOnce({
      kind: 'out_of_sync',
      code: 'AUTH_SESSION_MISMATCH',
    })
    const adapter = vi.fn<AxiosAdapter>(async (config) => unauthorized(config))
    api.defaults.adapter = adapter

    const error: unknown = await api.get('/api/token/').catch((e) => e)

    expect(axios.isCancel(error)).toBe(true)
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(replace).not.toHaveBeenCalled()
    expect(toastError).not.toHaveBeenCalled()
  })

  test('a response for a user who is no longer signed in is dropped silently', async () => {
    api.defaults.adapter = vi.fn<AxiosAdapter>(async (config) => {
      useAuthStore.getState().auth.setBundle(bundleFor(2))
      return reply(config, { success: true, data: { owner: 1 } })
    })

    const error: unknown = await api.get('/api/token/').catch((e) => e)

    expect(axios.isCancel(error)).toBe(true)
  })
})
