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
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AxiosError, type AxiosResponse } from 'axios'
import { StrictMode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

import { useAuthRedirect } from '../../hooks/use-auth-redirect'
import type {
  LoginChallenge,
  LoginEmailOption,
} from '../../secure-verification/types'
import { OtpForm } from '../components/otp-form'

const SEND = '/api/user/login/email/send'
const VERIFY = '/api/user/login/verify'
const MASKED = '***@example.com'

const bundle: AuthBundle = {
  access_token: 'completed-login',
  token_type: 'Bearer',
  access_expires_at: 9999999999,
  user: { id: 42, username: 'verified-user', role: 1 },
  session: {
    sid: 'verified-session',
    current: true,
    login_method: 'password',
    ip: '',
    user_agent: '',
    created_at: 1,
    last_active_at: 1,
    expires_at: 9999999999,
  },
}

const now = () => Math.floor(Date.now() / 1000)

function emailChallenge(
  option: Partial<LoginEmailOption> = { email: MASKED },
  expiresAt = now() + 1800
): LoginChallenge {
  return {
    require_verification: true,
    flow_token: 'login-flow',
    expires_at: expiresAt,
    methods: [{ method: 'email', available: true, ...option }],
  }
}

type Reply = Record<string, unknown> | Error | Promise<unknown>

const sent = (email = MASKED, resendIn = 60): Reply => ({
  success: true,
  data: { email, expires_at: now() + 600, resend_at: now() + resendIn },
})

const refusal = (
  code: string,
  message: string,
  data?: Record<string, unknown>
): Reply => ({ success: false, code, message, message_key: message, data })

const signedIn: Reply = { success: true, data: bundle }

/** Answers the requests of the step in order, each with the next reply. */
function mockServer(replies: { send?: Reply[]; verify?: Reply[] }) {
  const queues: Record<string, Reply[]> = {
    [SEND]: [...(replies.send ?? [])],
    [VERIFY]: [...(replies.verify ?? [])],
  }
  return vi.spyOn(api, 'post').mockImplementation(async (url) => {
    const reply = queues[url]?.shift()
    if (!reply) throw new Error(`Unexpected POST ${url}`)
    if (reply instanceof Error) throw reply
    if (reply instanceof Promise) return reply
    return { data: reply }
  })
}

function requests(post: { mock: { calls: unknown[][] } }, url: string) {
  return post.mock.calls.filter((call) => call[0] === url)
}

function PrimaryLogin(props: { result: LoginChallenge }) {
  const { handleLoginResult } = useAuthRedirect()
  return (
    <button
      type='button'
      onClick={() => void handleLoginResult(props.result, '/pricing?view=grid')}
    >
      First step done
    </button>
  )
}

function renderStep(options: { challenge?: LoginChallenge } = {}) {
  const challenge = options.challenge ?? emailChallenge()
  const root = createRootRoute({ component: Outlet })
  const page = (path: string, component: () => React.ReactNode) =>
    createRoute({ getParentRoute: () => root, path, component })
  const router = createRouter({
    routeTree: root.addChildren([
      page('/otp', OtpForm),
      page('/sign-in', () => <div>Sign-in page</div>),
      page('/pricing', () => <div>Pricing destination</div>),
      page('/first-step', () => <PrimaryLogin result={challenge} />),
    ]),
    history: createMemoryHistory({ initialEntries: ['/otp'] }),
  })
  useAuthStore.getState().auth.setPendingLoginVerification({
    challenge,
    redirectTo: '/pricing?view=grid',
  })
  const app = (
    <StrictMode>
      <RouterProvider router={router} />
    </StrictMode>
  )
  const view = render(app)
  return { router, rerender: () => view.rerender(app) }
}

const codeInput = () => screen.findByLabelText('Verification code')

beforeEach(() => {
  useAuthStore.getState().auth.reset('complete')
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  // jsdom has no layout; the code input looks for password manager icons.
  document.elementFromPoint = () => null
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  useAuthStore.getState().auth.reset('idle')
})

describe('Email code of an account with an address', () => {
  it('sends one code at once and signs in as soon as the code is complete', async () => {
    const post = mockServer({ send: [sent()], verify: [signedIn] })
    const { router } = renderStep()
    const user = userEvent.setup()

    const input = await codeInput()
    await waitFor(() => expect(input).toHaveFocus())
    expect(input).toHaveAttribute('inputmode', 'numeric')
    expect(input).toHaveAttribute('autocomplete', 'one-time-code')
    expect(screen.getByRole('status')).toHaveTextContent(MASKED)
    expect(requests(post, SEND)).toEqual([
      [SEND, { flow_token: 'login-flow' }, expect.anything()],
    ])
    expect(useAuthStore.getState().auth.user).toBeNull()
    expect(useAuthStore.getState().auth.pendingLoginVerification).toBeNull()

    await user.keyboard('123456')

    await waitFor(() =>
      expect(router.state.location.href).toBe('/pricing?view=grid')
    )
    expect(useAuthStore.getState().auth.user?.id).toBe(42)
    expect(requests(post, VERIFY)).toEqual([
      [
        VERIFY,
        { flow_token: 'login-flow', method: 'email', code: '123456' },
        expect.anything(),
      ],
    ])
  })

  it.each(['Your 6-digit code: 123456, valid for 10 minutes', ' 123 456 '])(
    'takes the code out of the pasted text "%s"',
    async (text) => {
      const post = mockServer({ send: [sent()], verify: [signedIn] })
      const { router } = renderStep()
      const user = userEvent.setup()
      await user.click(await codeInput())

      await user.paste(text)

      await waitFor(() =>
        expect(router.state.location.pathname).toBe('/pricing')
      )
      expect(requests(post, VERIFY)[0][1]).toMatchObject({ code: '123456' })
    }
  )

  it('clears a wrong code, says how many tries are left and takes the next one', async () => {
    const wrong = 'The code is incorrect. Attempts left: 4.'
    const post = mockServer({
      send: [sent()],
      verify: [
        refusal('LOGIN_EMAIL_CODE_INVALID', wrong, { attempts_left: 4 }),
        signedIn,
      ],
    })
    const { router } = renderStep()
    const user = userEvent.setup()
    await user.type(await codeInput(), '111111')

    expect(await screen.findByRole('alert')).toHaveTextContent(wrong)
    const input = await codeInput()
    expect(input).toHaveValue('')
    await waitFor(() => expect(input).toHaveFocus())
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(router.state.location.pathname).toBe('/otp')

    await user.keyboard('123456')
    await waitFor(() => expect(router.state.location.pathname).toBe('/pricing'))
    expect(requests(post, VERIFY)).toHaveLength(2)
  })

  it('keeps the code after a lost connection, so the button tries it again', async () => {
    const post = mockServer({
      send: [sent()],
      verify: [new AxiosError('Network Error', 'ERR_NETWORK'), signedIn],
    })
    const { router } = renderStep()
    const user = userEvent.setup()
    await user.type(await codeInput(), '123456')

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'The server did not answer. Try again.'
    )
    expect(await codeInput()).toHaveValue('123456')
    await user.click(screen.getByRole('button', { name: 'Verify' }))

    await waitFor(() => expect(router.state.location.pathname).toBe('/pricing'))
    expect(requests(post, VERIFY)).toHaveLength(2)
  })

  it('offers another try and the code input when the mail could not be sent', async () => {
    const failed = 'The sign-in code could not be sent.'
    const post = mockServer({
      send: [refusal('LOGIN_EMAIL_SEND_FAILED', failed), sent()],
    })
    renderStep()
    const user = userEvent.setup()

    expect(await screen.findByRole('alert')).toHaveTextContent(failed)
    expect(await codeInput()).toBeVisible()
    expect(
      screen.getByText(/spam folder.*contact the administrator/)
    ).toBeVisible()
    await user.click(screen.getByRole('button', { name: 'Send a new code' }))

    await waitFor(() =>
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    )
    expect(requests(post, SEND)).toHaveLength(2)
    const input = await codeInput()
    await waitFor(() => expect(input).toHaveFocus())
  })

  it('accepts a code that arrived although the send request got no answer', async () => {
    mockServer({
      send: [new AxiosError('timeout', 'ECONNABORTED')],
      verify: [signedIn],
    })
    const { router } = renderStep()
    const user = userEvent.setup()

    await user.type(await codeInput(), '123456')

    await waitFor(() => expect(router.state.location.pathname).toBe('/pricing'))
  })

  it.each([
    [
      'an ended sign-in',
      refusal('AUTH_FLOW_INVALID', 'Verification flow expired'),
      'Login flow expired. Please sign in again.',
    ],
    [
      'too many wrong codes',
      refusal(
        'AUTH_FLOW_INVALID',
        'Too many incorrect codes. Please sign in again.'
      ),
      'Too many incorrect codes. Please sign in again.',
    ],
    [
      'a locked account',
      refusal('LOGIN_LOCKED', 'Too many failed sign-in attempts.'),
      'Too many failed sign-in attempts.',
    ],
  ])('returns to sign-in after %s and says why', async (_case, reply, text) => {
    const error = vi.spyOn(toast, 'error')
    mockServer({ send: [sent()], verify: [reply] })
    const { router } = renderStep()
    const user = userEvent.setup()
    await user.type(await codeInput(), '123456')

    await waitFor(() => expect(router.state.location.pathname).toBe('/sign-in'))
    expect(error).toHaveBeenCalledExactlyOnceWith(text)
    expect(useAuthStore.getState().auth.user).toBeNull()
  })

  it('sends a new code by itself when the address of the account changed', async () => {
    const post = mockServer({
      send: [sent(), sent('***@example.org')],
      verify: [
        refusal('LOGIN_EMAIL_CHANGED', 'The address changed.', {
          method: 'email',
          available: true,
          email: '***@example.org',
        }),
      ],
    })
    renderStep()
    const user = userEvent.setup()
    await user.type(await codeInput(), '123456')

    await waitFor(() =>
      expect(screen.getByRole('status')).toHaveTextContent('***@example.org')
    )
    expect(requests(post, SEND)).toHaveLength(2)
    expect(await codeInput()).toHaveValue('')
  })

  it('drops a pending check when another tab signs this browser in', async () => {
    let answer!: (response: Partial<AxiosResponse>) => void
    const late = new Promise((resolve) => {
      answer = resolve
    })
    const post = mockServer({ send: [sent()], verify: [late] })
    renderStep()
    const user = userEvent.setup()
    await user.type(await codeInput(), '123456')

    act(() =>
      useAuthStore.getState().auth.setBundle({
        ...bundle,
        user: { ...bundle.user, id: 99 },
        session: { ...bundle.session, sid: 'other-session' },
      })
    )
    await act(async () => {
      answer({ data: signedIn })
      await late
    })

    const request = requests(post, VERIFY)[0][2] as { signal: AbortSignal }
    expect(request.signal.aborted).toBe(true)
    expect(useAuthStore.getState().auth.user?.id).toBe(99)
  })
})

