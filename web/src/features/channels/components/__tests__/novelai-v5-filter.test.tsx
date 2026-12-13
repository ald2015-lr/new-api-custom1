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
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CHANNEL_TYPE_NOVELAI } from '../../constants'
import { channelSchema, type Channel, type NovelAIUsage } from '../../types'
import { ChannelsPrimaryButtons } from '../channels-primary-buttons'
import { ChannelsProvider, useChannels } from '../channels-provider'
import { ChannelsTable } from '../channels-table'

// How the channels page wires the NovelAI V5 banner and filter into the
// channel list: the URL, the list request, the toolbar and drag mode.

const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { en: { translation: {} } },
  initAsync: false,
})
const clients: QueryClient[] = []

const usage: NovelAIUsage = {
  channels: 2,
  keys: 3,
  used_up_channels: 1,
  used_up_keys: 1,
  low_channels: 0,
  low_keys: 0,
  inactive_channels: 0,
  inactive_keys: 0,
  unknown_keys: 0,
  read_failed_channels: 0,
  read_failed_keys: 0,
  unread_keys: 0,
  anlas_low_keys: 0,
  stale_attention_keys: 0,
  thresholds: {
    free_margin_percent: 2,
    low_percent: 10,
    stale_hours: 6,
    anlas_low_below: 30,
  },
}

function novelAIChannel(): Channel {
  return channelSchema.parse({
    id: 64,
    type: CHANNEL_TYPE_NOVELAI,
    key: '',
    name: 'nai-pool',
    status: 1,
    created_time: 1,
    test_time: 0,
    response_time: 0,
    balance_updated_time: 0,
    priority: 0,
  })
}

// The drag mode toggle renders into the page's action bar.
function PriorityActions() {
  const { setPriorityActionContainer } = useChannels()
  return <div ref={setPriorityActionContainer} />
}

type ListParams = Record<string, unknown>

async function renderChannelsPage(
  initialEntry: string,
  typeCounts: Record<string, number> = { [CHANNEL_TYPE_NOVELAI]: 1 },
  options: { header?: boolean } = {}
) {
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/' || url === '/api/channel/search') {
      return {
        data: {
          success: true,
          data: {
            items: [novelAIChannel()],
            // Enough for a second page.
            total: 50,
            type_counts: typeCounts,
          },
        },
      }
    }
    if (url === '/api/channel/novelai_usage') {
      return { data: { success: true, message: '', data: usage } }
    }
    return { data: { success: true, data: [] } }
  })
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
        {options.header && (
          <header>
            <ChannelsPrimaryButtons />
          </header>
        )}
        <PriorityActions />
        <ChannelsTable />
      </ChannelsProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([channelsRoute])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  await router.load()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
  expect((await screen.findAllByText('nai-pool')).length).toBeGreaterThan(0)
  const listCalls = () =>
    get.mock.calls
      .filter(([url]) => url === '/api/channel/')
      .map(([, config]) => (config?.params ?? {}) as ListParams)
  const usageCalls = () =>
    get.mock.calls.filter(([url]) => url === '/api/channel/novelai_usage')
  const search = () => router.state.location.search as Record<string, unknown>
  return { listCalls, usageCalls, search }
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
})

afterEach(() => {
  cleanup()
  localStorage.clear()
  clients.splice(0).forEach((client) => client.clear())
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})

test('the banner lists the first page of the channels needing attention, then all channels again', async () => {
  const user = userEvent.setup()
  const page = await renderChannelsPage('/channels/?page=2')
  expect(page.listCalls()[0]).toMatchObject({ p: 2 })
  expect(page.listCalls()[0].novelai_v5).toBeUndefined()

  await user.click(
    await screen.findByRole('button', { name: 'Show these channels' })
  )

  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({
      p: 1,
      novelai_v5: 'attention',
    })
  )
  expect(page.search().v5).toEqual(['attention'])
  expect(page.search().page).toBeUndefined()

  await user.click(
    await screen.findByRole('button', { name: 'Show all channels' })
  )

  await waitFor(() =>
    expect(page.listCalls().at(-1)?.novelai_v5).toBeUndefined()
  )
  expect(page.search().v5).toBeUndefined()
})

test('the banner drops a saved Disabled status filter, under which it would list nothing', async () => {
  localStorage.setItem('channel-status-filter', 'disabled')
  const user = userEvent.setup()
  const page = await renderChannelsPage('/channels/')
  expect(page.listCalls()[0]).toMatchObject({ status: 'disabled' })

  await user.click(
    await screen.findByRole('button', { name: 'Show these channels' })
  )

  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({ novelai_v5: 'attention' })
  )
  expect(page.listCalls().at(-1)?.status).toBeUndefined()
  expect(localStorage.getItem('channel-status-filter')).toBe('all')
})

