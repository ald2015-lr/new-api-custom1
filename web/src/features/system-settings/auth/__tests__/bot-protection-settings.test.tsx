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
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance, type i18n } from 'i18next'
import { useState } from 'react'
import { I18nextProvider } from 'react-i18next'
import { toast } from 'sonner'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import type { UpdateOptionRequest } from '../../types'
import { BotProtectionSection } from '../bot-protection-section'

const defaults = {
  TurnstileCheckEnabled: false,
  TurnstileSiteKey: '',
  TurnstileSecretKey: '',
  RegisterCaptchaEnabled: true,
  RegisterIPRateLimitEnabled: false,
  RegisterIPRateLimitNum: 5,
  RegisterIPRateLimitMinutes: 15,
  PasswordResetCaptchaEnabled: true,
  PasswordResetEmailLimitEnabled: true,
  PasswordResetEmailCooldownSeconds: 120,
  PasswordResetEmailDailyMax: 5,
  PasswordResetLinkValidMinutes: 30,
  LoginCaptchaEnabled: true,
  LoginLockoutEnabled: true,
  LoginLockoutMaxFailures: 10,
  LoginLockoutMinutes: 15,
  LoginEmailCodeEnabled: false,
  LoginEmailCodeTrustMinutes: 30,
}

let sectionDefaults: typeof defaults = defaults

function mockClientIp(body: Record<string, unknown>) {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/option/client_ip') return { data: body }
    throw new Error(`Unexpected GET ${url}`)
  })
}

let testI18n: i18n

function Fixture() {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  )

  return (
    <I18nextProvider i18n={testI18n}>
      <QueryClientProvider client={client}>
        <div ref={setContainer} />
        <SettingsPageProvider actionsContainer={container}>
          <BotProtectionSection defaultValues={sectionDefaults} />
        </SettingsPageProvider>
      </QueryClientProvider>
    </I18nextProvider>
  )
}

async function renderSettings(values: Partial<typeof defaults> = {}) {
  sectionDefaults = { ...defaults, ...values }
  const route = createRootRoute({ component: Fixture })
  const router = createRouter({
    routeTree: route,
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(<RouterProvider router={router} />)
}

beforeEach(async () => {
  testI18n = createInstance()
  await testI18n.init({
    lng: 'en',
    fallbackLng: 'en',
    resources: { en: { translation: {} }, zh },
    // As in the app: keys are English sentences that may contain colons.
    nsSeparator: false,
    interpolation: { escapeValue: false },
  })
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  mockClientIp({
    success: true,
    data: { ip: '203.0.113.7', trusted_proxies_configured: false },
  })
})

describe('Bot Protection settings saves', () => {
  it('saves both keys together with the switch that enables Turnstile', async () => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true, message: '' } })
    const user = userEvent.setup()
    await renderSettings()
    await user.type(
      screen.getByRole('textbox', { name: 'Site Key' }),
      'site-key'
    )
    await user.type(screen.getByLabelText('Secret Key'), 'secret-key')
    await user.click(screen.getByRole('switch', { name: 'Enable Turnstile' }))
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    const { options } = put.mock.calls[0][1] as {
      options: UpdateOptionRequest[]
    }
    expect(
      Object.fromEntries(options.map(({ key, value }) => [key, value]))
    ).toEqual({
      TurnstileSiteKey: 'site-key',
      TurnstileSecretKey: 'secret-key',
      TurnstileCheckEnabled: true,
    })
  })
})

