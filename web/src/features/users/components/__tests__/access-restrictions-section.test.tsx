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
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import type { User, UserAccessRestrictions } from '../../types'
import { UsersMutateDrawer } from '../users-mutate-drawer'
import { UsersProvider } from '../users-provider'

const ENABLED_MODELS = [
  'claude-3-5-sonnet-20241022',
  'gpt-4o',
  'anthropic/claude-3-opus',
]

function managedUser(
  group: string,
  restrictions?: UserAccessRestrictions
): User {
  return {
    id: 7,
    username: 'restricted-user',
    display_name: 'Restricted user',
    role: 1,
    status: 1,
    quota: 0,
    used_quota: 0,
    request_count: 0,
    group,
    access_restrictions: restrictions,
  }
}

const ROOT: AuthUser = { id: 1, username: 'root', role: 100 }

function renderDrawer(
  target: User,
  operator: AuthUser = ROOT,
  options: {
    groupsUnavailable?: boolean
    onOpenChange?: (open: boolean) => void
  } = {}
) {
  useAuthStore.getState().auth.setUser(operator)
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/group/') {
      if (options.groupsUnavailable) throw new Error('groups unavailable')
      return {
        data: { success: true, data: ['default', 'vip', 'svip', 'auto'] },
      }
    }
    if (url === '/api/authz/catalog') {
      return { data: { success: true, data: { resources: [], roles: [] } } }
    }
    if (url === '/api/channel/models_enabled') {
      return { data: { success: true, data: ENABLED_MODELS } }
    }
    if (url === `/api/user/${target.id}`) {
      return { data: { success: true, data: target } }
    }
    throw new Error(`unexpected GET ${url}`)
  })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true, message: '' } })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <UsersMutateDrawer
          open
          onOpenChange={options.onOpenChange ?? (() => undefined)}
          currentRow={target}
        />
      </UsersProvider>
    </QueryClientProvider>
  )
  return { get, put }
}

async function saveAndReadPayload(put: ReturnType<typeof vi.spyOn>) {
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
  return put.mock.calls[0][1] as Record<string, unknown>
}

afterEach(() => {
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

it('shows the stored restrictions and explains entries that do not apply', async () => {
  renderDrawer(
    managedUser('vip', {
      denied_groups: ['vip', 'retired'],
      denied_models: ['claude'],
    })
  )

  const section = (
    await screen.findByRole('heading', { name: 'Usage restrictions' })
  ).closest('section') as HTMLElement
  expect(within(section).getByText('claude')).toBeInTheDocument()
  expect(
    within(section).getByText('vip: Current group of the user, not in effect')
  ).toBeInTheDocument()
  expect(
    within(section).getByText('retired: Group no longer exists')
  ).toBeInTheDocument()
})

it('offers neither the user’s own group nor auto as a group to deny', async () => {
  renderDrawer(managedUser('vip', { denied_groups: [], denied_models: [] }))

  await userEvent.click(
    await screen.findByRole('combobox', { name: 'Denied groups' })
  )

  const options = (await screen.findAllByRole('option')).map(
    (option) => option.textContent
  )
  expect(options).toEqual(['default', 'svip'])
})

it('sends the edited restrictions with the update', async () => {
  const { put } = renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['claude'] })
  )

  await userEvent.click(
    await screen.findByRole('combobox', { name: 'Denied groups' })
  )
  await userEvent.click(await screen.findByRole('option', { name: 'svip' }))
  await userEvent.keyboard('{Escape}')
  await userEvent.type(
    screen.getByRole('textbox', { name: 'Denied models' }),
    'gemini{Enter}'
  )

  const payload = await saveAndReadPayload(put)
  expect(payload).toMatchObject({
    id: 7,
    access_restrictions: {
      denied_groups: ['svip'],
      denied_models: ['claude', 'gemini'],
    },
  })
})

it('saves a model rule that was typed but not confirmed with Enter', async () => {
  const { put } = renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['gpt-4*'] })
  )

  await userEvent.type(
    await screen.findByRole('textbox', { name: 'Denied models' }),
    'claude'
  )

  const payload = await saveAndReadPayload(put)
  expect(payload).toMatchObject({
    access_restrictions: {
      denied_groups: [],
      denied_models: ['gpt-4*', 'claude'],
    },
  })
})

