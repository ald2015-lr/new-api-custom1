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
import { QueryClientProvider } from '@tanstack/react-query'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { formatTimestampToDate } from '@/lib/format'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import type {
  RequestDetail,
  RequestDetailPage,
  RequestDetailSummary,
  RequestDetailUser,
} from '../../types'
import { LazyUserRequestDetailsDialog } from '../lazy-request-detail-dialogs'

const SINCE = 1_798_000_000

const recorded: RequestDetailUser = {
  user_id: 7,
  username: 'customer',
  enabled: true,
  enabled_at: SINCE,
  records: 2,
  latest_at: SINCE + 60,
}

function record(
  id: number,
  fields: Partial<RequestDetailSummary> = {}
): RequestDetailSummary {
  return {
    id,
    user_id: 7,
    username: 'customer',
    request_id: `request-${id}`,
    created_at: SINCE + id,
    method: 'POST',
    path: '/v1/chat/completions',
    user_agent: 'client/1.0',
    token_id: 3,
    token_name: 'main key',
    model_name: `model-${id}`,
    channel_id: 5,
    channel_type: 1,
    channel_name: 'First channel',
    status_code: 200,
    is_stream: false,
    duration_ms: 5840,
    quota: 20_680,
    prompt_tokens: 29_552,
    completion_tokens: 442,
    billed: true,
    request_type: 'application/json',
    response_type: 'application/json',
    request_size: 20,
    response_size: 20,
    request_truncated: false,
    response_truncated: false,
    ...fields,
  }
}

const refused = record(1, {
  model_name: 'model-gone',
  channel_id: 0,
  channel_type: 0,
  channel_name: '',
  status_code: 503,
  billed: false,
  quota: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
})

type ListParams = { before: number; model: string; status: string }
type Server = {
  users: RequestDetailUser[]
  /** The answer to the list, from its parameters */
  list: (params: ListParams) => RequestDetailPage
}

/** Opens the dialog of user 7; `server` can be changed during the test. */
async function openDialog(role: number, state: Partial<Server> = {}) {
  const server: Server = {
    users: [recorded],
    list: () => ({ items: [record(2), refused], next: 0 }),
    ...state,
  }
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'operator',
    role,
    permissions: { admin_permissions: { request_detail: { read: true } } },
  })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    if (url === '/api/request_details/users') {
      return { data: { success: true, data: server.users } }
    }
    if (url === '/api/request_details') {
      return {
        data: {
          success: true,
          data: server.list(config?.params as ListParams),
        },
      }
    }
    const found = [record(2), refused].find(({ id }) => url.endsWith(`/${id}`))
    const data: RequestDetail = {
      ...(found ?? record(9)),
      request: '{"model":"asked"}',
      response: '{"answer":"given"}',
    }
    return { data: { success: true, data } }
  })
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <LazyUserRequestDetailsDialog
        user={{ id: 7, username: 'customer' }}
        onClose={() => undefined}
      />
    </QueryClientProvider>
  )
  const dialog = await screen.findByRole('dialog', { name: 'Detailed logs' })
  expect(dialog).toHaveAccessibleDescription('customer (ID: 7)')
  const lists = () =>
    get.mock.calls
      .filter(([url]) => url === '/api/request_details')
      .map(([, config]) => config?.params)
  return {
    server,
    lists,
    get,
    dialog: within(dialog),
    user: userEvent.setup(),
  }
}

const entries = async () =>
  within(await screen.findByRole('list', { name: 'Requests' })).getAllByRole(
    'listitem'
  )

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
})