describe('Registration protection settings', () => {
  function savedKeys(put: { mock: { calls: unknown[][] } }) {
    return put.mock.calls.map((call) => call[1] as UpdateOptionRequest)
  }

  it('saves turning the registration captcha off and drops the cached sign-up status', async () => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    localStorage.setItem('status', JSON.stringify({ register_captcha: true }))
    await renderSettings()

    await user.click(
      screen.getByRole('switch', { name: 'Registration captcha' })
    )
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(savedKeys(put)).toEqual([
      { key: 'RegisterCaptchaEnabled', value: false },
    ])
    await waitFor(() => expect(localStorage.getItem('status')).toBeNull())
  })

  it('saves the IP limit count and window together with the switch of the limit', async () => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings()

    await user.click(
      screen.getByRole('switch', { name: 'Registration IP rate limit' })
    )
    const count = screen.getByRole('spinbutton', { name: 'Requests per IP' })
    await user.clear(count)
    await user.type(count, '10')
    const timeWindow = screen.getByRole('spinbutton', {
      name: 'Time window (minutes)',
    })
    await user.clear(timeWindow)
    await user.type(timeWindow, '30')
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put).toHaveBeenCalledWith('/api/option/', {
      options: expect.arrayContaining([
        { key: 'RegisterIPRateLimitNum', value: 10 },
        { key: 'RegisterIPRateLimitMinutes', value: 30 },
        { key: 'RegisterIPRateLimitEnabled', value: true },
      ]),
    })
  })

  it.each([
    [
      'Requests per IP',
      '0',
      'Registration rate limit count must be an integer between 1 and 1000',
    ],
    [
      'Time window (minutes)',
      '1441',
      'Registration rate limit window must be an integer between 1 and 1440 minutes',
    ],
  ])('refuses %s set to %s and saves nothing', async (name, value, message) => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings()
    const input = screen.getByRole('spinbutton', { name })

    await user.clear(input)
    await user.type(input, value)
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(put).not.toHaveBeenCalled()
  })

  it.each([
    [
      'enveloped',
      {
        success: true,
        data: { ip: '203.0.113.7', trusted_proxies_configured: false },
      },
      'TRUSTED_PROXIES is not configured, so only loopback and private network proxies are trusted.',
    ],
    [
      'bare',
      { ip: '203.0.113.7', trusted_proxies_configured: true },
      'TRUSTED_PROXIES is configured.',
    ],
  ])(
    'shows the IP address the server sees from a %s reply',
    async (_shape, body, proxies) => {
      const get = mockClientIp(body)
      await renderSettings()

      expect(await screen.findByText('203.0.113.7')).toBeInTheDocument()
      expect(screen.getByText(proxies)).toBeInTheDocument()
      expect(
        screen.getByText(
          'TRUSTED_PROXIES replaces the built-in loopback and private network defaults. List only the addresses of your own proxies, never 0.0.0.0/0 or ::/0.'
        )
      ).toBeInTheDocument()
      // A server that does not report a catch-all list shows no warning.
      expect(
        screen.queryByText('TRUSTED_PROXIES trusts every address')
      ).not.toBeInTheDocument()
      expect(get).toHaveBeenCalledWith('/api/option/client_ip')
    }
  )

  it('warns that any client can forge its address when TRUSTED_PROXIES trusts every address', async () => {
    mockClientIp({
      success: true,
      data: {
        ip: '203.0.113.7',
        trusted_proxies_configured: true,
        trusted_proxies_catch_all: true,
      },
    })
    await renderSettings()

    const warning = (
      await screen.findByText('TRUSTED_PROXIES trusts every address')
    ).closest('[data-slot=alert]')
    expect(warning).toHaveTextContent(
      'Any client can forge its IP address with X-Forwarded-For, so the registration IP limit and the login rate limit can be bypassed. List only the addresses of your own proxies.'
    )
  })

  it('describes both IP limit inputs of the row, the window with its captcha image limit', async () => {
    await renderSettings()

    expect(
      screen.getByRole('spinbutton', { name: 'Requests per IP' })
    ).toHaveAccessibleDescription(
      'Allowed in each time window, for registrations and for email codes alike'
    )
    expect(
      screen.getByRole('spinbutton', { name: 'Time window (minutes)' })
    ).toHaveAccessibleDescription(
      "Captcha images are limited per IP too. While this limit is on: six times the requests per IP in this window (at least 30), plus three for each request the server's critical rate limit allows while the login or password reset captcha is on. While it is off and any captcha is on: three images per such request (60 per 20 minutes by default)."
    )
  })
})

