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
  QueryClient,
  QueryClientProvider,
  onlineManager,
} from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { Route as UsersRoute } from '@/routes/_authenticated/users/index'
import { useAuthStore } from '@/stores/auth-store'

import type { ManageUsersBatchResult, User } from '../../types'
import { UsersBatchDialog } from '../users-batch-dialog'
import { UsersProvider } from '../users-provider'
import { UsersTable } from '../users-table'

const ENABLED = 1
const DISABLED = 2

function listedUser(id: number, username: string, fields: Partial<User> = {}) {
  return {
    id,
    username,
    display_name: '',
    role: 1,
    status: ENABLED,
    quota: 0,
    used_quota: 0,
    request_count: 0,
    group: 'default',
    ...fields,
  }
}

const farmer = listedUser(2, 'farmer', {
  status: DISABLED,
  invite_abuse_ban: 'inviter',
  linked_ban_count: 8,
})
const banned = listedUser(3, 'banned', { status: DISABLED })
const released = listedUser(4, 'released', { linked_ban_count: 2 })
const active = listedUser(5, 'active')
const peer = listedUser(6, 'peer-admin', { role: 10 })

const nothing: ManageUsersBatchResult = {
  changed: 0,
  linked_changed: 0,
  unchanged: 0,
  failed: [],
  remaining: 0,
}

let listed: User[]
let batchAnswer: ManageUsersBatchResult
const clients: QueryClient[] = []

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 10 })
  listed = [farmer, banned, released, active, peer]
  batchAnswer = { ...nothing, changed: 1 }
  vi.spyOn(toast, 'success').mockReturnValue('toast')
  vi.spyOn(toast, 'warning').mockReturnValue('toast')
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope: 'admin.user.batch',
            methods: [{ method: 'session', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    if (url === '/api/group/') return { data: { success: true, data: [] } }
    return {
      data: { success: true, data: { items: listed, total: listed.length } },
    }
  })
  vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/verify/session') {
      return {
        data: {
          success: true,
          data: {
            proof_token: 'batch-proof',
            method: 'session',
            scope: 'admin.user.batch',
            expires_at: Math.floor(Date.now() / 1000) + 60,
          },
        },
      }
    }
    if (url === '/api/user/manage/batch') {
      return { data: { success: true, data: batchAnswer } }
    }
    throw new Error(`Unexpected POST ${url}`)
  })
})

afterEach(() => {
  clients.splice(0).forEach((client) => client.clear())
  localStorage.clear()
  useAuthStore.getState().auth.reset()
})

async function renderUsers() {
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const users = createRoute({
    getParentRoute: () => auth,
    path: 'users/',
    validateSearch: UsersRoute.options.validateSearch,
    component: () => (
      <TooltipProvider>
        <UsersProvider>
          <UsersTable />
          <UsersBatchDialog />
        </UsersProvider>
      </TooltipProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([users])]),
    history: createMemoryHistory({ initialEntries: ['/users/'] }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByText(listed[0].username)
  return userEvent.setup()
}

function rowOf(user: User) {
  const row = screen.getByText(user.username).closest('tr')
  expect(row).not.toBeNull()
  return within(row as HTMLElement)
}

const selectBox = (user: User) =>
  rowOf(user).getByRole('checkbox', { name: 'Select row' })

/** The batch the server was asked for, with the proof it carried. */
function sentBatch() {
  const call = vi
    .mocked(api.post)
    .mock.calls.find(([url]) => url === '/api/user/manage/batch')
  return call && { payload: call[1], headers: call[2]?.headers }
}

describe('bulk actions on the user list', () => {
  it('offers enable, disable and delete for the selected users, each for those it concerns', async () => {
    const user = await renderUsers()
    await user.click(selectBox(active))

    const toolbar = within(screen.getByRole('toolbar'))
    expect(toolbar.getByRole('button', { name: 'Enable' })).toBeDisabled()
    expect(toolbar.getByRole('button', { name: 'Disable' })).toBeEnabled()
    expect(toolbar.getByRole('button', { name: 'Delete' })).toBeEnabled()

    await user.click(selectBox(active))
    await user.click(selectBox(banned))
    expect(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Enable',
      })
    ).toBeEnabled()
    expect(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Disable',
      })
    ).toBeDisabled()
  })

  it('moves with the arrow keys past an action that is not available', async () => {
    const user = await renderUsers()
    await user.click(selectBox(active))
    const toolbar = within(screen.getByRole('toolbar'))
    toolbar.getByRole('button', { name: 'Clear selection' }).focus()

    await user.keyboard('{ArrowRight}')
    expect(toolbar.getByRole('button', { name: 'Disable' })).toHaveFocus()
    await user.keyboard('{ArrowRight}')
    expect(toolbar.getByRole('button', { name: 'Delete' })).toHaveFocus()
  })

  it('leaves accounts of the same or a higher level out of the selection', async () => {
    const user = await renderUsers()

    expect(selectBox(peer)).toHaveAttribute('aria-disabled', 'true')
    await user.click(screen.getByRole('checkbox', { name: 'Select all' }))

    expect(selectBox(active)).toBeChecked()
    expect(selectBox(peer)).not.toBeChecked()
    await user.click(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Delete',
      })
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('Delete 4 users?')
    expect(dialog).not.toHaveTextContent('peer-admin')
  })

  it('sends the confirmed users with a proof for exactly them, then clears the selection', async () => {
    const user = await renderUsers()
    await user.click(selectBox(released))
    await user.click(selectBox(active))
    await user.click(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Disable',
      })
    )
    const dialog = within(await screen.findByRole('alertdialog'))
    expect(sentBatch()).toBeUndefined()
    batchAnswer = { ...nothing, changed: 2 }
    await user.click(dialog.getByRole('button', { name: 'Disable' }))

    await waitFor(() =>
      expect(toast.success).toHaveBeenCalledWith('Users disabled: 2')
    )
    expect(api.post).toHaveBeenCalledWith(
      '/api/verify/session',
      {
        scope: 'admin.user.batch',
        context: { user_ids: [4, 5], action: 'disable', include_linked: false },
      },
      expect.anything()
    )
    expect(sentBatch()).toEqual({
      payload: { ids: [4, 5], action: 'disable', include_linked: false },
      headers: { 'X-Security-Proof': 'batch-proof' },
    })
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('toolbar')).not.toBeInTheDocument()
  })

  it('names the users the server left unchanged and keeps the selection when some are left', async () => {
    const user = await renderUsers()
    await user.click(selectBox(banned))
    await user.click(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Delete',
      })
    )
    batchAnswer = {
      ...nothing,
      failed: [
        { id: 3, username: 'banned', reason: 'forbidden' },
        { id: 9, username: '', reason: 'not_found' },
      ],
      remaining: 7,
    }
    await user.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Delete',
      })
    )

    await waitFor(() =>
      expect(toast.warning).toHaveBeenCalledWith(
        'Not changed: banned (no permission), 9 (not found)'
      )
    )
    expect(toast.warning).toHaveBeenCalledWith(
      expect.stringContaining('Users left: 7')
    )
    expect(toast.success).not.toHaveBeenCalled()
    expect(screen.getByRole('toolbar')).toBeVisible()
  })

  it('keeps the selection with the user when the list order changes', async () => {
    const user = await renderUsers()
    await user.click(selectBox(banned))
    listed = [active, peer, farmer, banned]
    await clients[0].invalidateQueries({ queryKey: ['users'] })
    await waitFor(() =>
      expect(screen.queryByText('released')).not.toBeInTheDocument()
    )

    expect(selectBox(banned)).toBeChecked()
    expect(selectBox(peer)).not.toBeChecked()
  })
})

