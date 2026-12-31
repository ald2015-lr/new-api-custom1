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
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createElement, type ComponentType } from 'react'
import { toast } from 'sonner'
import { afterEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { Route as WeChatCodeRoute } from '@/routes/(auth)/oauth'
import { Route as OAuthCallbackRoute } from '@/routes/oauth/$provider'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

import {
  OAUTH_LOGIN_FLOW_TTL_MS,
  consumeOAuthLoginRedirect,
  forgetOAuthLoginFlow,
  getOAuthSessionStorage,
  isOAuthLoginFlowStartedHere,
  markOAuthPopup,
  rememberOAuthLoginFlow,
  resolveOAuthCallbackMode,
  resolveOAuthLoginCallback,
  type OAuthModeStorage,
} from '../oauth-callback-mode'

// The callback pages render outside a router: these tests choose the route
// parameters and search, and record navigation. The callback screen around
// the dialog is not under test.
const callbackPage = vi.hoisted(() => ({
  navigate: vi.fn(),
  params: {} as Record<string, string>,
  search: {} as Record<string, string>,
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => callbackPage.navigate,
  useParams: () => callbackPage.params,
  useSearch: () => callbackPage.search,
}))

vi.mock(
  '@/features/auth/components/oauth-callback-screen',
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import('@/features/auth/components/oauth-callback-screen')
    >()),
    OAuthCallbackScreen: () => null,
  })
)

function fakeStorage(initial: Record<string, string> = {}): OAuthModeStorage {
  const data = new Map(Object.entries(initial))
  return {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => void data.set(key, value),
    removeItem: (key: string) => void data.delete(key),
  }
}

const openOpener = { closed: false }
const bindState = 'bind-state'

describe('resolveOAuthCallbackMode', () => {
  test('matching provider and state mark is treated as a bind flow', () => {
    const storage = fakeStorage()
    expect(markOAuthPopup(storage, 'oidc', bindState, 'bind')).toBe(true)

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('bind')
  })

  test('verification markers cannot be confused with account binding', () => {
    const storage = fakeStorage()
    expect(
      markOAuthPopup(storage, 'oidc', 'verification-state', 'verify')
    ).toBe(true)
    expect(
      resolveOAuthCallbackMode('oidc', 'verification-state', {
        opener: openOpener,
        storage,
      })
    ).toBe('verify')
    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('login')
  })

  // Regression: a tab opened from an external link (Slack, e-mail, another
  // site) keeps a live window.opener across the cross-origin round trip to the
  // identity provider. Treating that opener as proof of a bind flow made every
  // such login hang on the binding screen until the 30s handshake deadline.
  test('login redirect in a tab with a foreign opener stays a login flow', () => {
    const storage = fakeStorage()

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('login')
  })

  test('bind marker for another provider does not hijack this callback', () => {
    const storage = fakeStorage()
    markOAuthPopup(storage, 'github', bindState, 'bind')

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('login')
  })

  test('stale bind marker does not hijack a later callback', () => {
    const storage = fakeStorage()
    markOAuthPopup(storage, 'oidc', 'previous-state', 'bind')

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('login')
  })

  test('bind marker without an opener falls back to login', () => {
    const storage = fakeStorage()
    markOAuthPopup(storage, 'oidc', bindState, 'bind')

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: null,
        storage,
      })
    ).toBe('login')
  })

  test('closed opener falls back to login', () => {
    const storage = fakeStorage()
    markOAuthPopup(storage, 'oidc', bindState, 'bind')

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: { closed: true },
        storage,
      })
    ).toBe('login')
  })

  test('missing storage degrades to login instead of throwing', () => {
    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage: null,
      })
    ).toBe('login')
  })

  test('storage read failure degrades to login instead of throwing', () => {
    const storage: OAuthModeStorage = {
      getItem: () => {
        throw new Error('blocked')
      },
      setItem: () => undefined,
    }

    expect(
      resolveOAuthCallbackMode('oidc', bindState, {
        opener: openOpener,
        storage,
      })
    ).toBe('login')
  })
})

describe('OAuth bind popup storage', () => {
  test('blocked sessionStorage getter is contained', () => {
    const owner = {
      get sessionStorage(): OAuthModeStorage {
        throw new Error('blocked')
      },
    }

    expect(getOAuthSessionStorage(owner)).toBe(null)
  })

  test('marking reports unavailable or unwritable storage', () => {
    const storage: OAuthModeStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error('blocked')
      },
    }

    expect(markOAuthPopup(null, 'oidc', bindState, 'bind')).toBe(false)
    expect(markOAuthPopup(storage, 'oidc', bindState, 'bind')).toBe(false)
    expect(
      markOAuthPopup(
        {
          getItem: () => null,
          setItem: () => undefined,
        },
        'oidc',
        bindState,
        'bind'
      )
    ).toBe(false)
  })
})