describe('the switch', () => {
  it('says what it does and turns the detailed logs on', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN, {
      users: [],
      list: () => ({ items: [], next: 0 }),
    })
    const control = await page.dialog.findByRole('switch', {
      name: 'Save detailed logs of this user',
    })
    expect(control).not.toBeChecked()
    expect(control).toHaveAccessibleDescription(/deleted after 7 days/)
    expect(await page.dialog.findByText('Nothing saved yet')).toBeVisible()

    const on = { ...recorded, records: 0, latest_at: 0 }
    const put = vi.spyOn(api, 'put').mockImplementation(async () => {
      page.server.users = [on]
      return { data: { success: true, data: on } }
    })
    await page.user.click(control)

    expect(put).toHaveBeenCalledWith('/api/request_details/users/7', {
      enabled: true,
    })
    await waitFor(() => expect(control).toBeChecked())
    expect(
      page.dialog.getByText(`On since ${formatTimestampToDate(SINCE)}`)
    ).toBeVisible()
    expect(
      await page.dialog.findByText('Waiting for the first request')
    ).toBeVisible()
    // Nothing to delete yet, and no count in place of the button.
    expect(
      page.dialog.queryByRole('button', { name: 'Delete saved logs' })
    ).toBeNull()
    expect(page.dialog.queryByText('0')).toBeNull()
  })

  it.each([
    [
      'refuses it',
      async () => ({
        data: { success: false, message: 'User does not exist' },
      }),
      'User does not exist',
    ],
    [
      'does not answer',
      async () => {
        throw new Error('Network Error')
      },
      'Network Error',
    ],
  ])('stays as it was when the server %s', async (_, answer, message) => {
    const page = await openDialog(ROLE.SUPER_ADMIN)
    const failed = vi.spyOn(toast, 'error').mockReturnValue('toast')
    vi.spyOn(api, 'put').mockImplementation(answer)
    const control = await page.dialog.findByRole('switch')
    expect(control).toBeChecked()

    await page.user.click(control)

    await waitFor(() => expect(failed).toHaveBeenCalledWith(message))
    expect(control).toBeChecked()
    expect(control).toBeEnabled()
  })
})

describe('the list of requests', () => {
  it('names time, model, status, duration, tokens, cost and key, and a dash without a charge', async () => {
    await openDialog(ROLE.SUPER_ADMIN)
    const [first, second] = await entries()

    expect(first).toHaveTextContent(
      `model-2200${formatTimestampToDate(SINCE + 2)}`
    )
    expect(first).toHaveTextContent(
      'Duration5,840 msInput29,552Output442Cost$0.04136API Keymain key'
    )
    expect(second).toHaveTextContent('model-gone503')
    expect(second).toHaveTextContent('Input—Output—Cost—')
  })

  it('is filtered by model and by failed requests, and read again', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN)
    await entries()
    expect(page.lists()).toEqual([
      { user_id: 7, before: 0, limit: 50, model: '', status: '' },
    ])
    page.server.list = () => ({ items: [], next: 0 })

    await page.user.click(page.dialog.getByRole('tab', { name: 'Failed' }))
    await page.user.type(
      page.dialog.getByRole('searchbox', { name: 'Filter by model name' }),
      ' gone '
    )

    expect(await page.dialog.findByText('No matches found')).toBeVisible()
    await waitFor(() =>
      expect(page.lists().at(-1)).toMatchObject({
        model: 'gone',
        status: 'error',
      })
    )
    page.server.list = () => ({ items: [refused], next: 0 })
    const refresh = page.dialog.getByRole('button', { name: 'Refresh' })
    await waitFor(() => expect(refresh).toBeEnabled())
    await page.user.click(refresh)
    expect(await entries()).toHaveLength(1)
  })

  it('goes on after the last request of the page before', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN, {
      list: ({ before }) =>
        before === 0
          ? { items: [record(9), record(8)], next: 8 }
          : { items: [record(4)], next: 0 },
    })
    expect(await entries()).toHaveLength(2)

    await page.user.click(
      page.dialog.getByRole('button', { name: 'Load more' })
    )

    await waitFor(async () => expect(await entries()).toHaveLength(3))
    expect(page.lists().at(-1)).toMatchObject({ before: 8 })
    expect(page.dialog.queryByRole('button', { name: 'Load more' })).toBeNull()
  })

  it('says why it could not be loaded, and tries again', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN, {
      list: () => {
        throw Object.assign(new Error('refused'), {
          isAxiosError: true,
          response: {
            status: 400,
            data: { success: false, message: 'Reading failed' },
          },
        })
      },
    })
    expect(await page.dialog.findByText('Reading failed')).toBeVisible()
    page.server.list = () => ({ items: [record(2)], next: 0 })
    await page.user.click(page.dialog.getByRole('button', { name: 'Retry' }))
    expect(await entries()).toHaveLength(1)
  })

  it('opens a request with its figures, details and both texts', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN)
    await entries()
    await page.user.click(page.dialog.getByRole('button', { name: 'model-2' }))

    const shown = await screen.findByRole('dialog', { name: /model-2$/ })
    expect(shown).toHaveAccessibleName(/First channel ?model-2$/)
    expect(shown).toHaveTextContent('Cost$0.04136')
    expect(shown).toHaveTextContent('Duration5,840 ms')
    expect(shown).toHaveTextContent('Input Tokens29,552Output Tokens442')
    expect(shown).toHaveTextContent('POST /v1/chat/completions')
    expect(shown).toHaveTextContent('request-2')
    expect(
      within(shown).getByRole('region', { name: 'Content: Request' })
    ).toHaveTextContent('{"model":"asked"}')
    expect(within(shown).getByText('HTTP 200')).toBeVisible()
    expect(
      within(shown).getByRole('region', { name: 'Content: Response' })
    ).toHaveTextContent('{"answer":"given"}')
  })

  it('names only the model of a request that reached no channel', async () => {
    const page = await openDialog(ROLE.SUPER_ADMIN)
    await entries()
    await page.user.click(
      page.dialog.getByRole('button', { name: 'model-gone' })
    )
    const shown = await screen.findByRole('dialog', { name: 'model-gone' })
    expect(shown).toHaveTextContent('Cost—')
    expect(shown).toHaveTextContent('Input Tokens—Output Tokens—')
    expect(within(shown).getByText('HTTP 503')).toBeVisible()
  })
})

