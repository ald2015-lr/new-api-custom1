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
import type { ColumnFiltersState } from '@tanstack/react-table'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { channelsQueryKeys } from '../../lib'
import { withNovelAIV5Filter } from '../../lib/novelai-account'
import type { NovelAIUsage } from '../../types'
import { NovelAIUsageBanner } from '../novelai-usage-banner'

const NOW = 1797900000

function usageOf(extra: Partial<NovelAIUsage> = {}): NovelAIUsage {
  return {
    channels: 6,
    keys: 14,
    used_up_channels: 0,
    used_up_keys: 0,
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
      low_percent: 12,
      stale_hours: 6,
      anlas_low_below: 30,
    },
    ...extra,
  }
}

let client: QueryClient

function mockUsage(usage: NovelAIUsage) {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/novelai_usage') {
      return { data: { success: true, message: '', data: usage } }
    }
    return { data: { success: true, data: [] } }
  })
}

function renderBanner(props: { active?: boolean } = {}) {
  const onShow = vi.fn()
  const onShowAll = vi.fn()
  render(
    <QueryClientProvider client={client}>
      <NovelAIUsageBanner
        active={props.active ?? false}
        onShow={onShow}
        onShowAll={onShowAll}
      />
    </QueryClientProvider>
  )
  return { onShow, onShowAll }
}

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date(NOW * 1000))
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
})

afterEach(() => {
  client.clear()
  vi.useRealTimers()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
})

describe('the NovelAI usage banner', () => {
  test('used-up and low keys each get their part, with the threshold the server applies and the soonest refill', async () => {
    mockUsage(
      usageOf({
        used_up_channels: 2,
        used_up_keys: 3,
        low_channels: 1,
        low_keys: 1,
        recover_at: NOW + 2 * 3600,
        stale_attention_keys: 1,
      })
    )
    renderBanner()

    expect(
      await screen.findByText(
        /V5 allowance used up: 3 key\(s\) on 2 NovelAI channel\(s\)/
      )
    ).toBeInTheDocument()
    const text = screen.getByRole('alert').textContent ?? ''
    expect(text).toContain(
      'V5 allowance low (under 12%): 1 key(s) on 1 channel(s)'
    )
    expect(text).toContain('Soonest refill in 2 hours')
    expect(text).toContain(
      'Not read for over 6 hours: 1 of these keys, which may have recovered'
    )
  })

  test('inactive subscriptions get their own part', async () => {
    mockUsage(usageOf({ inactive_channels: 1, inactive_keys: 2 }))
    renderBanner()

    expect(
      await screen.findByText(
        /Subscription inactive: 2 key\(s\) on 1 channel\(s\)/
      )
    ).toBeInTheDocument()
  })

  test('keys whose account could not be read get their own part and the button', async () => {
    mockUsage(usageOf({ read_failed_channels: 1, read_failed_keys: 2 }))
    renderBanner()

    expect(
      await screen.findByText(
        /Account read failed: 2 key\(s\) on 1 channel\(s\)/
      )
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: 'Show these channels' })
    ).toBeInTheDocument()
  })

  test('nothing needing attention shows no banner', async () => {
    const get = mockUsage(usageOf({ anlas_low_keys: 3, unread_keys: 2 }))
    renderBanner()

    await waitFor(() => expect(get).toHaveBeenCalled())
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  test('an administrator who may not read channels asks nothing and sees nothing', async () => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'no-channels',
      role: ROLE.ADMIN,
      permissions: { admin_permissions: { billing: { read: true } } },
    })
    const get = mockUsage(usageOf({ used_up_channels: 1, used_up_keys: 1 }))
    renderBanner()

    await Promise.resolve()
    expect(get).not.toHaveBeenCalled()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  test('the button shows these channels, and once shown all channels again', async () => {
    mockUsage(usageOf({ used_up_channels: 1, used_up_keys: 1 }))
    const user = userEvent.setup()
    const { onShow } = renderBanner()

    await user.click(
      await screen.findByRole('button', { name: 'Show these channels' })
    )
    expect(onShow).toHaveBeenCalledTimes(1)
  })

  test('with the filter applied the button shows all channels', async () => {
    mockUsage(usageOf({ low_channels: 1, low_keys: 1 }))
    const user = userEvent.setup()
    const { onShowAll } = renderBanner({ active: true })

    await user.click(
      await screen.findByRole('button', { name: 'Show all channels' })
    )
    expect(onShowAll).toHaveBeenCalledTimes(1)
  })

  test.each([
    ['root', { id: 1, username: 'root', role: ROLE.SUPER_ADMIN }, true],
    [
      'a deputy admin',
      {
        id: 2,
        username: 'deputy',
        role: ROLE.ADMIN,
        permissions: { admin_permissions: { channel: { read: true } } },
      },
      false,
    ],
  ])('%s is told where to buy: %s', async (_who, account, told) => {
    useAuthStore.getState().auth.setUser(account)
    mockUsage(usageOf({ used_up_channels: 1, used_up_keys: 1 }))
    renderBanner()

    await screen.findByRole('alert')
    expect(
      Boolean(
        screen.queryByText(
          "To buy more, sign in to the NovelAI account of each key on NovelAI's website and open its subscription settings."
        )
      )
    ).toBe(told)
  })

  test('updates written for every channel list leave the banner alone', async () => {
    mockUsage(usageOf({ used_up_channels: 1, used_up_keys: 1 }))
    renderBanner()
    await screen.findByRole('alert')

    // As the channel test dialog writes a response time into each list.
    expect(() =>
      client.setQueriesData(
        { queryKey: channelsQueryKeys.lists() },
        (data: { data?: { items: unknown[] } } | undefined) =>
          data
            ? { ...data, data: { items: [...(data.data?.items ?? [])] } }
            : data
      )
    ).not.toThrow()
    expect(client.getQueryData(channelsQueryKeys.novelaiUsage())).toEqual(
      usageOf({ used_up_channels: 1, used_up_keys: 1 })
    )
  })
})

describe('the V5 filter', () => {
  test('showing these channels sets only the V5 filter, keeping the status and type filters', () => {
    const filters: ColumnFiltersState = [
      { id: 'status', value: ['disabled'] },
      { id: 'type', value: ['1'] },
    ]
    localStorage.setItem('channel-status-filter', 'disabled')

    expect(withNovelAIV5Filter(filters, ['attention'])).toEqual([
      { id: 'status', value: ['disabled'] },
      { id: 'type', value: ['1'] },
      { id: 'novelai_v5', value: ['attention'] },
    ])
    expect(localStorage.getItem('channel-status-filter')).toBe('disabled')
  })

  test('showing all channels again clears only the V5 filter', () => {
    expect(
      withNovelAIV5Filter(
        [
          { id: 'status', value: ['enabled'] },
          { id: 'novelai_v5', value: ['attention'] },
        ],
        []
      )
    ).toEqual([{ id: 'status', value: ['enabled'] }])
  })
})
