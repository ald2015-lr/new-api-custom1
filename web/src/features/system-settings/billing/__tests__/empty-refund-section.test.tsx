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
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type {
  AllRefundsPage,
  RefundOverview,
  RefundRecord,
} from '@/features/empty-refund/types'
import { api } from '@/lib/api'
import { formatTimestampToDate } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { EmptyRefundSection } from '../empty-refund-section'

const startTime = 1790424000

const defaults = {
  enabled: false,
  daily_limit_quota: 150000000,
  max_days: 90,
  start_time: 0,
  refund_refused: true,
  refund_aborted: false,
  aborted_wait_seconds: 30,
  excluded_models: '',
}

const reader = {
  user_id: 5,
  username: 'reader',
  refund_count: 9,
  log_count: 700,
  quota: 4000000,
  used_before_refunds: 5000000,
}

const nothing = { user_count: 0, refund_count: 0, log_count: 0, quota: 0 }

const overview: RefundOverview = {
  site: {
    today: { user_count: 1, refund_count: 2, log_count: 3, quota: 500000 },
    total: {
      user_count: 40,
      refund_count: 60,
      log_count: 1200,
      quota: 5000000,
    },
    top_users: [reader],
    top_users_30_days: [
      { ...reader, log_count: 30, quota: 1000000 },
      {
        ...reader,
        user_id: 6,
        username: '',
        log_count: 20,
        quota: 500000,
        used_before_refunds: null,
      },
    ],
  },
  imported: {
    total: {
      user_count: 2,
      refund_count: 7,
      log_count: 9000,
      quota: 50000000,
    },
    last_at: startTime,
    top_users: [{ ...reader, log_count: 8000, quota: 45000000 }],
  },
}

const siteOnly: RefundOverview = {
  ...overview,
  imported: { total: nothing, last_at: 0, top_users: [] },
}

const refund: RefundRecord = {
  id: 10,
  user_id: 5,
  username: 'reader',
  status: 'granted',
  quota: 500000,
  log_count: 3,
  created_at: startTime,
  revoked_at: 0,
  imported: false,
}

const refunds: RefundRecord[] = [
  refund,
  { ...refund, id: 9, status: 'revoked', revoked_at: startTime + 60 },
  { ...refund, id: 8, imported: true, code_usable: true },
  { ...refund, id: 7, imported: true },
]

const sums: AllRefundsPage['sums'] = {
  site: { refund_count: 1, log_count: 3, quota: 500000 },
  imported: { refund_count: 2, log_count: 1006, quota: 1000000 },
  revoked: { refund_count: 1, log_count: 3, quota: 500000 },
}

let client: QueryClient
/** What the server answers. */
let answers: { overview: RefundOverview; list: Partial<AllRefundsPage> }

function Fixture(props: { defaults?: Partial<typeof defaults> }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <EmptyRefundSection
          defaultValues={{
            empty_refund_setting: { ...defaults, ...props.defaults },
          }}
        />
      </SettingsPageProvider>
    </>
  )
}

async function renderSection(values?: Partial<typeof defaults>) {
  client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  client.setQueryData(['status'], { empty_refund_enabled: false })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => <Fixture defaults={values} />,
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

/** The refund list requests, as their parameters. */
function listRequests() {
  return vi
    .mocked(api.get)
    .mock.calls.filter(([url]) => url === '/api/empty_refund/')
    .map(([, config]) => config?.params)
}

/** The switch between this site and the old system above one of the lists. */
function sourceSwitch(list: 'top users' | 'all refunds') {
  const groups = screen.getAllByRole('group', { name: 'Refunded by' })
  return within(groups[list === 'top users' ? 0 : 1])
}

/** An admin who may see billing data but not change it. */
function signInReader() {
  useAuthStore.getState().auth.setUser({
    id: 3,
    username: 'reader',
    role: ROLE.ADMIN,
    admin_role: 'admin',
    permissions: {
      admin_permissions: {
        option: { read: true, write: true },
        billing: { read: true, write: false },
      },
    },
  })
}

beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
  useSystemConfigStore.getState().setConfig({
    currency: { ...DEFAULT_CURRENCY_CONFIG },
  })
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  Element.prototype.scrollIntoView = vi.fn()
  answers = {
    overview,
    list: { total: refunds.length, items: refunds, sums },
  }
  vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, message: '' },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    let data: unknown
    if (url === '/api/empty_refund/overview') data = answers.overview
    else if (url === '/api/empty_refund/') {
      data = { page: 1, page_size: 20, ...answers.list }
    } else throw new Error(`Unexpected GET ${url}`)
    return { data: { success: true, message: '', data } }
  })
})

