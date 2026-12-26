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
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import type { User } from '../../../types'
import { UsersMutateDrawer } from '../../users-mutate-drawer'
import { UsersProvider, useUsers } from '../../users-provider'

const target: User = {
  id: 2,
  username: 'managed-user',
  display_name: 'Managed user',
  role: 1,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
  email: '100000001@qq.com',
}

function viewer(role: number, id = 5, recharge = true): AuthUser {
  return {
    id,
    username: 'operator',
    role,
    permissions: {
      admin_permissions: { billing: { read: recharge, write: recharge } },
    },
  }
}

function ListRefreshes() {
  return <p>List refreshes: {useUsers().refreshTrigger}</p>
}

async function openDrawer(operator: AuthUser, row: User = target) {
  useAuthStore.getState().auth.setUser(operator)
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const data: Record<string, unknown> = {
      '/api/status': { email_qq_numeric_only: true },
      '/api/group/': ['default'],
      '/api/authz/catalog': { resources: [], roles: [] },
      '/api/verify/methods': {
        scope: 'admin.user.email.update',
        methods: [{ method: '2fa', available: true }],
        oauth_providers: [],
        password_encryption_enabled: false,
      },
    }
    return { data: { success: true, data: data[url] ?? row } }
  })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        proof_token: 'email-proof',
        method: '2fa',
        scope: 'admin.user.email.update',
        expires_at: Math.floor(Date.now() / 1000) + 60,
      },
    },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <UsersMutateDrawer
          open
          onOpenChange={() => undefined}
          currentRow={row}
        />
        <ListRefreshes />
      </UsersProvider>
    </QueryClientProvider>
  )
  await screen.findByDisplayValue('Managed user')
  return post
}

async function openEmailDialog() {
  await userEvent.click(
    screen.getByRole('button', { name: 'Change email address' })
  )
  return within(
    await screen.findByRole('dialog', { name: 'Change email address' })
  )
}

async function submitAddress(address: string) {
  const dialog = await openEmailDialog()
  await userEvent.type(dialog.getByLabelText('New email address'), address)
  await userEvent.click(
    dialog.getByRole('button', { name: 'Change email address' })
  )
  return dialog
}

async function completeVerification() {
  await userEvent.type(
    await screen.findByLabelText('Authenticator code or backup code'),
    '123456'
  )
  await userEvent.click(screen.getByRole('button', { name: 'Verify' }))
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

it('changing the address binds the proof to the user and the new address, and updates the drawer and the list without dropping other edits', async () => {
  const success = vi.spyOn(toast, 'success')
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { email: '200000002@qq.com' } },
  })
  const post = await openDrawer(viewer(ROLE.ADMIN))
  await userEvent.type(screen.getByDisplayValue('Managed user'), ' 2')
  expect(screen.getByLabelText('Email')).toHaveValue('100000001@qq.com')

  await submitAddress(' 200000002@QQ.com ')
  expect(put).not.toHaveBeenCalled()
  await completeVerification()

  await waitFor(() =>
    expect(screen.getByLabelText('Email')).toHaveValue('200000002@qq.com')
  )
  expect(put).toHaveBeenCalledExactlyOnceWith(
    '/api/user/2/email',
    { email: '200000002@qq.com' },
    expect.objectContaining({
      headers: { 'X-Security-Proof': 'email-proof' },
      singleUseAuthorization: true,
    })
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope: 'admin.user.email.update',
      context: { user_id: 2, email: '200000002@qq.com' },
    }),
    expect.anything()
  )
  expect(success).toHaveBeenCalledWith('Email address changed')
  expect(screen.getByText('List refreshes: 1')).toBeInTheDocument()
  expect(screen.getByDisplayValue('Managed user 2')).toBeInTheDocument()
  expect(
    screen.queryByRole('dialog', { name: 'Change email address' })
  ).not.toBeInTheDocument()
})