describe('enabling accounts disabled together', () => {
  async function chooseFromMenu(
    user: ReturnType<typeof userEvent.setup>,
    row: User,
    item: string
  ) {
    await user.click(rowOf(row).getByRole('button', { name: 'Open menu' }))
    await user.click(await screen.findByRole('menuitem', { name: item }))
    return within(await screen.findByRole('alertdialog'))
  }

  it.each([
    { linked: false, answer: { ...nothing, changed: 1 }, message: 1 },
    {
      linked: true,
      answer: { ...nothing, changed: 1, linked_changed: 8 },
      message: 9,
    },
  ])(
    'asks when enabling one user whether to enable the linked ones: $linked',
    async (testCase) => {
      const user = await renderUsers()
      const dialog = await chooseFromMenu(user, farmer, 'Enable')
      const choice = dialog.getByRole('checkbox', {
        name: 'Also enable the accounts disabled together with this user (8)',
      })
      expect(choice).not.toBeChecked()
      if (testCase.linked) await user.click(choice)
      batchAnswer = testCase.answer
      await user.click(dialog.getByRole('button', { name: 'Enable' }))

      await waitFor(() =>
        expect(toast.success).toHaveBeenCalledWith(
          `Users enabled: ${testCase.message}`
        )
      )
      expect(sentBatch()?.payload).toEqual({
        ids: [2],
        action: 'enable',
        include_linked: testCase.linked,
      })
    }
  )

  it('enables the linked accounts of a user that is enabled already', async () => {
    const user = await renderUsers()
    const dialog = await chooseFromMenu(user, released, 'Enable linked users')
    expect(
      dialog.getByText('Enable the accounts disabled together with released?')
    ).toBeVisible()
    expect(dialog.queryByRole('checkbox')).not.toBeInTheDocument()
    expect(dialog.getByText('Accounts still disabled: 2')).toBeVisible()
    await user.click(dialog.getByRole('button', { name: 'Enable' }))

    await waitFor(() =>
      expect(sentBatch()?.payload).toEqual({
        ids: [4],
        action: 'enable',
        include_linked: true,
      })
    )
  })

  it('sends only the disabled users of a mixed selection unless linked accounts are included', async () => {
    const user = await renderUsers()
    await user.click(screen.getByRole('checkbox', { name: 'Select all' }))
    await user.click(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Enable',
      })
    )
    const dialog = within(await screen.findByRole('alertdialog'))
    expect(dialog.getByText('Enable 2 users?')).toBeVisible()
    await user.click(dialog.getByRole('button', { name: 'Enable' }))

    await waitFor(() =>
      expect(sentBatch()?.payload).toEqual({
        ids: [2, 3],
        action: 'enable',
        include_linked: false,
      })
    )
  })

  it('names the one disabled user of a mixed selection and never pauses for the network', async () => {
    const user = await renderUsers()
    await user.click(selectBox(banned))
    await user.click(selectBox(released))
    await user.click(
      within(screen.getByRole('toolbar')).getByRole('button', {
        name: 'Enable',
      })
    )
    const dialog = within(await screen.findByRole('alertdialog'))
    expect(dialog.getByText('Enable banned?')).toBeVisible()
    await user.click(
      dialog.getByRole('checkbox', {
        name: 'Also enable the accounts disabled together with the selected users',
      })
    )
    expect(dialog.getByText('Enable banned?')).toBeVisible()

    // Paused offline, the dialog would stay locked and run on reconnection.
    onlineManager.setOnline(false)
    try {
      await user.click(dialog.getByRole('button', { name: 'Enable' }))
      await waitFor(() =>
        expect(sentBatch()?.payload).toEqual({
          ids: [3, 4],
          action: 'enable',
          include_linked: true,
        })
      )
    } finally {
      onlineManager.setOnline(true)
    }
  })
})