it('keeps the denied groups when Escape is pressed in their field and lets it close the drawer', async () => {
  const onOpenChange = vi.fn()
  const { put } = renderDrawer(
    managedUser('default', { denied_groups: ['vip'], denied_models: [] }),
    ROOT,
    { onOpenChange }
  )

  const groupsInput = await screen.findByRole('combobox', {
    name: 'Denied groups',
  })
  groupsInput.focus()
  await userEvent.keyboard('{Escape}')

  expect(onOpenChange).toHaveBeenCalledWith(false)
  const section = screen
    .getByRole('heading', { name: 'Usage restrictions' })
    .closest('section') as HTMLElement
  expect(within(section).getByText('vip')).toBeInTheDocument()
  const payload = await saveAndReadPayload(put)
  expect(payload).not.toHaveProperty('access_restrictions')
})

it('does not call stored groups missing while the group list is unavailable', async () => {
  renderDrawer(
    managedUser('vip', { denied_groups: ['vip', 'svip'], denied_models: [] }),
    ROOT,
    { groupsUnavailable: true }
  )

  const section = (
    await screen.findByRole('heading', { name: 'Usage restrictions' })
  ).closest('section') as HTMLElement
  expect(within(section).getByText('svip')).toBeInTheDocument()
  expect(
    within(section).getByText('vip: Current group of the user, not in effect')
  ).toBeInTheDocument()
  expect(
    within(section).queryByText(/Group no longer exists/)
  ).not.toBeInTheDocument()
})

it('rewrites restrictions that block every model even when they are unchanged', async () => {
  const { put } = renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['*'] })
  )

  const displayName = await screen.findByDisplayValue('Restricted user')
  await screen.findByRole('heading', { name: 'Usage restrictions' })
  await userEvent.type(displayName, ' 2')

  const payload = await saveAndReadPayload(put)
  expect(payload).toMatchObject({
    display_name: 'Restricted user 2',
    access_restrictions: { denied_groups: [], denied_models: ['*'] },
  })
})

it('does not resend unchanged restrictions when other fields are saved', async () => {
  const { put } = renderDrawer(
    managedUser('default', {
      denied_groups: ['vip'],
      denied_models: ['claude'],
    })
  )

  const displayName = await screen.findByDisplayValue('Restricted user')
  await screen.findByRole('heading', { name: 'Usage restrictions' })
  await userEvent.clear(displayName)
  await userEvent.type(displayName, 'Renamed')

  const payload = await saveAndReadPayload(put)
  expect(payload).toMatchObject({ id: 7, display_name: 'Renamed' })
  expect(payload).not.toHaveProperty('access_restrictions')
})

it('hides the section and never sends restrictions for a user loaded without them', async () => {
  const { put } = renderDrawer(managedUser('default'))

  await screen.findByDisplayValue('Restricted user')
  expect(
    screen.queryByRole('heading', { name: 'Usage restrictions' })
  ).not.toBeInTheDocument()

  const payload = await saveAndReadPayload(put)
  expect(payload).not.toHaveProperty('access_restrictions')
})

it('previews which enabled models the rules block', async () => {
  renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['claude'] })
  )

  expect(
    await screen.findByText('These rules block 2 models')
  ).toBeInTheDocument()
  const toggle = screen.getByRole('button', { name: 'Show blocked models' })
  await userEvent.click(toggle)

  expect(
    screen.getByRole('button', { name: 'Hide blocked models' })
  ).toHaveAttribute('aria-expanded', 'true')
  const list = screen.getByRole('list', { name: 'These rules block 2 models' })
  expect(
    within(list)
      .getAllByRole('listitem')
      .map((item) => item.textContent)
  ).toEqual(['claude-3-5-sonnet-20241022', 'anthropic/claude-3-opus'])
})

it('neither loads nor shows the preview while there are no model rules', async () => {
  const { get } = renderDrawer(
    managedUser('default', { denied_groups: ['vip'], denied_models: [] })
  )

  await screen.findByRole('heading', { name: 'Usage restrictions' })
  expect(screen.queryByText(/These rules block/)).not.toBeInTheDocument()
  expect(get).not.toHaveBeenCalledWith('/api/channel/models_enabled')
})

it('hides the preview from an administrator who cannot read channels', async () => {
  const { get } = renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['claude'] }),
    {
      id: 3,
      username: 'admin',
      role: 10,
      permissions: { admin_permissions: { channel: { read: false } } },
    } as AuthUser
  )

  await screen.findByRole('heading', { name: 'Usage restrictions' })
  expect(screen.queryByText(/These rules block/)).not.toBeInTheDocument()
  expect(get).not.toHaveBeenCalledWith('/api/channel/models_enabled')
})

it('warns that a rule made only of * blocks every model', async () => {
  renderDrawer(
    managedUser('default', { denied_groups: [], denied_models: ['*'] })
  )

  expect(await screen.findByRole('alert')).toHaveTextContent(
    'This blocks every model'
  )
})