it.each([
  ['an incomplete address', 'someone', 'Please enter a valid email address'],
  [
    'a QQ address without the number',
    'someone@qq.com',
    'QQ mail addresses must use the QQ number, for example 123456789@qq.com.',
  ],
  [
    'the current address',
    '100000001@QQ.com',
    'This is already the email address of this user.',
  ],
])(
  '%s is refused at the field before any request',
  async (_name, address, message) => {
    const put = vi.spyOn(api, 'put')
    const post = await openDrawer(viewer(ROLE.ADMIN))

    const dialog = await submitAddress(address)

    expect(await dialog.findByText(message)).toBeVisible()
    expect(dialog.getByLabelText('New email address')).toBeInvalid()
    expect(post).not.toHaveBeenCalled()
    expect(put).not.toHaveBeenCalled()
  }
)

it('a refusal of the server is shown at the field, which keeps the address', async () => {
  const toastError = vi.spyOn(toast, 'error')
  vi.spyOn(api, 'put').mockResolvedValue({
    data: {
      success: false,
      code: 'EMAIL_ALREADY_TAKEN',
      message: 'This email address is already in use.',
    },
  })
  await openDrawer(viewer(ROLE.ADMIN))

  await submitAddress('200000002@qq.com')
  await completeVerification()

  const field = await screen.findByLabelText('New email address')
  await waitFor(() => expect(field).toBeInvalid())
  expect(field).toHaveValue('200000002@qq.com')
  expect(field).toHaveAccessibleDescription(
    'This email address is already in use.'
  )
  expect(toastError).not.toHaveBeenCalled()
  expect(screen.getByText('List refreshes: 0')).toBeInTheDocument()
})

it('cancelling the verification returns to the form and sends nothing', async () => {
  const put = vi.spyOn(api, 'put')
  await openDrawer(viewer(ROLE.ADMIN))

  const dialog = await submitAddress('200000002@qq.com')
  const code = await screen.findByLabelText('Authenticator code or backup code')
  await waitFor(() => expect(code).toHaveFocus())
  await userEvent.keyboard('{Escape}')

  await waitFor(() => expect(code).not.toBeInTheDocument())
  expect(dialog.getByLabelText('New email address')).toHaveValue(
    '200000002@qq.com'
  )
  expect(dialog.getByLabelText('New email address')).toBeEnabled()
  expect(put).not.toHaveBeenCalled()
})

it('removing the address needs no new one and leaves the user without an address', async () => {
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, data: { email: '' } },
  })
  await openDrawer(viewer(ROLE.ADMIN))

  const dialog = await openEmailDialog()
  await userEvent.click(
    dialog.getByRole('checkbox', { name: 'Only remove the current address' })
  )
  expect(dialog.getByLabelText('New email address')).toBeDisabled()
  await userEvent.click(
    dialog.getByRole('button', { name: 'Remove email address' })
  )
  await completeVerification()

  await waitFor(() => expect(screen.getByLabelText('Email')).toHaveValue('-'))
  expect(put).toHaveBeenCalledExactlyOnceWith(
    '/api/user/2/email',
    { email: '' },
    expect.anything()
  )
})

it('a user without an address gets one and is not offered to remove it', async () => {
  await openDrawer(viewer(ROLE.SUPER_ADMIN), { ...target, email: '' })

  const dialog = await openEmailDialog()

  expect(dialog.getByText('None')).toBeVisible()
  expect(dialog.queryByRole('checkbox')).not.toBeInTheDocument()
})

it.each([
  ['an admin without recharge permissions', viewer(ROLE.ADMIN, 5, false), 1],
  ['an admin for another admin', viewer(ROLE.ADMIN), ROLE.ADMIN],
  ['root for its own account', viewer(ROLE.SUPER_ADMIN, 2), ROLE.SUPER_ADMIN],
] as const)(
  '%s sees the address without a way to change it',
  async (_name, operator, role) => {
    await openDrawer(operator, { ...target, role })

    expect(screen.getByLabelText('Email')).toHaveValue('100000001@qq.com')
    expect(
      screen.queryByRole('button', { name: 'Change email address' })
    ).not.toBeInTheDocument()
    expect(
      Boolean(
        screen.queryByText(
          'Change your own email address in Security & Access.'
        )
      )
    ).toBe(operator.id === target.id)
  }
)