describe('OAuth login callbacks started in this tab', () => {
  const loginState = 'login-state'
  const startedAt = Date.UTC(2026, 11, 19, 8, 0, 0)

  test('a login flow this tab started is recognised, and forgetting it removes it', () => {
    const storage = fakeStorage()

    expect(
      rememberOAuthLoginFlow(
        storage,
        loginState,
        '/console/personal',
        startedAt
      )
    ).toBe(true)
    expect(
      isOAuthLoginFlowStartedHere(storage, loginState, startedAt + 60_000)
    ).toBe(true)
    expect(
      isOAuthLoginFlowStartedHere(storage, 'other-state', startedAt + 60_000)
    ).toBe(false)

    forgetOAuthLoginFlow(storage, loginState)

    expect(
      isOAuthLoginFlowStartedHere(storage, loginState, startedAt + 60_000)
    ).toBe(false)
  })

  test('a login flow older than ten minutes is not treated as started here', () => {
    const storage = fakeStorage()
    rememberOAuthLoginFlow(storage, loginState, undefined, startedAt)

    expect(
      isOAuthLoginFlowStartedHere(
        storage,
        loginState,
        startedAt + OAUTH_LOGIN_FLOW_TTL_MS - 1
      )
    ).toBe(true)
    expect(
      isOAuthLoginFlowStartedHere(
        storage,
        loginState,
        startedAt + OAUTH_LOGIN_FLOW_TTL_MS
      )
    ).toBe(false)
  })

  test('resolveOAuthLoginCallback refuses unknown callbacks and asks before switching accounts', () => {
    expect(
      resolveOAuthLoginCallback({ startedHere: false, signedIn: false })
    ).toBe('refuse')
    expect(
      resolveOAuthLoginCallback({ startedHere: false, signedIn: true })
    ).toBe('refuse')
    expect(
      resolveOAuthLoginCallback({ startedHere: true, signedIn: true })
    ).toBe('confirm_switch')
    expect(
      resolveOAuthLoginCallback({ startedHere: true, signedIn: false })
    ).toBe('proceed')
  })

  test('blocked storage means not started here, without throwing', () => {
    const blocked: OAuthModeStorage = {
      getItem: () => {
        throw new Error('blocked')
      },
      setItem: () => {
        throw new Error('blocked')
      },
      removeItem: () => {
        throw new Error('blocked')
      },
    }

    expect(rememberOAuthLoginFlow(blocked, loginState)).toBe(false)
    expect(rememberOAuthLoginFlow(null, loginState)).toBe(false)
    expect(isOAuthLoginFlowStartedHere(blocked, loginState)).toBe(false)
    expect(isOAuthLoginFlowStartedHere(null, loginState)).toBe(false)
    expect(() => forgetOAuthLoginFlow(blocked, loginState)).not.toThrow()
  })

  test('the remembered redirect is still read after the flow marker is forgotten', () => {
    rememberOAuthLoginFlow(
      getOAuthSessionStorage(window),
      loginState,
      '/console/personal'
    )
    forgetOAuthLoginFlow(getOAuthSessionStorage(window), loginState)

    expect(consumeOAuthLoginRedirect(loginState)).toBe('/console/personal')
    expect(consumeOAuthLoginRedirect(loginState)).toBe(null)
  })
})

