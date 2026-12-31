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
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { useEffect } from 'react'
import { I18nextProvider } from 'react-i18next'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { channelSchema, type Channel } from '../../types'
import { ChannelsProvider, useChannels } from '../channels-provider'
import { ChannelsTable } from '../channels-table'
import { EditTagDialog } from '../dialogs/edit-tag-dialog'
import { TagBatchEditDialog } from '../dialogs/tag-batch-edit-dialog'

const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { en: { translation: {} } },
  initAsync: false,
})

// jsdom has no animations, which the scroll area of a dialog asks for.
HTMLElement.prototype.getAnimations ??= () => []

/** What the server has stored; a list request returns it. */
let stored: Channel[]
/** Holds back list requests after the first. */
let listGate: Promise<void> | undefined
const clients: QueryClient[] = []

const channel = (id: number, name: string): Channel =>
  channelSchema.parse({
    id,
    name,
    type: 1,
    key: '',
    status: 1,
    created_time: 0,
    test_time: 0,
    response_time: 0,
    balance_updated_time: 0,
    models: 'gpt-4o',
    group: 'default',
    tag: 'team',
    priority: 3,
    weight: 0,
    channel_info: {
      is_multi_key: false,
      multi_key_size: 0,
      multi_key_polling_index: 0,
      multi_key_mode: 'random',
    },
  })

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  localStorage.setItem('channels:view-mode', 'table')
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
  stored = [channel(1, 'first'), channel(2, 'second')]
  listGate = undefined
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/') {
      const items = stored.map((item) => ({ ...item }))
      await listGate
      return {
        data: {
          success: true,
          data: { items, total: items.length, type_counts: {} },
        },
      }
    }
    if (url === '/api/channel/tag/models') {
      return { data: { success: true, data: 'gpt-4o' } }
    }
    return { data: { success: true, data: [] } }
  })
})

afterEach(() => {
  cleanup()
  localStorage.clear()
  clients.splice(0).forEach((client) => client.clear())
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})

function SelectRows() {
  const { setBatchMode } = useChannels()
  useEffect(() => setBatchMode(true), [setBatchMode])
  return null
}

async function renderChannels(selectable = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const channelsRoute = createRoute({
    getParentRoute: () => auth,
    path: 'channels/',
    component: () => (
      <ChannelsProvider>
        {selectable && <SelectRows />}
        <ChannelsTable />
      </ChannelsProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([channelsRoute])]),
    history: createMemoryHistory({ initialEntries: ['/channels/'] }),
  })
  await router.load()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
}

/** The priority or weight cell of a row, by the value it shows. */
const spinner = (row: HTMLElement, index: 0 | 1) =>
  row.querySelectorAll<HTMLElement>('[data-slot="numeric-spinner-value"]')[
    index
  ]
const rowOf = async (name: string) =>
  (await screen.findByText(name)).closest('tr') as HTMLElement

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((settle) => {
    resolve = settle
  })
  return { promise, resolve }
}

it('shows an entered priority while it is saved and afterwards, although the list reloads slowly', async () => {
  const user = userEvent.setup()
  await renderChannels()
  const answer = deferred<unknown>()
  vi.spyOn(api, 'put').mockReturnValue(answer.promise as never)
  const success = vi.spyOn(toast, 'success')
  const row = await rowOf('first')

  await user.click(spinner(row, 0))
  await user.keyboard('9{Enter}')

  expect(spinner(row, 0)).toHaveTextContent('9')
  listGate = new Promise(() => {})
  answer.resolve({ data: { success: true } })
  await waitFor(() => expect(success).toHaveBeenCalledOnce())
  expect(spinner(row, 0)).toHaveTextContent('9')

  // The next change need not wait for the list.
  expect(screen.getByRole('button', { name: 'Refresh' })).toHaveAttribute(
    'aria-busy',
    'true'
  )
  expect(row.closest('.pointer-events-none')).toBeNull()
})

it('shows the stored priority again when a new one could not be saved', async () => {
  const user = userEvent.setup()
  await renderChannels()
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: false, message: 'database busy' },
  })
  const error = vi.spyOn(toast, 'error')
  const row = await rowOf('first')

  await user.click(within(row).getAllByRole('button', { name: 'Increment' })[0])
  expect(spinner(row, 0)).toHaveTextContent('4')
  // Leaving the cell saves at once.
  spinner(row, 0).focus()
  await user.tab()

  await waitFor(() => expect(error).toHaveBeenCalledWith('database busy'))
  await waitFor(() => expect(spinner(row, 0)).toHaveTextContent('3'))
})