afterEach(() => {
  client.clear()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

describe('Empty response refund settings', () => {
  it('saves only the changed options in one request and refreshes the status', async () => {
    localStorage.setItem('status', '{"empty_refund_enabled":false}')
    const user = await renderSection({ start_time: startTime })

    await user.click(
      await screen.findByRole('switch', {
        name: 'Allow users to refund empty responses',
      })
    )
    const limit = screen.getByRole('spinbutton', {
      name: 'Daily refund limit per user',
    })
    await user.clear(limit)
    await user.type(limit, '500000')
    expect(limit).toHaveAccessibleDescription(
      /^\$1 per user and Beijing day\s*Enter 500000 for \$1\./
    )
    const wait = screen.getByRole('spinbutton', {
      name: 'Refund after a long wait (seconds)',
    })
    await user.clear(wait)
    await user.type(wait, '0')
    await user.type(
      screen.getByRole('textbox', { name: 'Excluded models' }),
      'first-model{enter}second'
    )
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() =>
      expect(client.getQueryState(['status'])?.isInvalidated).toBe(true)
    )
    expect(localStorage.getItem('status')).toBeNull()
    expect(vi.mocked(api.put).mock.calls).toEqual([
      [
        '/api/option/empty_refund',
        {
          options: {
            'empty_refund_setting.enabled': true,
            'empty_refund_setting.daily_limit_quota': 500000,
            'empty_refund_setting.aborted_wait_seconds': 0,
            'empty_refund_setting.excluded_models': 'first-model\nsecond',
          },
        },
      ],
    ])
  })

  it('does not read the status again for an option it does not show', async () => {
    const user = await renderSection({ start_time: startTime })

    await user.click(
      await screen.findByRole('switch', { name: 'Refund refused answers' })
    )
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() =>
      expect(vi.mocked(api.put).mock.calls[0]?.[1]).toEqual({
        options: { 'empty_refund_setting.refund_refused': false },
      })
    )
    expect(client.getQueryState(['status'])?.isInvalidated).toBe(false)
  })

  it('cannot be turned on without a start time', async () => {
    const user = await renderSection()

    await user.click(
      await screen.findByRole('switch', {
        name: 'Allow users to refund empty responses',
      })
    )
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(
      await screen.findByText('Set the start time before you turn on refunds')
    ).toBeInTheDocument()
    expect(api.put).not.toHaveBeenCalled()
  })

  it('says when the start time makes the period shorter than the chosen days', async () => {
    const tenDaysAgo = Math.floor(Date.now() / 1000) - 10 * 24 * 60 * 60 + 60
    const user = await renderSection({ start_time: tenDaysAgo })
    const days = await screen.findByRole('spinbutton', {
      name: 'Longest period (days)',
    })
    expect(days).toHaveAccessibleDescription(
      /users can only search the last 10 days/
    )

    await user.clear(days)
    await user.type(days, '10')

    expect(days).not.toHaveAccessibleDescription(/users can only search/)
  })

  it('refuses a period beyond the server bound with the server message', async () => {
    const user = await renderSection()

    const days = await screen.findByRole('spinbutton', {
      name: 'Longest period (days)',
    })
    await user.clear(days)
    await user.type(days, '366')
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))

    expect(
      await screen.findByText(
        'The refund period must be an integer between 1 and 365 days'
      )
    ).toBeInTheDocument()
    expect(api.put).not.toHaveBeenCalled()
  })
})