describe('Waiting for the next email code', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })

  it('counts down to a fixed moment through renders and late timers', async () => {
    const post = mockServer({ send: [sent(), sent()] })
    const { rerender } = renderStep()
    await codeInput()
    expect(
      screen.getByRole('button', { name: /^New code in (1:00|0:5\d)$/ })
    ).toBeDisabled()

    // The phone slept: no timer ran, only the clock went on.
    act(() => {
      vi.setSystemTime(Date.now() + 40_000)
      document.dispatchEvent(new Event('visibilitychange'))
    })
    rerender()
    expect(
      await screen.findByRole('button', { name: /^New code in 0:(20|1\d)$/ })
    ).toBeDisabled()

    act(() => {
      vi.setSystemTime(Date.now() + 20_000)
      document.dispatchEvent(new Event('visibilitychange'))
    })
    fireEvent.click(
      await screen.findByRole('button', { name: 'Send a new code' })
    )
    await waitFor(() => expect(requests(post, SEND)).toHaveLength(2))
  })

  it.each([
    ['LOGIN_EMAIL_WAIT', 42, 'New code in 0:42'],
    ['LOGIN_EMAIL_LIMIT', 3600, 'New code in 1:00:00'],
  ])(
    'shows the refusal %s with its wait only while the wait lasts',
    async (code, seconds, label) => {
      mockServer({
        send: [refusal(code, 'Too many codes.', { retry_after: seconds })],
      })
      renderStep()

      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Too many codes.'
      )
      expect(screen.getByRole('button', { name: label })).toBeDisabled()

      act(() => {
        vi.setSystemTime(Date.now() + seconds * 1000)
        document.dispatchEvent(new Event('visibilitychange'))
      })
      await waitFor(() =>
        expect(screen.queryByRole('alert')).not.toBeInTheDocument()
      )
      expect(screen.getByRole('button', { name: 'Send code' })).toBeEnabled()
    }
  )

  it('works on a device whose clock is hours ahead', async () => {
    const serverTime = now() - 3 * 3600
    mockServer({
      send: [
        {
          success: true,
          data: {
            email: MASKED,
            expires_at: serverTime + 600,
            resend_at: serverTime + 60,
          },
        },
      ],
    })
    const { router } = renderStep({
      challenge: emailChallenge({ email: MASKED }, serverTime + 1800),
    })
    await act(() => router.navigate({ to: '/first-step' as '/' }))
    fireEvent.click(
      await screen.findByRole('button', { name: 'First step done' })
    )

    expect(await codeInput()).toBeVisible()
    expect(
      screen.getByRole('button', { name: /^New code in (1:00|0:5\d)$/ })
    ).toBeDisabled()
  })
})

