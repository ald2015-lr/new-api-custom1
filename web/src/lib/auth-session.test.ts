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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import {
  AxiosError,
  isCancel,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from 'axios'
import { createElement, type ComponentType } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { useAuthStore, type AuthBundle } from '../stores/auth-store'
import {
  applyAuthBundle,
  applyAuthRotation,
  bootstrapAuthentication,
  checkSessionAfterResume,
  clearAuthenticatedClientState,
  clearAuthentication,
  createRefreshRunner,
  isAuthBundle,
  resolveAuthentication,
  retryAuthentication,
  subscribeUserScopedCacheReset,
  type AuthRefreshRuntime,
} from './auth-session'
import {
  subscribeAuthSessionEvents,
  writeAuthUserMarker,
} from './auth-session-sync'

type RefreshReply = (
  config: InternalAxiosRequestConfig
) => Promise<AxiosResponse>

// The refresh client is private to auth-session; route every axios client of
// this file through a stub so tests can answer (and count) refresh requests.
const refreshTransport = vi.hoisted(() => ({
  reply: undefined as RefreshReply | undefined,
}))

vi.mock('axios', async (importOriginal) => {
  const actual = await importOriginal<typeof import('axios')>()
  actual.default.defaults.adapter = (config) => {
    if (!refreshTransport.reply) {
      return Promise.reject(new Error(`Unexpected request to ${config.url}`))
    }
    return refreshTransport.reply(config)
  }
  return actual
})

// The root component renders outside a router here: navigation is recorded,
// the routed page, the progress bar and the notice popup gate (it reads the
// route and loads the status) are left out, and the site configuration is
// not loaded.
const rootRouter = vi.hoisted(() => ({ navigate: vi.fn() }))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => rootRouter.navigate,
  Outlet: () => null,
}))

vi.mock('@/components/navigation-progress', () => ({
  NavigationProgress: () => null,
}))

vi.mock('@/hooks/use-system-config', () => ({
  useSystemConfig: () => undefined,
}))

vi.mock('@/features/notice-popup/components/notice-popup-gate', () => ({
  NoticePopupGate: () => null,
}))

const bundle: AuthBundle = {
  access_token: 'access-token',
  token_type: 'Bearer',
  access_expires_at: Math.floor(Date.now() / 1000) + 600,
  user: {
    id: 42,
    username: 'test-user',
    role: 1,
  },
  session: {
    sid: 'session-a',
    current: true,
    login_method: 'password',
    ip: '127.0.0.1',
    user_agent: 'test',
    created_at: 100,
    last_active_at: 100,
    expires_at: 1000,
  },
}

// The account the browser's Refresh Cookie belongs to after another tab
// signed in.
const otherAccountBundle: AuthBundle = {
  ...bundle,
  access_token: 'other-access-token',
  user: { id: 43, username: 'other-user', role: 1 },
  session: { ...bundle.session, sid: 'session-b' },
}

afterEach(() => {
  useAuthStore.getState().auth.reset('idle')
})