describe('Password reset and login protection settings', () => {
  function savedKeys(put: { mock: { calls: unknown[][] } }) {
    return put.mock.calls.map((call) => call[1] as UpdateOptionRequest)
  }

  it('shows the captchas, the reset email limit and the login lockout with their saved values', async () => {
    await renderSettings()

    for (const name of [
      'Password reset captcha',
      'Password reset email limit',
      'Login captcha',
      'Login lockout',
    ]) {
      expect(screen.getByRole('switch', { name })).toBeChecked()
    }
    expect(
      screen.getByRole('spinbutton', { name: 'Cooldown (seconds)' })
    ).toHaveValue(120)
    expect(
      screen.getByRole('spinbutton', { name: 'Emails per address in 24 hours' })
    ).toHaveValue(5)
    expect(
      screen.getByRole('spinbutton', { name: 'Failed attempts before locking' })
    ).toHaveValue(10)
    expect(
      screen.getByRole('spinbutton', { name: 'Lock duration (minutes)' })
    ).toHaveValue(15)
  })

  it.each([
    [
      'Cooldown (seconds)',
      '29',
      'Password reset email cooldown must be an integer between 30 and 3600 seconds',
    ],
    [
      'Cooldown (seconds)',
      '3601',
      'Password reset email cooldown must be an integer between 30 and 3600 seconds',
    ],
    [
      'Emails per address in 24 hours',
      '0',
      'Password reset email limit must be an integer between 1 and 100 per day',
    ],
    [
      'Emails per address in 24 hours',
      '101',
      'Password reset email limit must be an integer between 1 and 100 per day',
    ],
    [
      'Reset link validity (minutes)',
      '4',
      'Password reset link validity must be an integer between 5 and 120 minutes',
    ],
    [
      'Reset link validity (minutes)',
      '121',
      'Password reset link validity must be an integer between 5 and 120 minutes',
    ],
    [
      'Failed attempts before locking',
      '2',
      'Login lockout failure count must be an integer between 3 and 100',
    ],
    [
      'Failed attempts before locking',
      '101',
      'Login lockout failure count must be an integer between 3 and 100',
    ],
    [
      'Lock duration (minutes)',
      '0',
      'Login lockout duration must be an integer between 1 and 1440 minutes',
    ],
    [
      'Lock duration (minutes)',
      '1441',
      'Login lockout duration must be an integer between 1 and 1440 minutes',
    ],
  ])('refuses %s set to %s and saves nothing', async (name, value, message) => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings()
    const input = screen.getByRole('spinbutton', { name })

    await user.clear(input)
    await user.type(input, value)
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(put).not.toHaveBeenCalled()
  })

  it('saves the cooldown, daily maximum and lockout numbers together with the switches of the limit and the lockout', async () => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings({
      PasswordResetEmailLimitEnabled: false,
      LoginLockoutEnabled: false,
    })

    await user.click(screen.getByRole('switch', { name: 'Login lockout' }))
    await user.click(
      screen.getByRole('switch', { name: 'Password reset email limit' })
    )
    for (const [name, value] of [
      ['Cooldown (seconds)', '300'],
      ['Emails per address in 24 hours', '3'],
      ['Failed attempts before locking', '5'],
      ['Lock duration (minutes)', '30'],
    ]) {
      const input = screen.getByRole('spinbutton', { name })
      await user.clear(input)
      await user.type(input, value)
    }
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put).toHaveBeenCalledWith('/api/option/', {
      options: expect.arrayContaining([
        { key: 'PasswordResetEmailCooldownSeconds', value: 300 },
        { key: 'PasswordResetEmailDailyMax', value: 3 },
        { key: 'LoginLockoutMaxFailures', value: 5 },
        { key: 'LoginLockoutMinutes', value: 30 },
        { key: 'PasswordResetEmailLimitEnabled', value: true },
        { key: 'LoginLockoutEnabled', value: true },
      ]),
    })
  })

  it('when the reset link validity is changed, saves it and drops the cached status that states it', async () => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    localStorage.setItem(
      'status',
      JSON.stringify({ password_reset_link_valid_minutes: 30 })
    )
    await renderSettings()
    const input = screen.getByRole('spinbutton', {
      name: 'Reset link validity (minutes)',
    })
    expect(input).toHaveValue(30)
    expect(input).toHaveAccessibleDescription(
      expect.stringContaining(
        'Links already sent keep the validity they were sent with.'
      )
    )

    await user.clear(input)
    await user.type(input, '60')
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(savedKeys(put)).toEqual([
      { key: 'PasswordResetLinkValidMinutes', value: 60 },
    ])
    await waitFor(() => expect(localStorage.getItem('status')).toBeNull())
  })

  it.each([
    ['Password reset captcha', 'PasswordResetCaptchaEnabled'],
    ['Login captcha', 'LoginCaptchaEnabled'],
  ])(
    'saves turning the %s off and drops the cached sign-in status',
    async (name, key) => {
      const put = vi.spyOn(api, 'put')
      const user = userEvent.setup()
      localStorage.setItem(
        'status',
        JSON.stringify({ password_reset_captcha: true, login_captcha: true })
      )
      await renderSettings()

      await user.click(screen.getByRole('switch', { name }))
      await user.click(screen.getByRole('button', { name: 'Save Changes' }))

      await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
      expect(savedKeys(put)).toEqual([{ key, value: false }])
      await waitFor(() => expect(localStorage.getItem('status')).toBeNull())
    }
  )

  it('presents Turnstile as optional because it often fails to load in mainland China', async () => {
    await renderSettings()

    expect(
      screen.getByRole('switch', { name: 'Enable Turnstile' })
    ).toHaveAccessibleDescription(
      'Optional. Cloudflare Turnstile often fails to load for visitors in mainland China, so do not rely on it there: the image captchas, the reset email limit and the login lockout below work without it.'
    )
    expect(
      screen.queryByText(
        'Protect login and registration with Cloudflare Turnstile'
      )
    ).not.toBeInTheDocument()
  })

  it('says that two-factor authentication does not lift a login lock and names the ways out', async () => {
    await renderSettings()

    const lockout = screen.getByRole('switch', { name: 'Login lockout' })
    expect(lockout).toHaveAccessibleDescription(
      expect.stringContaining(
        'Two-factor authentication stops a guessed password but does not lift a lock.'
      )
    )
    expect(lockout).toHaveAccessibleDescription(
      expect.stringContaining('"Unlock login" in user management')
    )
  })

  it('says that password logins through the API stop working while the login captcha is on', async () => {
    await renderSettings()

    expect(
      screen.getByRole('switch', { name: 'Login captcha' })
    ).toHaveAccessibleDescription(
      'Ask for an image captcha of 6 letters and digits on every password login. Scripts and apps that sign in with a username and password through the API stop working while it is on; API keys are not affected.'
    )
  })
})