test('the banner keeps an Enabled status filter', async () => {
  localStorage.setItem('channel-status-filter', 'enabled')
  const user = userEvent.setup()
  const page = await renderChannelsPage('/channels/')

  await user.click(
    await screen.findByRole('button', { name: 'Show these channels' })
  )

  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({
      novelai_v5: 'attention',
      status: 'enabled',
    })
  )
})

test('the V5 filter in the URL filters the list request in urgency order', async () => {
  const page = await renderChannelsPage('/channels/?v5=%5B%22used_up%22%5D')

  expect(page.listCalls()[0]).toMatchObject({ novelai_v5: 'used_up' })
  expect(page.listCalls()[0].sort_by).toBeUndefined()
})

test('the channels needing attention list in urgency order until another sort is picked', async () => {
  const user = userEvent.setup()
  const page = await renderChannelsPage('/channels/', undefined, {
    header: true,
  })
  expect(page.listCalls()[0]).toMatchObject({ sort_by: 'priority' })
  // The sort options, once shown, gain the urgency order with the filter.
  await user.click(screen.getByRole('combobox', { name: 'Sort channels by' }))
  await screen.findByRole('option', { name: /^Priority$/ })
  await user.keyboard('{Escape}')

  await user.click(
    await screen.findByRole('button', { name: 'Show these channels' })
  )

  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({ novelai_v5: 'attention' })
  )
  expect(page.listCalls().at(-1)?.sort_by).toBeUndefined()
  const sort = screen.getByRole('combobox', { name: 'Sort channels by' })
  expect(sort).toHaveTextContent('V5 urgency')
  expect(screen.getByRole('button', { name: 'Drag mode' })).toBeDisabled()

  await user.click(sort)
  await user.click(await screen.findByRole('option', { name: /^Name$/ }))
  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({
      novelai_v5: 'attention',
      sort_by: 'name',
    })
  )

  await user.click(screen.getByRole('button', { name: 'Show all channels' }))
  await waitFor(() =>
    expect(page.listCalls().at(-1)?.novelai_v5).toBeUndefined()
  )
  expect(page.listCalls().at(-1)).toMatchObject({ sort_by: 'name' })
  expect(
    screen.getByRole('combobox', { name: 'Sort channels by' })
  ).toHaveTextContent('Name')

  await user.click(
    await screen.findByRole('button', { name: 'Show these channels' })
  )
  await waitFor(() =>
    expect(page.listCalls().at(-1)).toMatchObject({ novelai_v5: 'attention' })
  )
  expect(page.listCalls().at(-1)?.sort_by).toBeUndefined()
})

test('the urgency order is offered only while the V5 filter is on', async () => {
  const user = userEvent.setup()
  await renderChannelsPage('/channels/', undefined, { header: true })

  await user.click(screen.getByRole('combobox', { name: 'Sort channels by' }))

  expect(
    await screen.findByRole('option', { name: /^Priority$/ })
  ).toBeInTheDocument()
  expect(
    screen.queryByRole('option', { name: 'V5 urgency' })
  ).not.toBeInTheDocument()
})

test('the toolbar offers the V5 filter only with NovelAI channels listed or the filter on', async () => {
  const withoutNovelAI = await renderChannelsPage('/channels/', { 1: 2 })
  expect(withoutNovelAI.listCalls()).toHaveLength(1)
  expect(
    screen.queryByRole('button', { name: /V5 allowance/ })
  ).not.toBeInTheDocument()
  cleanup()

  await renderChannelsPage('/channels/')
  expect(
    await screen.findByRole('button', { name: /V5 allowance/ })
  ).toBeInTheDocument()
  cleanup()

  await renderChannelsPage('/channels/?v5=%5B%22low%22%5D', { 1: 2 })
  expect(
    await screen.findByRole('button', { name: /V5 allowance/ })
  ).toBeInTheDocument()
})

test('the banner is asked again each time the channel list is refetched', async () => {
  const user = userEvent.setup()
  const page = await renderChannelsPage('/channels/')
  await waitFor(() => expect(page.usageCalls()).toHaveLength(1))

  await user.click(screen.getByRole('button', { name: 'Refresh' }))

  await waitFor(() => expect(page.usageCalls()).toHaveLength(2))
})