describe('authentication session coordination', () => {
  test('bootstrap distinguishes a completed anonymous check from an active session', async () => {
    useAuthStore.getState().auth.reset('complete')
    expect(await bootstrapAuthentication()).toEqual({ kind: 'anonymous' })

    useAuthStore.getState().auth.setBundle(bundle)
    expect(await bootstrapAuthentication()).toEqual({
      kind: 'authenticated',
      bundle,
    })
  })

  test('a session mismatch signs this tab out without adopting the cookie session', async () => {
    const requestedSIDs: Array<string | undefined> = []
    const clears: Array<[boolean, string | undefined]> = []
    const acceptBundle = vi.fn()
    const onSessionMismatch = vi.fn()
    const runtime: AuthRefreshRuntime = {
      request: async (sid) => {
        requestedSIDs.push(sid)
        if (requestedSIDs.length === 1) {
          return {
            status: 409,
            data: { code: 'AUTH_SESSION_MISMATCH' },
          }
        }
        return { status: 200, data: { success: true, data: bundle } }
      },
      getExpectedSID: () => bundle.session.sid,
      parseBundle: (value) => (isAuthBundle(value) ? value : null),
      acceptBundle,
      clear: (synchronizeTabs, bootstrapState) => {
        clears.push([synchronizeTabs, bootstrapState])
      },
      onSessionMismatch,
      markTransient: () => undefined,
      wait: async () => undefined,
    }

    const outcome = await createRefreshRunner(runtime)()

    expect(outcome).toEqual({
      kind: 'out_of_sync',
      code: 'AUTH_SESSION_MISMATCH',
    })
    expect(requestedSIDs).toEqual([bundle.session.sid])
    expect(clears).toEqual([[false, undefined]])
    expect(acceptBundle).not.toHaveBeenCalled()
    expect(onSessionMismatch).toHaveBeenCalledTimes(1)
  })

  test('a refresh bundle for another user on the same session is rejected', async () => {
    useAuthStore.getState().auth.setBundle(bundle)
    const otherUser: AuthBundle = {
      ...bundle,
      access_token: 'other-user-token',
      user: { id: 43, username: 'other-user', role: 1 },
    }

    expect(applyAuthBundle(otherUser, false)).toBe(false)
    expect(useAuthStore.getState().auth.user).toBe(null)
    expect(useAuthStore.getState().auth.accessToken).toBe(null)

    const onSessionMismatch = vi.fn()
    const runtime: AuthRefreshRuntime = {
      request: async () => ({
        status: 200,
        data: { success: true, data: otherUser },
      }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: (value) => (isAuthBundle(value) ? value : null),
      acceptBundle: () => false,
      clear: () => undefined,
      onSessionMismatch,
      markTransient: () => undefined,
      wait: async () => undefined,
    }
    expect(await createRefreshRunner(runtime)()).toEqual({
      kind: 'out_of_sync',
      code: 'AUTH_BUNDLE_USER_MISMATCH',
    })
    expect(onSessionMismatch).toHaveBeenCalledTimes(1)
  })

  test('a different user id clears the user-scoped query cache', () => {
    const queryClient = new QueryClient()
    const clear = vi.spyOn(queryClient, 'clear')
    useAuthStore.getState().auth.setBundle(bundle)
    const unsubscribe = subscribeUserScopedCacheReset(queryClient)
    try {
      useAuthStore
        .getState()
        .auth.setBundle({ ...bundle, access_token: 'rotated-token' })
      expect(clear).not.toHaveBeenCalled()

      useAuthStore.getState().auth.setBundle({
        ...bundle,
        user: { id: 43, username: 'other-user', role: 1 },
      })
      expect(clear).toHaveBeenCalledTimes(1)

      useAuthStore.getState().auth.setBundle({
        ...bundle,
        user: { id: 43, username: 'other-user', role: 1 },
        session: { ...bundle.session, sid: 'session-b' },
      })
      expect(clear).toHaveBeenCalledTimes(2)
    } finally {
      unsubscribe()
    }
  })

  test('cross-tab auth events are delivered whatever their age', () => {
    vi.stubGlobal('BroadcastChannel', undefined)
    const listener = vi.fn()
    const unsubscribe = subscribeAuthSessionEvents(listener)
    try {
      const event = {
        kind: 'authenticated',
        sid: 'session-b',
        source: 'another-tab',
        nonce: 'nonce',
        timestamp: Date.now() - 10 * 60_000,
      }
      window.dispatchEvent(
        new StorageEvent('storage', {
          key: 'new-api:auth-session:event',
          newValue: JSON.stringify(event),
        })
      )

      expect(listener).toHaveBeenCalledTimes(1)
      expect(listener).toHaveBeenCalledWith(event)
    } finally {
      unsubscribe()
      vi.unstubAllGlobals()
    }
  })

  test('the account-change notice names the new account only when it changed', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    const nextUser = {
      id: 43,
      username: 'next-user',
      display_name: 'Next User',
      role: 1,
    }
    // Each page load is a fresh module: an announcing page stays marked as
    // pending, which no other test of this file may inherit.
    const loadPage = async () => {
      vi.resetModules()
      return import('./auth-session')
    }
    try {
      const changing = await loadPage()
      changing.announceAccountChange(42)
      expect(reload).toHaveBeenCalledTimes(1)
      // Until the reload happens, the local sign-out re-renders this page;
      // it must leave the notice to the reloaded page.
      expect(changing.consumeAccountChangeNotice(null)).toBe(null)
      expect(changing.consumeAccountChangeNotice(nextUser)).toBe(null)

      const reloaded = await loadPage()
      expect(reloaded.consumeAccountChangeNotice(nextUser)).toBe('Next User')
      // The notice is shown once.
      expect(reloaded.consumeAccountChangeNotice(nextUser)).toBe(null)

      ;(await loadPage()).announceAccountChange(42)
      expect(reloaded.consumeAccountChangeNotice(bundle.user)).toBe(null)
      expect(reloaded.consumeAccountChangeNotice(nextUser)).toBe(null)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  test('updateUser ignores a patch for a user who is no longer signed in', () => {
    const nextBundle: AuthBundle = {
      ...bundle,
      user: { id: 43, username: 'next-user', role: 1, sidebar_modules: '{}' },
      session: { ...bundle.session, sid: 'session-b' },
    }
    useAuthStore.getState().auth.setBundle(nextBundle)
    const before = useAuthStore.getState().auth.user

    useAuthStore.getState().auth.updateUser(42, { sidebar_modules: 'stale' })
    expect(useAuthStore.getState().auth.user).toBe(before)

    const patch = vi.fn(() => ({ display_name: 'Next User' }))
    useAuthStore.getState().auth.updateUser(43, patch)
    expect(patch).toHaveBeenCalledWith(before)
    expect(useAuthStore.getState().auth.user).toEqual({
      ...nextBundle.user,
      display_name: 'Next User',
    })
  })

  test('a rejected refresh confirms anonymous state and synchronizes sign-out', async () => {
    const clears: Array<[boolean, string | undefined]> = []
    const runtime: AuthRefreshRuntime = {
      request: async () => ({ status: 401 }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: () => null,
      acceptBundle: () => undefined,
      clear: (synchronizeTabs, bootstrapState) => {
        clears.push([synchronizeTabs, bootstrapState])
      },
      markTransient: () => undefined,
      wait: async () => undefined,
    }

    expect(await createRefreshRunner(runtime)()).toEqual({
      kind: 'anonymous',
    })
    expect(clears).toEqual([[true, undefined]])
  })

  test('a temporary refresh failure remains retryable without clearing the session', async () => {
    let transientCount = 0
    let clearCount = 0
    const runtime: AuthRefreshRuntime = {
      request: async () => ({ status: 503, error: new Error('unavailable') }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: () => null,
      acceptBundle: () => undefined,
      clear: () => {
        clearCount += 1
      },
      markTransient: () => {
        transientCount += 1
      },
      wait: async () => undefined,
    }

    const outcome = await createRefreshRunner(runtime)()

    expect(outcome.kind).toBe('transient_error')
    expect(clearCount).toBe(0)
    expect(transientCount).toBe(1)
  })

  test('a rate limited refresh remains retryable without clearing the session', async () => {
    let transientCount = 0
    let clearCount = 0
    const runtime: AuthRefreshRuntime = {
      request: async () => ({ status: 429 }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: () => null,
      acceptBundle: () => undefined,
      clear: () => {
        clearCount += 1
      },
      markTransient: () => {
        transientCount += 1
      },
      wait: async () => undefined,
    }

    const outcome = await createRefreshRunner(runtime)()

    expect(outcome.kind).toBe('transient_error')
    expect(clearCount).toBe(0)
    expect(transientCount).toBe(1)
  })

  test('an exhausted refresh race clears the unusable local session', async () => {
    const requestedDelays: number[] = []
    const clears: Array<[boolean, string | undefined]> = []
    const runtime: AuthRefreshRuntime = {
      request: async () => ({
        status: 409,
        data: { code: 'AUTH_REFRESH_RACE' },
      }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: () => null,
      acceptBundle: () => undefined,
      clear: (synchronizeTabs, bootstrapState) => {
        clears.push([synchronizeTabs, bootstrapState])
      },
      markTransient: () => undefined,
      wait: async (delay) => {
        requestedDelays.push(delay)
      },
    }

    expect(await createRefreshRunner(runtime)()).toEqual({
      kind: 'out_of_sync',
      code: 'AUTH_REFRESH_RACE',
    })
    expect(requestedDelays).toEqual([80, 200, 500])
    expect(clears).toEqual([[false, undefined]])
  })

  test('an unexpected successful response is treated as out of sync', async () => {
    let cleared = false
    const runtime: AuthRefreshRuntime = {
      request: async () => ({ status: 200, data: { success: true } }),
      getExpectedSID: () => bundle.session.sid,
      parseBundle: () => null,
      acceptBundle: () => undefined,
      clear: () => {
        cleared = true
      },
      markTransient: () => undefined,
      wait: async () => undefined,
    }

    expect(await createRefreshRunner(runtime)()).toEqual({
      kind: 'out_of_sync',
      code: 'AUTH_INVALID_REFRESH_RESPONSE',
    })
    expect(cleared).toBe(true)
  })

  test('a refresh response cannot restore credentials after a newer auth operation', async () => {
    let current = true
    let accepted = false
    const runtime: AuthRefreshRuntime = {
      request: async () => {
        current = false
        return { status: 200, data: { success: true, data: bundle } }
      },
      getExpectedSID: () => bundle.session.sid,
      parseBundle: (value) => (isAuthBundle(value) ? value : null),
      acceptBundle: () => {
        accepted = true
      },
      clear: () => undefined,
      markTransient: () => undefined,
      wait: async () => undefined,
      isCurrent: () => current,
    }

    const outcome = await createRefreshRunner(runtime)()

    expect(outcome.kind).toBe('transient_error')
    expect(accepted).toBe(false)
  })

  test('explicit rotations update only the current session', () => {
    useAuthStore.getState().auth.setBundle(bundle)
    applyAuthRotation({
      access_token: 'rotated-token',
      token_type: 'Bearer',
      access_expires_at: bundle.access_expires_at + 60,
      session: { ...bundle.session, last_active_at: 200 },
    })

    expect(useAuthStore.getState().auth.accessToken).toBe('rotated-token')
    expect(useAuthStore.getState().auth.user).toBe(bundle.user)

    expect(() =>
      applyAuthRotation({
        access_token: 'non-bearer-token',
        token_type: 'Custom',
        access_expires_at: bundle.access_expires_at + 120,
        session: bundle.session,
      })
    ).toThrow(/Invalid authentication rotation response/)
    expect(() =>
      applyAuthRotation({
        access_token: 'non-current-token',
        token_type: 'Bearer',
        access_expires_at: bundle.access_expires_at + 120,
        session: { ...bundle.session, current: false },
      })
    ).toThrow(/Invalid authentication rotation response/)

    expect(() =>
      applyAuthRotation({
        access_token: 'wrong-session-token',
        token_type: 'Bearer',
        access_expires_at: bundle.access_expires_at + 120,
        session: { ...bundle.session, sid: 'session-b' },
      })
    ).toThrow(/session mismatch/)
    expect(useAuthStore.getState().auth.accessToken).toBe('rotated-token')
  })

  test('sign-out clears user-scoped query, mutation, and authentication state', () => {
    const queryClient = new QueryClient()
    queryClient.setQueryData(['account', bundle.user.id], {
      username: bundle.user.username,
    })
    queryClient.getMutationCache().build(queryClient, {
      mutationKey: ['account', bundle.user.id, 'update'],
      mutationFn: async () => undefined,
    })
    useAuthStore.getState().auth.setBundle(bundle)
    useAuthStore.getState().auth.setPendingLoginVerification({
      challenge: {
        require_verification: true,
        flow_token: 'pending-flow',
        expires_at: 9999999999,
        methods: [{ method: '2fa', available: true }],
      },
    })

    clearAuthenticatedClientState(queryClient, false)

    expect(queryClient.getQueryCache().getAll().length).toBe(0)
    expect(queryClient.getMutationCache().getAll().length).toBe(0)
    expect(useAuthStore.getState().auth.user).toBe(null)
    expect(useAuthStore.getState().auth.accessToken).toBe(null)
    expect(useAuthStore.getState().auth.session).toBe(null)
    expect(useAuthStore.getState().auth.pendingLoginVerification).toBe(null)
    expect(useAuthStore.getState().auth.bootstrapState).toBe('complete')

    const nextBundle: AuthBundle = {
      ...bundle,
      access_token: 'next-user-token',
      user: { id: 84, username: 'next-user', role: 1 },
      session: { ...bundle.session, sid: 'session-b' },
    }
    useAuthStore.getState().auth.setBundle(nextBundle)
    expect(queryClient.getQueryData(['account', bundle.user.id])).toBe(
      undefined
    )
  })
})

function failRefresh(
  status: number,
  headers: Record<string, string> = {}
): RefreshReply {
  return async (config) => {
    const response: AxiosResponse = {
      data: '',
      status,
      statusText: '',
      headers,
      config,
    }
    throw new AxiosError(
      `Request failed with status code ${status}`,
      status >= 500 ? 'ERR_BAD_RESPONSE' : 'ERR_BAD_REQUEST',
      config,
      undefined,
      response
    )
  }
}

const acceptRefresh: RefreshReply = async (config) => ({
  data: { success: true, data: bundle },
  status: 200,
  statusText: 'OK',
  headers: {},
  config,
})

describe('refresh requests', () => {
  let requests: string[]

  function answerRefresh(reply: RefreshReply): void {
    refreshTransport.reply = (config) => {
      requests.push(String(config.url))
      return reply(config)
    }
  }

  function advance(milliseconds: number): void {
    vi.setSystemTime(Date.now() + milliseconds)
  }

  beforeEach(() => {
    requests = []
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-03-02T08:00:00Z'))
  })

  afterEach(() => {
    vi.useRealTimers()
    refreshTransport.reply = undefined
    clearAuthentication(false, 'idle')
  })

  test('the boot refresh started next to /api/status and the root guard share one request', async () => {
    document.cookie = 'new_api_has_session=1; path=/'
    let release = () => {}
    answerRefresh(async (config) => {
      await new Promise<void>((resolve) => {
        release = resolve
      })
      return acceptRefresh(config)
    })
    try {
      const fromBoot = bootstrapAuthentication()
      await vi.waitFor(() => expect(requests).toHaveLength(1))
      const fromGuard = bootstrapAuthentication()
      release()

      expect((await fromBoot).kind).toBe('authenticated')
      expect((await fromGuard).kind).toBe('authenticated')
      expect(requests).toEqual(['/api/user/auth/refresh'])
    } finally {
      document.cookie =
        'new_api_has_session=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/'
    }
  })

  test('a browser lock that cannot be taken is a temporary failure, not a crash', async () => {
    const request = vi.fn(() =>
      Promise.reject(new DOMException('Access denied', 'SecurityError'))
    )
    Object.defineProperty(navigator, 'locks', {
      configurable: true,
      value: { request },
    })
    try {
      const outcome = await resolveAuthentication()

      expect(outcome.kind).toBe('transient_error')
      expect(request).toHaveBeenCalledTimes(1)
      expect(requests).toEqual([])
      expect(useAuthStore.getState().auth.bootstrapState).toBe('idle')
    } finally {
      Reflect.deleteProperty(navigator, 'locks')
    }
  })

  test('a 429 with Retry-After answers the guards of a navigation with one request', async () => {
    answerRefresh(failRefresh(429, { 'Retry-After': '30' }))

    const first = await resolveAuthentication()
    expect(first).toMatchObject({
      kind: 'transient_error',
      retryAfterMs: 30_000,
    })
    expect(await resolveAuthentication()).toBe(first)
    advance(29_000)
    expect(await resolveAuthentication()).toBe(first)
    expect(requests).toEqual(['/api/user/auth/refresh'])
    expect(useAuthStore.getState().auth.bootstrapState).toBe('idle')

    advance(1_000)
    await resolveAuthentication()
    expect(requests).toHaveLength(2)
  })

  test('retryAuthentication asks the server again during the pause', async () => {
    answerRefresh(failRefresh(429, { 'Retry-After': '30' }))
    await resolveAuthentication()

    answerRefresh(acceptRefresh)
    expect((await retryAuthentication()).kind).toBe('authenticated')
    expect(requests).toHaveLength(2)

    // The new session answers from memory; the old failure is forgotten.
    expect((await resolveAuthentication()).kind).toBe('authenticated')
    expect(requests).toHaveLength(2)
  })

  test('a 500 without Retry-After pauses refreshes for 5 seconds', async () => {
    answerRefresh(failRefresh(500))

    expect((await resolveAuthentication()).kind).toBe('transient_error')
    advance(4_999)
    await resolveAuthentication()
    expect(requests).toHaveLength(1)

    advance(1)
    await resolveAuthentication()
    expect(requests).toHaveLength(2)
  })

  test('a long Retry-After pauses refreshes for at most a minute', async () => {
    answerRefresh(failRefresh(429, { 'Retry-After': '1200' }))

    await resolveAuthentication()
    advance(59_999)
    await resolveAuthentication()
    expect(requests).toHaveLength(1)

    advance(1)
    await resolveAuthentication()
    expect(requests).toHaveLength(2)
  })

  test('returning to a tab whose browser now holds another account checks the session', async () => {
    const sentSIDs: Array<string | undefined> = []
    answerRefresh(async (config) => {
      sentSIDs.push(config.headers.get('X-Auth-Session')?.toString())
      return acceptRefresh(config)
    })
    useAuthStore.getState().auth.setBundle(bundle)

    writeAuthUserMarker(43)
    expect((await checkSessionAfterResume())?.kind).toBe('authenticated')
    expect(requests).toEqual(['/api/user/auth/refresh'])
    expect(sentSIDs).toEqual([bundle.session.sid])

    writeAuthUserMarker(42)
    expect(await checkSessionAfterResume()).toBe(null)
    window.localStorage.removeItem('new-api:auth-session:user')
    expect(await checkSessionAfterResume()).toBe(null)
    expect(requests).toHaveLength(1)
  })

  test('after a cancelled account-change reload, a 401 neither adopts the browser session nor replays the request', async () => {
    // A beforeunload prompt (unsaved form) was answered with Cancel: the
    // reload does nothing and this page stays open, signed out.
    const reload = vi.fn()
    vi.stubGlobal('location', {
      ...window.location,
      pathname: '/system-settings',
      reload,
      replace: vi.fn(),
    })
    vi.resetModules()
    const session = await import('./auth-session')
    const { api } = await import('./http-client')
    const { useAuthStore: store } = await import('../stores/auth-store')
    const sentSIDs: Array<string | undefined> = []
    answerRefresh(async (config) => {
      if (config.url !== '/api/user/auth/refresh') {
        return failRefresh(401)(config)
      }
      // The browser's Refresh Cookie now belongs to the other account.
      sentSIDs.push(config.headers.get('X-Auth-Session')?.toString())
      return {
        ...(await acceptRefresh(config)),
        data: { success: true, data: otherAccountBundle },
      }
    })
    try {
      store.getState().auth.setBundle(bundle)
      // The root's answer to another tab signing this browser in.
      session.clearAuthentication(false)
      session.announceAccountChange(bundle.user.id)
      expect(reload).toHaveBeenCalledTimes(1)

      const error: unknown = await api.get('/api/token/').catch((e) => e)

      expect(isCancel(error)).toBe(true)
      expect(requests).toEqual(['/api/token/'])
      expect(sentSIDs).toEqual([])
      expect(store.getState().auth.user).toBe(null)
      expect((await session.refreshAuthentication()).kind).toBe('out_of_sync')
      expect(requests).toEqual(['/api/token/'])
    } finally {
      vi.unstubAllGlobals()
    }
  })

  test('signing in again in a tab whose account-change reload was cancelled lets refreshes through', async () => {
    vi.stubGlobal('location', { ...window.location, reload: vi.fn() })
    vi.resetModules()
    const session = await import('./auth-session')
    const sentSIDs: Array<string | undefined> = []
    answerRefresh(async (config) => {
      sentSIDs.push(config.headers.get('X-Auth-Session')?.toString())
      return acceptRefresh(config)
    })
    try {
      session.announceAccountChange(bundle.user.id)
      expect(session.isAccountChangePending()).toBe(true)

      // The sign-in page's answer, after the user signed in here.
      expect(session.applyAuthBundle(bundle, false)).toBe(true)

      expect(session.isAccountChangePending()).toBe(false)
      expect((await session.refreshAuthentication()).kind).toBe('authenticated')
      expect(sentSIDs).toEqual([bundle.session.sid])
      // The dialog already told the user; no notice after the next load.
      expect(
        (await import('./auth-session')).consumeAccountChangeNotice(
          otherAccountBundle.user
        )
      ).toBe(null)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  test('a confirmed sign-out ends the pause', async () => {
    answerRefresh(failRefresh(503))
    await resolveAuthentication()

    answerRefresh(failRefresh(401))
    expect((await retryAuthentication()).kind).toBe('anonymous')
    expect(requests).toHaveLength(2)
    expect(await resolveAuthentication()).toEqual({ kind: 'anonymous' })
    expect(requests).toHaveLength(2)
  })
})

describe('root session wiring', () => {
  /**
   * A page load: fresh modules (so an account change announced here stays in
   * this test) and the root component mounted with its own query cache.
   * Cross-tab events arrive through storage events.
   */
  async function loadRoot() {
    vi.stubGlobal('BroadcastChannel', undefined)
    vi.resetModules()
    const [{ Route }, session, { useAuthStore: store }, identity] =
      await Promise.all([
        import('@/routes/__root'),
        import('./auth-session'),
        import('../stores/auth-store'),
        import('./response-identity'),
      ])
    const queryClient = new QueryClient()
    render(
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(Route.options.component as ComponentType)
      )
    )
    return { session, store, queryClient, identity }
  }

  function receiveCrossTabSignIn(sid: string): void {
    act(() => {
      window.dispatchEvent(
        new StorageEvent('storage', {
          key: 'new-api:auth-session:event',
          newValue: JSON.stringify({
            kind: 'authenticated',
            sid,
            source: 'another-tab',
            nonce: `nonce-${sid}`,
            timestamp: Date.now(),
          }),
        })
      )
    })
  }

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.useRealTimers()
    refreshTransport.reply = undefined
    window.localStorage.removeItem('new-api:auth-session:user')
  })

  test('blocked responses for another user clear the query cache at most once a minute, under one toast', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-03-02T08:00:00Z'))
    const toastError = vi.spyOn(toast, 'error')
    const { identity, queryClient } = await loadRoot()
    const clear = vi.spyOn(queryClient, 'clear')

    act(() => {
      identity.reportResponseUserMismatch()
      identity.reportResponseUserMismatch()
    })
    expect(clear).toHaveBeenCalledTimes(1)

    vi.setSystemTime(Date.now() + 59_999)
    act(() => {
      identity.reportResponseUserMismatch()
    })
    expect(clear).toHaveBeenCalledTimes(1)

    vi.setSystemTime(Date.now() + 1)
    act(() => {
      identity.reportResponseUserMismatch()
    })
    expect(clear).toHaveBeenCalledTimes(2)
    expect(toastError).toHaveBeenCalledTimes(4)
    for (const [, options] of toastError.mock.calls) {
      expect(options).toEqual({ id: identity.AUTH_RESPONSE_USER_MISMATCH })
    }
  })

  test('returning to a tab whose browser signed out meanwhile goes to the sign-in page', async () => {
    refreshTransport.reply = failRefresh(401)
    const { store } = await loadRoot()
    act(() => store.getState().auth.setBundle(bundle))
    // Another tab signed the browser out while this one was hidden.
    writeAuthUserMarker(null)

    act(() => {
      window.dispatchEvent(
        Object.assign(new Event('pageshow'), { persisted: true })
      )
    })

    await waitFor(() =>
      expect(rootRouter.navigate).toHaveBeenCalledWith({
        to: '/sign-in',
        replace: true,
      })
    )
    expect(store.getState().auth.user).toBe(null)
  })

  test('another tab signing in signs this tab out and asks to reload; a cancelled reload leaves a dialog that reloads again', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    const { store } = await loadRoot()
    act(() => store.getState().auth.setBundle(bundle))

    receiveCrossTabSignIn('session-b')

    expect(reload).toHaveBeenCalledTimes(1)
    expect(store.getState().auth.user).toBe(null)
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('Signed-in account changed')
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Reload page' })
    )
    expect(reload).toHaveBeenCalledTimes(2)
  })

  test('closing the account-change dialog goes to the sign-in page without a refresh', async () => {
    vi.stubGlobal('location', { ...window.location, reload: vi.fn() })
    const { store } = await loadRoot()
    act(() => store.getState().auth.setBundle(bundle))
    receiveCrossTabSignIn('session-b')
    const dialog = await screen.findByRole('alertdialog')

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Go to sign in' })
    )

    expect(rootRouter.navigate).toHaveBeenCalledWith({
      to: '/sign-in',
      replace: true,
    })
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(store.getState().auth.user).toBe(null)
  })
})
