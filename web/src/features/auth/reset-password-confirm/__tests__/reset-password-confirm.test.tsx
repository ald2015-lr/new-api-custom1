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
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { copyToClipboard } from '@/lib/copy-to-clipboard'

import { ResetPasswordConfirm } from '..'

const navigate = vi.fn()

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  Link: (props: {
    to: string
    reloadDocument?: boolean
    children: ReactNode
  }) => (
    <a
      href={props.to}
      data-reload-document={props.reloadDocument ? 'true' : undefined}
    >
      {props.children}
    </a>
  ),
  useNavigate: () => navigate,
}))

vi.mock('@/lib/copy-to-clipboard', () => ({
  copyToClipboard: vi.fn(),
}))

const TOKEN = `pr1${'ab'.repeat(32)}`
const PASSWORD = 'a1b2c3d4e5f6'
const CONFIRM = 'auth.resetPasswordConfirm.confirm'
const SAVE_HINT =
  'Save this password now: it is shown only once, and opening the reset link again will not show it.'
const COPY_FAILED =
  'Copy failed. Press and hold the password to select and copy it, or write it down before leaving this page.'

type Reply = { data: Record<string, unknown> }

const clients: QueryClient[] = []
let passwordLogin = true

function successReply(): Reply {
  return {
    data: {
      success: true,
      message: '',
      data: PASSWORD,
      email: 'dana@example.com',
    },
  }
}

function refusal(code: string, key: string, extra = {}): Reply {
  return {
    data: { success: false, code, message: key, message_key: key, ...extra },
  }
}

function mockStatus() {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/status') {
      return {
        data: {
          success: true,
          data: { password_login_enabled: passwordLogin },
        },
      }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
}

function mockReset(...replies: (() => Promise<Reply>)[]) {
  return vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url !== '/api/user/reset') throw new Error(`Unexpected POST ${url}`)
    const reply = replies.shift()
    if (!reply) throw new Error('Unexpected reset request')
    return reply()
  })
}

function renderPage(link: { token?: string } = { token: TOKEN }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  render(
    <QueryClientProvider client={client}>
      <ResetPasswordConfirm token={link.token} />
    </QueryClientProvider>
  )
}

async function confirmReset(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: CONFIRM }))
}

beforeEach(() => {
  passwordLogin = true
  navigate.mockReset()
  vi.mocked(copyToClipboard).mockReset()
  mockStatus()
})

afterEach(() => {
  clients.splice(0).forEach((client) => client.clear())
})

it('when the reset succeeds, shows the password in a selectable read-only field before any copy and copies nothing without a tap', async () => {
  const user = userEvent.setup()
  const post = mockReset(async () => successReply())
  renderPage()

  await confirmReset(user)

  const field = await screen.findByLabelText('New password')
  expect(field).toHaveValue(PASSWORD)
  expect(field).toHaveAttribute('readonly')
  expect(field).toBeEnabled()
  expect(post).toHaveBeenCalledWith(
    '/api/user/reset',
    { token: TOKEN },
    expect.anything()
  )
  expect(copyToClipboard).not.toHaveBeenCalled()
  expect(screen.getByText(SAVE_HINT)).toBeInTheDocument()
  expect(
    await screen.findByText('Sign in with dana@example.com and this password.')
  ).toBeInTheDocument()
})

it('when password sign-in is off, does not tell the user to sign in with the password', async () => {
  passwordLogin = false
  const user = userEvent.setup()
  mockReset(async () => successReply())
  renderPage()

  await confirmReset(user)

  await screen.findByLabelText('New password')
  expect(screen.queryByText(/^Sign in with/)).not.toBeInTheDocument()
})

it.each([
  [false, COPY_FAILED, 'Password has been copied to clipboard'],
  [true, 'Password has been copied to clipboard', COPY_FAILED],
])(
  'when the copy button is tapped and the clipboard answers %s, says only what happened',
  async (copied, shown, hidden) => {
    const user = userEvent.setup()
    vi.mocked(copyToClipboard).mockResolvedValue(copied)
    mockReset(async () => successReply())
    renderPage()
    await confirmReset(user)
    await screen.findByLabelText('New password')
    expect(screen.queryByText(shown)).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Copy password' }))

    expect(await screen.findByText(shown)).toBeInTheDocument()
    expect(screen.queryByText(hidden)).not.toBeInTheDocument()
    expect(copyToClipboard).toHaveBeenCalledWith(PASSWORD)
    expect(screen.getByLabelText('New password')).toHaveValue(PASSWORD)
  }
)

it('when confirm is clicked twice before the answer, sends one request', async () => {
  let answer: (reply: Reply) => void = () => undefined
  const post = mockReset(
    () =>
      new Promise<Reply>((resolve) => {
        answer = resolve
      })
  )
  renderPage()
  const confirm = screen.getByRole('button', { name: CONFIRM })

  // Both taps land before React renders the disabled button, like a fast
  // double tap in a slow in-app browser.
  act(() => {
    confirm.click()
    confirm.click()
  })

  expect(post).toHaveBeenCalledTimes(1)
  answer(successReply())
  expect(await screen.findByLabelText('New password')).toHaveValue(PASSWORD)
})