describe('Empty response refund overview', () => {
  /** The refund table's rows, without its header. */
  async function refundRows() {
    await screen.findByText('Refunded to balance')
    const table = screen.getAllByRole('table').at(-1) as HTMLElement
    return within(table).getAllByRole('row').slice(1)
  }

  /** The totals above the lists, as their label and text. */
  function totals() {
    return screen
      .getAllByRole('term')
      .map((term) => [term.textContent, term.nextElementSibling?.textContent])
  }

  /** The rows of the users with the most refunds, without the header. */
  function topUserRows() {
    const table = screen.getAllByRole('table')[0]
    return within(table)
      .getAllByRole('row')
      .slice(1)
      .map((row) =>
        within(row)
          .getAllByRole('cell')
          .map((cell) => cell.textContent)
      )
  }

  it('shows what the old system paid apart from what this site paid', async () => {
    await renderSection()

    const rows = await refundRows()
    expect(totals()).toEqual([
      ['Refunded by this site today', '$11 users, 3 requests'],
      ['Refunded by this site in total', '$1040 users, 1,200 requests'],
      [
        'Refunded by the old refund system (imported records, not paid again)',
        `$1002 users, 9,000 requestsLast refund there: ${formatTimestampToDate(startTime)}`,
      ],
    ])
    expect(rows).toHaveLength(4)
    expect(rows[1]).toHaveTextContent('Taken back')
    expect(rows[2]).toHaveTextContent(
      'Not redeemed yetRedemption code from the old site'
    )
    expect(rows[3]).toHaveTextContent(
      'Redeemed or no longer validRedemption code from the old site'
    )
    expect(listRequests()).toEqual([{ keyword: '', p: 1, page_size: 20 }])
  })

  it('shows neither a third total nor a source switch without imported refunds', async () => {
    answers.overview = siteOnly
    await renderSection()

    await refundRows()
    expect(totals()).toHaveLength(2)
    expect(screen.queryByRole('group', { name: 'Refunded by' })).toBeNull()
    expect(screen.queryByText(/old system/i)).toBeNull()
  })

  it('lists the top users of this site first and those of the old system on request', async () => {
    const user = await renderSection()
    await refundRows()

    expect(topUserRows()).toEqual([
      ['reader5', '30', '$2', '$1020% refunded'],
      ['6', '20', '$1', '-'],
    ])
    expect(
      screen.getByText(
        /What this site paid back to balances in the last 30 days.*Refunds of the old system are not in this list/
      )
    ).toBeInTheDocument()

    await user.click(
      within(screen.getAllByRole('group', { name: 'Period' })[0]).getByRole(
        'button',
        { name: 'All-time' }
      )
    )
    expect(topUserRows()).toEqual([['reader5', '700', '$8', '$1080% refunded']])
    expect(
      screen.getByText(/Everything this site ever paid back to balances/)
    ).toBeInTheDocument()

    await user.click(
      sourceSwitch('top users').getByRole('button', { name: 'Old system' })
    )
    expect(topUserRows()).toEqual([
      ['reader5', '8,000', '$90', '$10900% refunded'],
    ])
    expect(
      screen.getByText(/imported records of the past, this site does not pay/)
    ).toBeInTheDocument()
    // Only the list of all refunds has a period now.
    expect(screen.getAllByRole('group', { name: 'Period' })).toHaveLength(1)
  })

  it('has no used quota in the list of the top users for an administrator who may not see it', async () => {
    signInReader()
    const { used_before_refunds: _hidden, ...known } = reader
    answers.overview = {
      ...siteOnly,
      site: { ...overview.site, top_users_30_days: [known] },
    }
    await renderSection()
    await refundRows()

    expect(topUserRows()).toEqual([['reader5', '700', '$8']])
    expect(
      screen.queryByRole('columnheader', { name: 'Quota used' })
    ).not.toBeInTheDocument()
    expect(
      screen.getByText('Choose a user to list their refunds below.')
    ).toBeInTheDocument()
  })

  it('says that nobody got a refund in the last 30 days', async () => {
    answers.overview = {
      ...overview,
      site: { ...overview.site, top_users_30_days: [] },
    }
    await renderSection()

    await refundRows()
    expect(topUserRows()).toEqual([
      ['This site refunded nothing in the last 30 days'],
    ])
  })

  it('lists the refunds counted for a top user after a click on the name', async () => {
    const user = await renderSection()
    await refundRows()

    await user.click(screen.getByRole('button', { name: 'reader' }))

    const search = screen.getByRole('textbox', { name: 'Username or user ID' })
    expect(search).toHaveValue('reader')
    expect(screen.getByRole('heading', { name: 'All refunds' })).toHaveFocus()
    expect(
      sourceSwitch('all refunds').getByRole('button', { name: 'This site' })
    ).toHaveAttribute('aria-pressed', 'true')
    await waitFor(() =>
      expect(listRequests().at(-1)).toEqual({
        user_id: 5,
        source: 'site',
        days: 30,
        p: 1,
        page_size: 20,
      })
    )

    // The old system's refunds have no period.
    await user.click(
      sourceSwitch('all refunds').getByRole('button', { name: 'Old system' })
    )
    await waitFor(() =>
      expect(listRequests().at(-1)).toEqual({
        user_id: 5,
        source: 'imported',
        p: 1,
        page_size: 20,
      })
    )

    await user.click(screen.getByRole('button', { name: 'Clear search' }))
    expect(search).toHaveValue('')
    await waitFor(() =>
      expect(listRequests().at(-1)).toEqual({
        keyword: '',
        source: 'imported',
        p: 1,
        page_size: 20,
      })
    )
  })

  it('adds up the listed refunds without those taken back', async () => {
    await renderSection()

    await refundRows()
    expect(
      screen.getByText('3 refunds, 1,009 requests, $3 in total')
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'This site: $1. Old refund system: $2 (imported records, not paid again).'
      )
    ).toBeInTheDocument()
    expect(
      screen.getByText('Not counted: 1 refunds taken back, 3 requests, $1')
    ).toBeInTheDocument()
  })

  it('searches for the refunds of one user', async () => {
    const user = await renderSection()
    await refundRows()
    answers.list = { total: 0, items: [] }

    await user.type(
      screen.getByRole('textbox', { name: 'Username or user ID' }),
      ' reader {enter}'
    )

    expect(await screen.findByText('No matching refunds')).toBeInTheDocument()
    expect(listRequests().at(-1)).toEqual({
      keyword: 'reader',
      p: 1,
      page_size: 20,
    })
    expect(api.put).not.toHaveBeenCalled()
  })

  it('offers "Take back" only while the money can still come back', async () => {
    await renderSection()

    const rows = await refundRows()
    expect(
      rows.map((row) =>
        within(row)
          .getAllByRole('button')
          .map((button) => button.textContent)
      )
    ).toEqual([
      ['Details', 'Take back'],
      ['Details'],
      ['Details', 'Take back'],
      ['Details'],
    ])
  })

  it('offers no "Take back" without the permission to change billing data', async () => {
    signInReader()
    await renderSection()

    expect(await refundRows()).toHaveLength(4)
    expect(screen.queryByRole('button', { name: 'Take back' })).toBeNull()
  })

  it.each([
    {
      kind: 'a refund to the balance',
      row: 0,
      url: '/api/empty_refund/10/revoke',
      text: '$1 is deducted from the balance of reader, which can become negative. These requests cannot be refunded again.',
    },
    {
      kind: 'an unredeemed code',
      row: 2,
      url: '/api/empty_refund/8/revoke',
      text: 'The unredeemed code of reader over $1 is disabled. These requests cannot be refunded again.',
    },
  ])('takes back $kind after a confirmation', async (scenario) => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: true, message: '', data: null },
    })
    const success = vi.spyOn(toast, 'success')
    const user = await renderSection()

    const rows = await refundRows()
    await user.click(
      within(rows[scenario.row]).getByRole('button', { name: 'Take back' })
    )
    const dialog = await screen.findByRole('alertdialog', {
      name: 'Take back this refund?',
    })
    expect(within(dialog).getByText(scenario.text)).toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
    await user.click(within(dialog).getByRole('button', { name: 'Take back' }))

    await waitFor(() =>
      expect(success).toHaveBeenCalledWith('The refund was taken back')
    )
    expect(post.mock.calls).toEqual([[scenario.url]])
    // The button that opened the dialog may be gone now.
    await waitFor(() =>
      expect(
        within(rows[scenario.row]).getByRole('button', { name: 'Details' })
      ).toHaveFocus()
    )
    // The list and the totals are read again.
    await waitFor(() => {
      expect(listRequests()).toHaveLength(2)
      expect(
        vi
          .mocked(api.get)
          .mock.calls.filter(([url]) => url === '/api/empty_refund/overview')
      ).toHaveLength(2)
    })
  })

  it('takes a refund back once for a double click on the confirmation', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: true, message: '', data: null },
    })
    const success = vi.spyOn(toast, 'success')
    const user = await renderSection()

    const rows = await refundRows()
    await user.click(within(rows[0]).getByRole('button', { name: 'Take back' }))
    const confirm = within(await screen.findByRole('alertdialog')).getByRole(
      'button',
      { name: 'Take back' }
    )
    fireEvent.click(confirm)
    fireEvent.click(confirm)

    await waitFor(() => expect(success).toHaveBeenCalled())
    expect(post).toHaveBeenCalledTimes(1)
  })

  it('shows why a refund could not be taken back', async () => {
    vi.spyOn(api, 'post').mockResolvedValue({
      data: {
        success: false,
        message: 'The refund was already taken back',
        message_key: 'The refund was already taken back',
      },
    })
    const error = vi.spyOn(toast, 'error')
    const user = await renderSection()

    const rows = await refundRows()
    await user.click(within(rows[0]).getByRole('button', { name: 'Take back' }))
    await user.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Take back',
      })
    )

    await waitFor(() =>
      expect(error).toHaveBeenCalledWith('The refund was already taken back')
    )
    await waitFor(() => expect(listRequests()).toHaveLength(2))
  })
})