describe('Email code on sign-in', () => {
  const failed = {
    success: false,
    message: 'The test email could not be sent.',
    message_key: 'The test email could not be sent.',
  }
  const emailSwitch = () =>
    screen.getByRole('switch', { name: 'Email code on sign-in' })
  const minutes = () =>
    screen.getByRole('spinbutton', {
      name: 'Same browser is not asked again for (minutes)',
    })

  it('is off with 30 minutes by default and says what turning it on means', async () => {
    await renderSettings()

    expect(emailSwitch()).not.toBeChecked()
    expect(minutes()).toHaveValue(30)
    for (const text of [
      'Check that the daily quota of your mail service is large enough.',
      'has to add one before it can sign in',
      'refuse (allowed domains, QQ number only, no aliases) has to change it at its next sign-in',
      'can no longer read the old address, cannot sign in until an administrator changes it',
      'two-factor authentication or a passkey uses that instead',
      'It stays off until you enter that code.',
      'nobody without two-factor authentication or a passkey can sign in, you included',
      'With several servers, update all of them first',
    ]) {
      expect(emailSwitch()).toHaveAccessibleDescription(
        expect.stringContaining(text)
      )
    }
  })

  it.each([
    ['has neither two-factor authentication nor a passkey', false, false, true],
    ['has two-factor authentication', true, false, false],
    ['has a passkey', false, true, false],
  ])(
    'when the own account %s, warns about it accordingly',
    async (_case, twoFactor, passkey, warned) => {
      vi.spyOn(api, 'get').mockImplementation(async (url) => {
        if (url === '/api/user/2fa/status') {
          return { data: { success: true, data: { enabled: twoFactor } } }
        }
        if (url === '/api/user/passkey') {
          return { data: { success: true, data: { enabled: passkey } } }
        }
        return { data: { ip: '203.0.113.7', trusted_proxies_configured: true } }
      })
      await renderSettings()
      expect(await screen.findByText('203.0.113.7')).toBeInTheDocument()

      if (warned) {
        expect(
          await screen.findByText(/Your account has neither of them yet\./)
        ).toBeVisible()
        expect(
          screen.getByRole('link', { name: 'Set it up now' })
        ).toHaveAttribute('href', '/security')
      } else {
        await waitFor(() =>
          expect(api.get).toHaveBeenCalledWith('/api/user/passkey')
        )
        expect(
          screen.queryByText(/Your account has neither of them yet\./)
        ).not.toBeInTheDocument()
      }
    }
  )

  describe('with a test email that has arrived', () => {
    const required = {
      success: false,
      message: 'Enter the code.',
      code: 'MAIL_TEST_CODE_REQUIRED',
      data: {
        flow_token: 'mail-test',
        email: 'owner@example.com',
        expires_at: 0,
      },
    }
    const wrong = {
      success: false,
      message: 'The code is incorrect.',
      message_key: 'The code is incorrect.',
      code: 'MAIL_TEST_CODE_INVALID',
    }
    const change = { key: 'LoginEmailCodeEnabled', value: true }

    beforeEach(() => {
      // jsdom has no layout; the code input looks for password manager icons.
      document.elementFromPoint = () => null
    })

    it('turns it on only with the code, and lets a wrong one be corrected', async () => {
      const toastError = vi.spyOn(toast, 'error')
      const put = vi
        .spyOn(api, 'put')
        .mockResolvedValueOnce({ data: required })
        .mockResolvedValueOnce({ data: wrong })
        .mockResolvedValue({ data: { success: true } })
      const user = userEvent.setup()
      await renderSettings()
      await user.click(emailSwitch())
      await user.click(screen.getByRole('button', { name: 'Save Changes' }))

      const dialog = await screen.findByRole('dialog', {
        name: 'Enter the code from the test email',
      })
      expect(dialog).toHaveTextContent('owner@example.com')
      const input = screen.getByLabelText('Verification code')
      await waitFor(() => expect(input).toHaveFocus())
      await user.keyboard('111111')
      expect(await screen.findByRole('alert')).toHaveTextContent(wrong.message)
      expect(input).toHaveValue('')
      expect(input).toHaveAttribute('aria-invalid', 'true')
      await waitFor(() => expect(input).toHaveFocus())
      await user.keyboard('123456')

      await waitFor(() => expect(dialog).not.toBeInTheDocument())
      expect(put.mock.calls.map((call) => call[1])).toEqual([
        change,
        { ...change, mail_test: { flow_token: 'mail-test', code: '111111' } },
        { ...change, mail_test: { flow_token: 'mail-test', code: '123456' } },
      ])
      expect(emailSwitch()).toBeChecked()
      expect(toastError).not.toHaveBeenCalled()
    })

    it('stays off without the code and says that nothing was saved', async () => {
      const put = vi.spyOn(api, 'put').mockResolvedValue({ data: required })
      const user = userEvent.setup()
      await renderSettings()
      await user.click(emailSwitch())
      await user.click(screen.getByRole('button', { name: 'Save Changes' }))
      await screen.findByRole('dialog')

      await user.click(screen.getByRole('button', { name: 'Cancel' }))

      expect(
        await screen.findByText(
          'Nothing was saved. The code from the test email was not entered.'
        )
      ).toBeVisible()
      expect(emailSwitch()).not.toBeChecked()
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(put).toHaveBeenCalledTimes(1)
    })
  })

  it('saves the switch together with the minutes, 0 included', async () => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings()

    await user.click(emailSwitch())
    await user.clear(minutes())
    await user.type(minutes(), '0')
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    expect(put).toHaveBeenCalledWith('/api/option/', {
      options: [
        { key: 'LoginEmailCodeEnabled', value: true },
        { key: 'LoginEmailCodeTrustMinutes', value: 0 },
      ],
    })
  })

  it.each(['-1', '1441'])('refuses %s minutes', async (value) => {
    const put = vi.spyOn(api, 'put')
    const user = userEvent.setup()
    await renderSettings()

    await user.clear(minutes())
    await user.type(minutes(), value)
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(
      await screen.findByText(
        'The time without a new sign-in code must be an integer between 0 and 1440 minutes'
      )
    ).toBeInTheDocument()
    expect(put).not.toHaveBeenCalled()
  })

  it('goes back to off and shows the refusal at the switch, keeping the other changes', async () => {
    const toastError = vi.spyOn(toast, 'error')
    vi.spyOn(api, 'put').mockResolvedValue({ data: failed })
    const user = userEvent.setup()
    await renderSettings()

    await user.click(emailSwitch())
    await user.click(screen.getByRole('switch', { name: 'Login captcha' }))
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(
      await screen.findByText(
        'Nothing was saved. The test email could not be sent.'
      )
    ).toBeVisible()
    expect(emailSwitch()).not.toBeChecked()
    expect(emailSwitch()).toHaveAttribute('aria-invalid', 'true')
    expect(emailSwitch()).toHaveAccessibleDescription(
      expect.stringContaining(failed.message)
    )
    expect(
      screen.getByRole('switch', { name: 'Login captcha' })
    ).not.toBeChecked()
    expect(toastError).not.toHaveBeenCalled()
  })

  it('leaves the switch alone when the server refuses the Turnstile settings', async () => {
    const turnstile =
      'Cannot enable Turnstile verification. Enter the Turnstile settings first.'
    const toastError = vi.spyOn(toast, 'error')
    vi.spyOn(api, 'put').mockResolvedValue({
      data: { success: false, message: turnstile, message_key: turnstile },
    })
    const user = userEvent.setup()
    await renderSettings()

    await user.click(emailSwitch())
    await user.click(screen.getByRole('switch', { name: 'Enable Turnstile' }))
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(toastError).toHaveBeenCalledWith(turnstile))
    expect(emailSwitch()).toBeChecked()
  })
})