describe('Email code of an account without an address', () => {
  const noAddress = () => emailChallenge({ email_required: true })

  it('asks for an address first and shows a refused one at the field', async () => {
    const taken = 'This email address is already in use.'
    const post = mockServer({
      send: [refusal('EMAIL_ALREADY_TAKEN', taken), sent()],
      verify: [signedIn],
    })
    const { router } = renderStep({ challenge: noAddress() })
    const user = userEvent.setup()

    const field = await screen.findByLabelText('Email Address')
    expect(field).toHaveFocus()
    await user.type(field, 'nobody')
    await user.click(screen.getByRole('button', { name: 'Send code' }))
    expect(
      await screen.findByText('Please enter a valid email address')
    ).toBeVisible()
    expect(post).not.toHaveBeenCalled()

    await user.clear(field)
    await user.type(field, 'taken@example.com{Enter}')
    expect(await screen.findByText(taken)).toBeVisible()
    expect(field).toHaveAccessibleDescription(expect.stringContaining(taken))
    expect(field).toHaveAttribute('aria-invalid', 'true')

    await user.clear(field)
    await user.type(field, 'mine@example.com{Enter}')
    await user.type(await codeInput(), '123456')

    await waitFor(() => expect(router.state.location.pathname).toBe('/pricing'))
    expect(requests(post, SEND).map((call) => call[1])).toEqual([
      { flow_token: 'login-flow', email: 'taken@example.com' },
      { flow_token: 'login-flow', email: 'mine@example.com' },
    ])
  })

  it('lets a mistyped address be corrected, or the code already sent be used', async () => {
    mockServer({ send: [sent()] })
    renderStep({ challenge: noAddress() })
    const user = userEvent.setup()
    await user.type(
      await screen.findByLabelText('Email Address'),
      'typo@example.com{Enter}'
    )
    await codeInput()

    await user.click(
      screen.getByRole('button', { name: 'Use a different address' })
    )
    expect(await screen.findByLabelText('Email Address')).toHaveValue(
      'typo@example.com'
    )

    await user.click(
      screen.getByRole('button', { name: 'Enter the code already sent' })
    )
    expect(await codeInput()).toBeVisible()
  })

  it('asks for the address again when somebody else took it before the code was entered', async () => {
    const taken = 'This email address is already in use.'
    mockServer({
      send: [sent()],
      verify: [refusal('EMAIL_ALREADY_TAKEN', taken)],
    })
    renderStep({ challenge: noAddress() })
    const user = userEvent.setup()
    await user.type(
      await screen.findByLabelText('Email Address'),
      'mine@example.com{Enter}'
    )
    await user.type(await codeInput(), '123456')

    expect(await screen.findByText(taken)).toBeVisible()
    await waitFor(() =>
      expect(screen.getByLabelText('Email Address')).toHaveFocus()
    )
    expect(screen.getByRole('button', { name: 'Send code' })).toBeEnabled()
  })
})