describe('OAuth login callback pages', () => {
  const state = 'page-state'
  const signedIn: AuthBundle = {
    access_token: 'token-7',
    token_type: 'Bearer',
    access_expires_at: Math.floor(Date.now() / 1000) + 600,
    user: { id: 7, username: 'alice', display_name: 'Alice', role: 1 },
    session: {
      sid: 'session-7',
      current: true,
      login_method: 'password',
      ip: '127.0.0.1',
      user_agent: 'test',
      created_at: 1,
      last_active_at: 1,
      expires_at: 1_900_000_000,
    },
  }

  function renderPage(route: { options: { component?: unknown } }) {
    render(createElement(route.options.component as ComponentType))
  }

  function openGitHubCallback(code = 'provider-code', callbackState = state) {
    callbackPage.params = { provider: 'github' }
    window.history.replaceState(
      null,
      '',
      `/oauth/github?code=${code}&state=${callbackState}`
    )
    renderPage(OAuthCallbackRoute)
  }

  /** Every completion request the page sends goes through api.get. */
  function watchCompletions() {
    return vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: false, message: 'denied' },
    })
  }

  afterEach(() => {
    window.sessionStorage.clear()
    window.opener = null
    window.history.replaceState(null, '', '/')
    useAuthStore.getState().auth.reset('idle')
  })

  // The router reads these as numbers; the provider's values are opaque text.
  const numberLike = [
    ['12345678901234567890', '777'],
    ['123e456', '1e5'],
  ]

  test.each(numberLike)(
    'a login with code %s and state %s sends both exactly as the provider did',
    async (code, callbackState) => {
      rememberOAuthLoginFlow(getOAuthSessionStorage(window), callbackState)
      const get = watchCompletions()

      openGitHubCallback(code, callbackState)

      await waitFor(() => expect(get).toHaveBeenCalledTimes(1))
      expect(get.mock.calls[0][1]?.params).toMatchObject({
        code,
        state: callbackState,
      })
    }
  )

  test.each(numberLike)(
    'a binding with code %s and state %s hands both over exactly as the provider sent them',
    (code, callbackState) => {
      const postMessage = vi.fn()
      window.opener = { closed: false, postMessage }
      markOAuthPopup(
        getOAuthSessionStorage(window),
        'github',
        callbackState,
        'bind'
      )

      openGitHubCallback(code, callbackState)

      expect(postMessage).toHaveBeenCalledWith(
        expect.objectContaining({ intent: 'bind', code, state: callbackState }),
        window.location.origin
      )
    }
  )

  test('a login callback this tab did not start sends nothing, says why and goes to sign-in', async () => {
    const get = watchCompletions()
    const toastError = vi.spyOn(toast, 'error')

    openGitHubCallback()

    await waitFor(() =>
      expect(callbackPage.navigate).toHaveBeenCalledWith({
        href: '/sign-in',
        replace: true,
      })
    )
    expect(toastError).toHaveBeenCalledWith(
      'This sign-in link was not started in this browser tab. Start the sign-in again from this page.'
    )
    expect(get).not.toHaveBeenCalled()
  })

  test('a signed-in user is asked first, and the callback completes only after Switch account', async () => {
    rememberOAuthLoginFlow(getOAuthSessionStorage(window), state)
    useAuthStore.getState().auth.setBundle(signedIn)
    const get = watchCompletions()

    openGitHubCallback()

    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('Alice')
    expect(get).not.toHaveBeenCalled()

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Switch account' })
    )

    await waitFor(() => expect(get).toHaveBeenCalledTimes(1))
    expect(get.mock.calls[0][0]).toBe('/api/oauth/github')
  })

  test('cancelling the account switch forgets the flow and returns to the dashboard without a request', async () => {
    rememberOAuthLoginFlow(getOAuthSessionStorage(window), state)
    useAuthStore.getState().auth.setBundle(signedIn)
    const get = watchCompletions()
    openGitHubCallback()
    const dialog = await screen.findByRole('alertdialog')

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel' })
    )

    expect(callbackPage.navigate).toHaveBeenCalledWith({
      to: '/dashboard',
      replace: true,
    })
    expect(
      isOAuthLoginFlowStartedHere(getOAuthSessionStorage(window), state)
    ).toBe(false)
    expect(get).not.toHaveBeenCalled()
  })

  test('a WeChat code link opened while signed in is sent only after Switch account', async () => {
    useAuthStore.getState().auth.setBundle(signedIn)
    const get = watchCompletions()
    callbackPage.search = { provider: 'wechat', code: 'wechat-code' }

    renderPage(WeChatCodeRoute)

    const dialog = await screen.findByRole('alertdialog')
    expect(get).not.toHaveBeenCalled()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Switch account' })
    )
    await waitFor(() =>
      expect(get).toHaveBeenCalledWith('/api/oauth/wechat', {
        params: { code: 'wechat-code' },
      })
    )
  })

  test('cancelling the WeChat account switch returns to the dashboard without a request', async () => {
    useAuthStore.getState().auth.setBundle(signedIn)
    const get = watchCompletions()
    callbackPage.search = { provider: 'wechat', code: 'wechat-code' }
    renderPage(WeChatCodeRoute)
    const dialog = await screen.findByRole('alertdialog')

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel' })
    )

    expect(callbackPage.navigate).toHaveBeenCalledWith({
      to: '/dashboard',
      replace: true,
    })
    expect(get).not.toHaveBeenCalled()
  })
})