it('when the reset succeeds, nothing at the confirm position navigates and back to login sits below the save hint', async () => {
  const user = userEvent.setup()
  mockReset(async () => successReply())
  renderPage()

  await confirmReset(user)
  const field = await screen.findByLabelText('New password')

  expect(
    screen.queryByRole('button', { name: /auth\.resetPasswordConfirm/ })
  ).not.toBeInTheDocument()
  await user.click(field)
  expect(navigate).not.toHaveBeenCalled()
  const back = screen.getByRole('button', { name: 'Back to login' })
  expect(
    screen.getByText(SAVE_HINT).compareDocumentPosition(back) &
      Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  await user.click(back)
  expect(navigate).toHaveBeenCalledWith({
    to: '/sign-in',
    replace: true,
    reloadDocument: true,
  })
})

// The reset document's no-referrer policy (response header and meta tag)
// stays in force for every later page of a single-page navigation: payment
// form posts would carry `Origin: null`. Leaving by a full page load keeps it
// on the reset page.
it('before confirming, back to login and the site link leave the reset page by a full page load', async () => {
  const user = userEvent.setup()
  const post = mockReset()
  renderPage()

  expect(screen.getByRole('link')).toHaveAttribute(
    'data-reload-document',
    'true'
  )
  await user.click(screen.getByRole('button', { name: 'Back to login' }))

  expect(navigate).toHaveBeenCalledWith({
    to: '/sign-in',
    replace: true,
    reloadDocument: true,
  })
  expect(post).not.toHaveBeenCalled()
})

it.each([
  [
    'PASSWORD_RESET_LINK_USED',
    'This password reset link has already been used, so the password was already reset. If you did not save the new password, request a new reset email.',
    { used_at: 1797177600 },
  ],
  [
    'PASSWORD_RESET_LINK_EXPIRED',
    'This password reset link has expired. Please request a new reset email.',
    {},
  ],
  [
    'PASSWORD_RESET_LINK_REVOKED',
    'The password was already reset with another reset link, so this link no longer works. If you did not save the new password, request a new reset email.',
    { revoke_reason: 'reset_by_other_link' },
  ],
  [
    'PASSWORD_RESET_LINK_INVALID',
    "This password reset link is invalid. Open the link from the reset email again, or copy the whole link into the browser's address bar. If it still fails, request a new reset email.",
    {},
  ],
])(
  'when the server answers %s, shows its text, hides confirm and offers a new reset email',
  async (code, message, extra) => {
    const user = userEvent.setup()
    const error = vi.spyOn(toast, 'error')
    mockReset(async () => refusal(code, message, extra))
    renderPage()

    await confirmReset(user)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(message)
    if ('used_at' in extra) {
      expect(alert).toHaveTextContent(/Used at \S/)
    } else {
      expect(alert).not.toHaveTextContent('Used at')
    }
    expect(
      screen.queryByRole('button', { name: CONFIRM })
    ).not.toBeInTheDocument()
    expect(error).not.toHaveBeenCalled()
    await user.click(
      screen.getByRole('button', { name: 'Request a new reset email' })
    )
    expect(navigate).toHaveBeenCalledWith({
      to: '/forgot-password',
      reloadDocument: true,
    })
  }
)

it.each([
  [
    'a network error',
    async (): Promise<Reply> => {
      throw new Error('Network Error')
    },
  ],
  [
    'a server error',
    async () =>
      refusal(
        'PASSWORD_RESET_SERVER_ERROR',
        'The password could not be reset because of a server error. The link still works: try again in a moment.'
      ),
  ],
])(
  'when the request fails with %s, reports it and keeps confirm available',
  async (_case, reply) => {
    const user = userEvent.setup()
    const error = vi.spyOn(toast, 'error')
    const post = mockReset(reply, async () => successReply())
    renderPage()

    await confirmReset(user)

    await waitFor(() => expect(error).toHaveBeenCalledTimes(1))
    const confirm = screen.getByRole('button', { name: CONFIRM })
    await waitFor(() => expect(confirm).toBeEnabled())
    await user.click(confirm)
    expect(await screen.findByLabelText('New password')).toHaveValue(PASSWORD)
    expect(post).toHaveBeenCalledTimes(2)
  }
)

it('without a token, says the link is invalid and sends nothing', async () => {
  const post = mockReset()
  renderPage({})

  expect(screen.getByRole('alert')).toHaveTextContent(
    'Invalid reset link, please request a new password reset.'
  )
  expect(screen.getByRole('button', { name: CONFIRM })).toBeDisabled()
  expect(post).not.toHaveBeenCalled()
})