describe('Email code of an account whose address the site refuses', () => {
  const refused: Partial<LoginEmailOption> = {
    email: '***@qq.com',
    email_change_required: true,
    email_change_reason: 'qq_number',
  }
  const needsAnother = (
    option: Partial<LoginEmailOption> = {
      email_change_reason: 'qq_number',
      email_rules: { qq_number: true },
    }
  ) =>
    emailChallenge({
      email_required: true,
      email_change_required: true,
      ...option,
    })
  const pastTheWait = () =>
    act(() => {
      vi.setSystemTime(Date.now() + 60_000)
      document.dispatchEvent(new Event('visibilitychange'))
    })

  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })

  it('takes the code to the old address, then a QQ number address and its code, and signs in only then', async () => {
    const post = mockServer({
      send: [sent('***@qq.com'), sent('123456789@qq.com')],
      verify: [{ success: true, data: needsAnother() }, signedIn],
    })
    const { router } = renderStep({ challenge: emailChallenge(refused) })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })

    const input = await codeInput()
    expect(screen.getByRole('note')).toHaveTextContent(
      'only supports QQ number mailboxes'
    )
    await user.type(input, '111111')

    const field = await screen.findByLabelText('Email Address')
    await waitFor(() => expect(field).toHaveFocus())
    expect(screen.getByText(/for example 123456789@qq\.com/)).toBeVisible()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Enter the code already sent' })
    ).not.toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/otp')
    expect(useAuthStore.getState().auth.user).toBeNull()

    // The wait for the next mail goes on from the first code.
    expect(
      screen.getByRole('button', { name: /^Send code in (1:00|0:5\d)$/ })
    ).toBeDisabled()
    pastTheWait()
    await user.type(field, 'letters@qq.com{Enter}')
    expect(
      await screen.findByText(
        'QQ mail addresses must use the QQ number, for example 123456789@qq.com.'
      )
    ).toBeVisible()
    expect(requests(post, SEND)).toHaveLength(1)

    await user.clear(field)
    await user.type(field, '123456789@qq.com{Enter}')
    const next = await codeInput()
    expect(next).toHaveValue('')
    expect(screen.getByRole('status')).toHaveTextContent('123456789@qq.com')
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
    await user.type(next, '222222')

    await waitFor(() => expect(router.state.location.pathname).toBe('/pricing'))
    expect(requests(post, SEND).map((call) => call[1])).toEqual([
      { flow_token: 'login-flow' },
      { flow_token: 'login-flow', email: '123456789@qq.com' },
    ])
    expect(requests(post, VERIFY).map((call) => call[1])).toEqual([
      { flow_token: 'login-flow', method: 'email', code: '111111' },
      { flow_token: 'login-flow', method: 'email', code: '222222' },
    ])
  })

  it('names the general reason and what the site accepts instead', async () => {
    mockServer({
      send: [sent()],
      verify: [
        {
          success: true,
          data: needsAnother({
            email_change_reason: 'not_allowed',
            email_rules: {
              domains: ['example.org', 'qq.com'],
              qq_number: true,
              no_alias: true,
            },
          }),
        },
      ],
    })
    renderStep({
      challenge: emailChallenge({
        email: MASKED,
        email_change_required: true,
        email_change_reason: 'not_allowed',
      }),
    })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    const input = await codeInput()
    expect(screen.getByRole('note')).toHaveTextContent(
      'no longer accepts this address'
    )
    await user.type(input, '111111')

    expect(
      await screen.findByLabelText('Email Address')
    ).toHaveAccessibleDescription(
      [
        'Accepted here: @example.org, @qq.com',
        'A QQ mailbox needs the QQ number, for example 123456789@qq.com.',
        'No dot or plus sign before the @.',
      ].join('\n')
    )
    expect(screen.getByText(/replaces the old address/)).toBeVisible()
  })

  it('asks for the new address when the answer to the first code got lost', async () => {
    mockServer({
      send: [sent('***@qq.com')],
      verify: [
        new AxiosError('Network Error', 'ERR_NETWORK'),
        refusal('LOGIN_EMAIL_REQUIRED', 'Enter your email address.', {
          ...needsAnother().methods[0],
        }),
      ],
    })
    renderStep({ challenge: emailChallenge(refused) })
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
    await user.type(await codeInput(), '111111')
    await screen.findByRole('alert')
    await user.click(screen.getByRole('button', { name: 'Verify' }))

    expect(await screen.findByLabelText('Email Address')).toBeVisible()
    expect(screen.getByText(/old address is confirmed/)).toBeVisible()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