it('deletes the saved requests once that is confirmed', async () => {
  const page = await openDialog(ROLE.SUPER_ADMIN)
  await entries()
  const done = vi.spyOn(toast, 'success').mockReturnValue('toast')
  const remove = vi.spyOn(api, 'post').mockImplementation(async () => {
    page.server.users = [{ ...recorded, records: 0, latest_at: 0 }]
    page.server.list = () => ({ items: [], next: 0 })
    return { data: { success: true, data: { deleted: 2 } } }
  })
  await page.user.click(
    page.dialog.getByRole('button', { name: 'Delete saved logs' })
  )
  const question = await screen.findByRole('alertdialog', {
    name: 'Delete the saved logs of customer?',
  })
  expect(remove).not.toHaveBeenCalled()

  await page.user.click(
    within(question).getByRole('button', { name: 'Delete' })
  )

  await waitFor(() =>
    expect(done).toHaveBeenCalledWith('Deleted detailed logs: 2')
  )
  expect(remove).toHaveBeenCalledWith(
    '/api/request_details/users/7/records/delete'
  )
  expect(
    await page.dialog.findByText('Waiting for the first request')
  ).toBeVisible()
  expect(page.dialog.getByRole('switch', { hidden: true })).toBeChecked()
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
  expect(
    page.dialog.queryByRole('button', { name: 'Delete saved logs' })
  ).toBeNull()
})

it.each([
  [true, `Detailed logs are on since ${formatTimestampToDate(SINCE)}.`],
  [false, 'Detailed logs are off. New requests are not saved.'],
])(
  'an administrator reads the requests and the state in words (on=%s), and changes nothing',
  async (enabled, words) => {
    const page = await openDialog(ROLE.ADMIN, {
      users: [{ ...recorded, enabled, enabled_at: enabled ? SINCE : 0 }],
    })
    expect(await entries()).toHaveLength(2)
    expect(page.dialog.getByText(words)).toBeVisible()
    expect(page.dialog.queryByRole('switch')).toBeNull()
    expect(
      page.dialog.queryByRole('button', { name: 'Delete saved logs' })
    ).toBeNull()
  }
)