it('shows the stored priority of a tag again when its change is not confirmed', async () => {
  localStorage.setItem('enable-tag-mode', 'true')
  const user = userEvent.setup()
  await renderChannels()
  const put = vi.spyOn(api, 'put')
  const row = (await screen.findAllByText('team'))[0].closest(
    'tr'
  ) as HTMLElement
  expect(within(row).getByText('Enabled (2/2)')).toBeInTheDocument()

  await user.click(within(row).getAllByRole('button', { name: 'Increment' })[0])
  await user.click(await screen.findByRole('button', { name: 'Cancel' }))

  await waitFor(() => expect(spinner(row, 0)).toHaveTextContent('3'))
  expect(put).not.toHaveBeenCalled()
})

it('keeps the header above the actions of the rows that scroll under it', async () => {
  await renderChannels()
  const row = await rowOf('first')

  expect(row.lastElementChild).toHaveClass('sticky', 'z-10')
  expect(row.closest('table')?.tHead).toHaveClass('sticky', 'z-20')
})

it('takes no second batch action while the first is being saved', async () => {
  const user = userEvent.setup()
  await renderChannels(true)
  const answer = deferred<unknown>()
  const post = vi.spyOn(api, 'post').mockReturnValue(answer.promise as never)
  for (const name of ['first', 'second']) {
    await user.click(within(await rowOf(name)).getByRole('checkbox'))
  }

  const disable = screen.getByRole('button', {
    name: 'Disable selected channels',
  })
  await user.click(disable)

  for (const name of [
    'Disable selected channels',
    'Enable selected channels',
    'Set tag for selected channels',
    'Delete selected channels',
  ]) {
    expect(screen.getByRole('button', { name })).toBeDisabled()
  }
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/channel/status/batch',
    { ids: [1, 2], status: 2 },
    expect.anything()
  )
  answer.resolve({ data: { success: false, message: 'database busy' } })
  await waitFor(() => expect(disable).toBeEnabled())
})

it('has the batch actions on a phone too', async () => {
  const original = window.matchMedia
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
    ...original(query),
    matches: query.includes('max-width'),
  }))
  const user = userEvent.setup()
  await renderChannels(true)

  await user.click(
    (await screen.findAllByRole('checkbox', { name: 'Select row' }))[0]
  )

  expect(
    screen.getByRole('button', { name: 'Disable selected channels' })
  ).toBeEnabled()
})

function OpenOnTag(props: { dialog: typeof EditTagDialog }) {
  const { setCurrentTag } = useChannels()
  useEffect(() => setCurrentTag('team'), [setCurrentTag])
  return <props.dialog open onOpenChange={() => {}} />
}

async function openTagDialog(dialog: typeof EditTagDialog) {
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const client = new QueryClient()
  clients.push(client)
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <ChannelsProvider>
          <OpenOnTag dialog={dialog} />
        </ChannelsProvider>
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { name: await screen.findByDisplayValue('team'), put }
}

describe.each([
  ['Edit Tag', EditTagDialog],
  ['Batch Edit', TagBatchEditDialog],
])('%s', (_, TagDialog) => {
  it('takes the tag off when its name is left empty', async () => {
    const user = userEvent.setup()
    const { name, put } = await openTagDialog(TagDialog)

    await user.clear(name)
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledOnce())
    expect(put.mock.calls[0][1]).toMatchObject({ tag: 'team', new_tag: '' })
  })

  it('leaves the models of the channels alone when only the name is changed', async () => {
    const user = userEvent.setup()
    const { name, put } = await openTagDialog(TagDialog)
    await screen.findByText(/^gpt-4o/)

    await user.type(name, '-2')
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledOnce())
    expect(put.mock.calls[0][1]).toEqual({ tag: 'team', new_tag: 'team-2' })
  })
})

it.each([
  ['Edit Tag', EditTagDialog, 'Custom model (comma-separated)', 'o3{Enter}'],
  [
    'Batch Edit',
    TagBatchEditDialog,
    'Comma-separated model names (leave empty to keep current)',
    ',o3',
  ],
])(
  '%s gives every channel the models that were changed in it',
  async (_, TagDialog, field, text) => {
    const user = userEvent.setup()
    const { put } = await openTagDialog(TagDialog)

    await user.type(await screen.findByPlaceholderText(field), text)
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(put).toHaveBeenCalledOnce())
    expect(put.mock.calls[0][1]).toEqual({ tag: 'team', models: 'gpt-4o,o3' })
  }
)
