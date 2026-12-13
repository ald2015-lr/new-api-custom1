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
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { useEffect, useState } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CHANNEL_TYPE_NOVELAI } from '../../constants'
import {
  channelSchema,
  type Channel,
  type NovelAIAccountDetail,
  type NovelAIAccountSummary,
  type NovelAIKeyView,
} from '../../types'
import { BalanceCell } from '../channels-columns'
import { ChannelsProvider, useChannels } from '../channels-provider'
import { BalanceQueryDialog } from '../dialogs/balance-query-dialog'
import { NovelAIAccountDialog } from '../dialogs/novelai-account-dialog'

const NOW = 1797900000
const thresholds = {
  free_margin_percent: 2,
  low_percent: 10,
  stale_hours: 6,
  anlas_low_below: 30,
}

// The owner's key as NovelAI answered it: Opus, the subscription's share
// used up and 101% bought.
const ownerKey: NovelAIKeyView = {
  index: 0,
  enabled: true,
  state: 'available',
  read_at: NOW - 60,
  source: 'relay',
  tier: 3,
  active: true,
  expires_at: 1797945013,
  anlas: 19641,
  anlas_fixed: 0,
  anlas_purchased: 19641,
  usage: {
    percent: 0,
    purchased_percent: 101,
    negative: false,
    seconds_per_percent: 7888,
  },
}

// A key whose account NovelAI refused to show (401), never read.
const refusedKey: NovelAIKeyView = {
  index: 0,
  enabled: true,
  state: 'read_failed',
  error: 'NovelAI account answered HTTP 401: Invalid accessToken.',
  error_at: NOW - 60,
  error_key: 'NovelAI account answered HTTP {{status}}: {{message}}',
  error_params: { status: 401, message: 'Invalid accessToken.' },
}

function summaryOf(
  key: NovelAIKeyView,
  extra: Partial<NovelAIAccountSummary> = {}
): NovelAIAccountSummary {
  return {
    state: key.state,
    keys_total: 1,
    keys_enabled: 1,
    keys_available: key.state === 'available' ? 1 : 0,
    keys_used_up: key.state === 'used_up' ? 1 : 0,
    keys_low: key.state === 'low' ? 1 : 0,
    keys_inactive: key.state === 'inactive' ? 1 : 0,
    keys_unknown: key.state === 'unknown' ? 1 : 0,
    keys_read_failed: key.error ? 1 : 0,
    keys_unread: key.state === 'unread' ? 1 : 0,
    keys_none: key.state === 'none' ? 1 : 0,
    keys_anlas_low: key.anlas_low ? 1 : 0,
    keys_stale_attention: key.stale ? 1 : 0,
    anlas: key.anlas,
    anlas_keys: key.anlas == null ? 0 : 1,
    recover_at: key.state === 'used_up' ? key.recover_at : undefined,
    key,
    ...extra,
  }
}

function novelAIChannel(
  summary: NovelAIAccountSummary | undefined,
  overrides: Record<string, unknown> = {}
): Channel {
  return channelSchema.parse({
    id: 64,
    type: CHANNEL_TYPE_NOVELAI,
    key: '',
    name: 'nai-pool',
    status: 1,
    created_time: 1,
    test_time: 0,
    response_time: 0,
    balance: summary?.anlas ?? 0,
    balance_updated_time: NOW,
    novelai_account: summary,
    ...overrides,
  })
}

function HideSensitive() {
  const { setSensitiveVisible } = useChannels()
  useEffect(() => setSensitiveVisible(false), [setSensitiveVisible])
  return null
}

let client: QueryClient

function renderCell(channel: Channel, options: { hidden?: boolean } = {}) {
  return render(
    <QueryClientProvider client={client}>
      <ChannelsProvider>
        {options.hidden && <HideSensitive />}
        <BalanceCell channel={channel} />
      </ChannelsProvider>
    </QueryClientProvider>
  )
}

function renderDialog(channel: Channel) {
  return render(
    <QueryClientProvider client={client}>
      <ChannelsProvider>
        <NovelAIAccountDialog channel={channel} open onOpenChange={vi.fn()} />
      </ChannelsProvider>
    </QueryClientProvider>
  )
}

function mockDetail(detail: NovelAIAccountDetail | unknown[]) {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/64/novelai_account') {
      return { data: { success: true, message: '', data: detail } }
    }
    return { data: { success: true, data: [] } }
  })
}

function detailOf(
  keys: NovelAIKeyView[],
  extra: Partial<NovelAIAccountSummary> = {}
): NovelAIAccountDetail {
  return {
    ...summaryOf(keys[0], {
      keys_total: keys.length,
      keys_enabled: keys.filter((key) => key.enabled).length,
      ...extra,
    }),
    key: undefined,
    keys,
    thresholds,
  }
}

function setMobile(mobile: boolean) {
  const original = window.matchMedia
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
    ...original(query),
    matches: mobile && query === '(max-width: 640px)',
  }))
}

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date(NOW * 1000))
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: [] } })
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

describe('the channel list cell', () => {
  test('the owner account shows Opus, its Anlas and subscription 0% + purchased 101% without a used-up badge', async () => {
    const user = userEvent.setup()
    renderCell(novelAIChannel(summaryOf(ownerKey)))

    expect(screen.getByText('Opus')).toBeInTheDocument()
    expect(screen.getByText('19,641 Anlas')).toBeInTheDocument()
    expect(
      screen.getByText('V5: subscription 0% + purchased 101%')
    ).toBeInTheDocument()
    expect(screen.queryByText('V5 used up')).not.toBeInTheDocument()

    await user.hover(screen.getByText('Opus'))
    expect(
      await screen.findByText(
        'Subscription share used up; V5 images now use the purchased share'
      )
    ).toBeInTheDocument()
  })

  test('a V5 line too long for a narrow column wraps instead of being cut', () => {
    renderCell(novelAIChannel(summaryOf(ownerKey)))

    const share = screen.getByText('V5: subscription 0% + purchased 101%')
    expect(share).toHaveClass('whitespace-normal')
    expect(share).not.toHaveClass('truncate')
  })

  test('a key NovelAI refused reads as a failed read, not as never read', async () => {
    const user = userEvent.setup()
    renderCell(novelAIChannel(summaryOf(refusedKey)))

    expect(screen.getByText('Read failed')).toBeInTheDocument()
    expect(screen.queryByText('Not read yet')).not.toBeInTheDocument()
    await user.hover(screen.getByText('Read failed'))
    expect(
      await screen.findByText(
        'Last read failed: NovelAI account answered HTTP 401: Invalid accessToken.'
      )
    ).toBeInTheDocument()
  })

  test('a key whose latest read failed keeps its reading and says the read failed', () => {
    renderCell(
      novelAIChannel(
        summaryOf({ ...ownerKey, error: 'timeout', error_at: NOW - 30 })
      )
    )

    expect(
      screen.getByText('V5: subscription 0% + purchased 101%')
    ).toBeInTheDocument()
    expect(screen.getByText('Read failed')).toBeInTheDocument()
  })

  test('a low-Anlas key names its own Anlas as what is left, not as the price', async () => {
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'used_up',
          anlas: 12,
          anlas_low: true,
          usage: { percent: 0, purchased_percent: 0, negative: true },
        })
      )
    )

    await user.hover(screen.getByText('V5 used up'))
    expect(
      await screen.findByText(
        'Only 12 Anlas left, not enough for one V5 image paid with Anlas'
      )
    ).toBeInTheDocument()
  })

  test('a used-up key shows when it is expected back and that its Anlas are low', () => {
    renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'used_up',
          anlas: 12,
          anlas_low: true,
          usage: { percent: 0, purchased_percent: 0, negative: true },
          recover_at: NOW + 3 * 3600,
        })
      )
    )

    expect(screen.getByText('V5 used up')).toBeInTheDocument()
    expect(screen.getByText('Expected back in 3 hours')).toBeInTheDocument()
    expect(screen.getByText('Anlas low')).toBeInTheDocument()
  })

  test('a reading NovelAI contradicted explains the charge instead of showing a share left', async () => {
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'used_up',
          contradiction: true,
          usage: { percent: 40, purchased_percent: 0, negative: true },
        })
      )
    )

    expect(screen.queryByText(/V5: subscription/)).not.toBeInTheDocument()
    await user.hover(screen.getByText('V5 used up'))
    expect(
      await screen.findByText(
        'NovelAI asked Anlas for a V5 image the reading showed within the allowance'
      )
    ).toBeInTheDocument()
  })

  test.each([
    [
      'low',
      {
        state: 'low',
        usage: { percent: 6, purchased_percent: 0, negative: false },
      },
      ['V5 low', 'V5: subscription 6% + purchased 0%'],
      'Opus',
      'V5 images do not spend Anlas now',
    ],
    [
      'inactive',
      { state: 'inactive', active: false, usage: undefined },
      ['Subscription inactive'],
      'Subscription inactive',
      'The subscription is not active: every image spends Anlas',
    ],
    [
      'none',
      { state: 'none', tier: 2, usage: undefined },
      ['Scroll'],
      'Scroll',
      'Not an Opus subscription: V5 images always spend Anlas',
    ],
    [
      'unknown',
      { state: 'unknown', usage: undefined },
      ['Opus', 'V5 unknown'],
      'Opus',
      'V5 allowance unknown; V5 images are priced by their Anlas',
    ],
  ] as const)(
    'a %s key shows its badges and explains itself',
    async (_name, key, badges, hoverTarget, explanation) => {
      const user = userEvent.setup()
      renderCell(
        novelAIChannel(summaryOf({ ...ownerKey, ...key } as NovelAIKeyView))
      )

      for (const badge of badges) {
        expect(screen.getAllByText(badge).length).toBeGreaterThan(0)
      }
      await user.hover(screen.getAllByText(hoverTarget)[0])
      expect(await screen.findByText(explanation)).toBeInTheDocument()
    }
  )

  test('a multi-key channel shows how many keys are used up or low', () => {
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          state: 'used_up',
          key: undefined,
          keys_total: 5,
          keys_enabled: 5,
          keys_used_up: 2,
          keys_low: 1,
          anlas: 300,
          anlas_keys: 4,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 5 } }
      )
    )

    expect(screen.getByText('V5 used up: 2/5 keys')).toBeInTheDocument()
    expect(screen.getByText('V5 low: 1/5 keys')).toBeInTheDocument()
    expect(screen.getByText('V5 used up: 2/5 keys')).toHaveClass(
      'whitespace-normal'
    )
  })

  test('hovering a multi-key channel explains its used-up keys, not only the keys it could not read', async () => {
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          state: 'used_up',
          key: undefined,
          keys_total: 3,
          keys_enabled: 3,
          keys_available: 1,
          keys_used_up: 1,
          keys_read_failed: 1,
          keys_unread: 0,
          recover_at: NOW + 1200,
          anlas: 10012,
          anlas_keys: 2,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 3 } }
      )
    )

    expect(screen.getByText('Read failed: 1/3 keys')).toBeInTheDocument()
    expect(screen.queryByText(/Not read yet/)).not.toBeInTheDocument()
    await user.hover(screen.getByText('V5 used up: 1/3 keys'))
    expect(
      await screen.findByText(
        'V5 used up on 1 of 3 keys: V5 images through them spend Anlas now'
      )
    ).toBeInTheDocument()
    expect(screen.getByText(/^Expected back at /)).toBeInTheDocument()
    expect(
      screen.getByText('V5 images through 1 of 3 keys do not spend Anlas now')
    ).toBeInTheDocument()
    expect(
      screen.getByText('Last read failed on 1 of 3 keys; the details show why')
    ).toBeInTheDocument()
  })

  test.each([
    [
      'Opus keys with allowance and keys below Opus',
      { state: 'available', keys_available: 3, keys_none: 2 },
      ['V5 OK: 3/5 keys', 'Not Opus: 2/5 keys'],
      'Not an Opus subscription: V5 images always spend Anlas',
    ],
    [
      'only keys below Opus',
      { state: 'none', keys_available: 0, keys_none: 5 },
      ['Not Opus: 5/5 keys'],
      'Not an Opus subscription: V5 images always spend Anlas',
    ],
    [
      'only keys read without usage',
      { state: 'unknown', keys_available: 0, keys_unknown: 5 },
      ['V5 unknown: 5/5 keys'],
      'V5 allowance unknown; V5 images are priced by their Anlas',
    ],
  ] as const)(
    'a multi-key channel of %s counts only the Opus keys with allowance as V5 OK',
    async (_name, counts, badges, explanation) => {
      const user = userEvent.setup()
      renderCell(
        novelAIChannel(
          summaryOf(ownerKey, {
            key: undefined,
            keys_total: 5,
            keys_enabled: 5,
            ...counts,
          }),
          { channel_info: { is_multi_key: true, multi_key_size: 5 } }
        )
      )

      for (const badge of badges) {
        expect(screen.getByText(badge)).toBeInTheDocument()
      }
      expect(screen.queryByText('V5 OK: 5 keys')).not.toBeInTheDocument()
      await user.hover(screen.getByText(badges[0]))
      expect(await screen.findByText(explanation)).toBeInTheDocument()
    }
  )

  test('a multi-key channel whose enabled keys all have allowance says V5 OK for all of them', () => {
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          key: undefined,
          keys_total: 4,
          keys_enabled: 3,
          keys_available: 3,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 4 } }
      )
    )

    expect(screen.getByText('V5 OK: 3 keys')).toBeInTheDocument()
  })

  test('a multi-key channel with a lapsed key still says when its used-up keys are expected back', () => {
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          state: 'inactive',
          key: undefined,
          keys_total: 5,
          keys_enabled: 5,
          keys_available: 2,
          keys_inactive: 1,
          keys_used_up: 2,
          recover_at: NOW + 3 * 3600,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 5 } }
      )
    )

    expect(
      screen.getByText('Subscription inactive: 1/5 keys')
    ).toBeInTheDocument()
    expect(screen.getByText('V5 used up: 2/5 keys')).toBeInTheDocument()
    expect(screen.getByText('Expected back in 3 hours')).toBeInTheDocument()
  })

  test('a balance update from the cell says which keys failed and which wait for another update', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/channel/update_balance/64') {
        return {
          data: {
            success: true,
            message: '',
            balance: 300,
            keys_total: 5,
            keys_read: 2,
            keys_failed: 1,
            keys_skipped: 2,
          },
        }
      }
      return { data: { success: true, data: [] } }
    })
    const info = vi.spyOn(toast, 'info')
    const warning = vi.spyOn(toast, 'warning')
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          key: undefined,
          keys_total: 5,
          keys_enabled: 5,
          anlas: 300,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 5 } }
      )
    )

    await user.click(screen.getByText('300 Anlas'))

    await waitFor(() =>
      expect(warning).toHaveBeenCalledWith(
        'Could not read 1 of 5 keys; the NovelAI account details show why'
      )
    )
    expect(info).toHaveBeenCalledWith(
      'Read 2 of 5 keys; update again to read the rest'
    )
  })

  test('hidden sensitive data masks the shares and the Anlas but keeps the state', () => {
    renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'low',
          usage: { percent: 6, purchased_percent: 0, negative: false },
        })
      ),
      { hidden: true }
    )

    expect(screen.getByText('V5 low')).toBeInTheDocument()
    expect(screen.queryByText(/6%/)).not.toBeInTheDocument()
    expect(screen.queryByText(/19,641/)).not.toBeInTheDocument()
    expect(
      screen.getByText('V5: subscription ••••% + purchased ••••%')
    ).toBeInTheDocument()
  })

  test('a stale reading of a key needing attention says when it was read, an available one does not', () => {
    const { unmount } = renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'used_up',
          stale: true,
          read_at: NOW - 7 * 3600,
          usage: { percent: 0, purchased_percent: 0, negative: true },
        })
      )
    )
    expect(screen.getByText('Read 7 hours ago')).toBeInTheDocument()
    unmount()

    renderCell(
      novelAIChannel(summaryOf({ ...ownerKey, read_at: NOW - 7 * 3600 }))
    )
    expect(screen.queryByText(/^Read /)).not.toBeInTheDocument()
  })

  test('a multi-key channel says when its stale keys needing attention were read, not its oldest key', () => {
    renderCell(
      novelAIChannel(
        summaryOf(ownerKey, {
          state: 'used_up',
          key: undefined,
          keys_total: 2,
          keys_enabled: 2,
          keys_available: 1,
          keys_used_up: 1,
          keys_stale_attention: 1,
          oldest_read_at: NOW - 4 * 86400,
          stale_read_at: NOW - 7 * 3600,
        }),
        { channel_info: { is_multi_key: true, multi_key_size: 2 } }
      )
    )

    expect(screen.getByText('Read 7 hours ago')).toBeInTheDocument()
    expect(screen.queryByText('Read 4 days ago')).not.toBeInTheDocument()
  })

  test('an estimated refill shows a low badge marked as an estimate, not the share last read', async () => {
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(
        summaryOf({
          ...ownerKey,
          state: 'low',
          estimated: true,
          usage: { percent: 0, purchased_percent: 0, negative: true },
          recover_at: NOW - 60,
        })
      )
    )

    expect(screen.getByText('V5 low (estimated)')).toBeInTheDocument()
    expect(screen.queryByText('V5 low')).not.toBeInTheDocument()
    expect(screen.queryByText(/V5: subscription/)).not.toBeInTheDocument()
    await user.hover(screen.getByText('V5 low (estimated)'))
    expect(
      await screen.findByText('Estimated from the refill rate')
    ).toBeInTheDocument()
    expect(
      screen.getByText('As last read: subscription 0% + purchased 0%')
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'V5 images should no longer spend Anlas; update the balance to confirm'
      )
    ).toBeInTheDocument()
    expect(
      screen.queryByText('V5 images do not spend Anlas now')
    ).not.toBeInTheDocument()
  })

  test('a channel of another type shows nothing about V5', () => {
    renderCell(
      channelSchema.parse({
        id: 1,
        type: 1,
        key: '',
        name: 'openai',
        status: 1,
        created_time: 1,
        test_time: 0,
        response_time: 0,
        balance: 10,
        balance_updated_time: 1,
      })
    )

    expect(screen.queryByText(/V5/)).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'NovelAI account details' })
    ).not.toBeInTheDocument()
  })

  test('the details button opens every key by number with the keyboard, never a key', async () => {
    const get = mockDetail(
      detailOf([
        ownerKey,
        {
          ...ownerKey,
          index: 1,
          state: 'used_up',
          usage: { percent: 0, purchased_percent: 0, negative: true },
        },
        { ...ownerKey, index: 2, enabled: false },
      ])
    )
    const user = userEvent.setup()
    renderCell(
      novelAIChannel(summaryOf(ownerKey, { key: undefined, keys_total: 3 }), {
        channel_info: { is_multi_key: true, multi_key_size: 3 },
      })
    )

    screen.getByRole('button', { name: 'NovelAI account details' }).focus()
    await user.keyboard('{Enter}')

    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('Key #1')).toBeInTheDocument()
    expect(within(dialog).getByText('Key #2')).toBeInTheDocument()
    expect(within(dialog).getByText('Key #3')).toBeInTheDocument()
    expect(within(dialog).getByText('Disabled')).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('pst-test')
    expect(
      get.mock.calls.some(([url]) => url === '/api/channel/64/novelai_account')
    ).toBe(true)
  })
})

// The row action "Query Balance": one page-level dialog for every row.
function QueryBalanceHarness(props: { channels: Channel[] }) {
  const { setCurrentRow } = useChannels()
  const [open, setOpen] = useState(false)
  return (
    <>
      {props.channels.map((channel) => (
        <button
          key={channel.id}
          type='button'
          onClick={() => {
            setCurrentRow(channel)
            setOpen(true)
          }}
        >
          {`Query ${channel.name}`}
        </button>
      ))}
      <BalanceQueryDialog open={open} onOpenChange={setOpen} />
    </>
  )
}

function mockDetails(details: Record<number, NovelAIAccountDetail>) {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    const id = /^\/api\/channel\/(\d+)\/novelai_account$/.exec(String(url))?.[1]
    if (id && details[Number(id)]) {
      return { data: { success: true, message: '', data: details[Number(id)] } }
    }
    return { data: { success: true, data: [] } }
  })
}

describe('the NovelAI account dialog', () => {
  test("Query Balance on another channel shows that channel's Anlas, not the first one's", async () => {
    const poorKey = { ...ownerKey, anlas: 50, anlas_purchased: 50 }
    mockDetails({ 64: detailOf([ownerKey]), 65: detailOf([poorKey]) })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={client}>
        <ChannelsProvider>
          <QueryBalanceHarness
            channels={[
              novelAIChannel(summaryOf(ownerKey)),
              novelAIChannel(summaryOf(poorKey), { id: 65, name: 'nai-poor' }),
            ]}
          />
        </ChannelsProvider>
      </QueryClientProvider>
    )

    await user.click(screen.getByRole('button', { name: 'Query nai-pool' }))
    expect(await screen.findAllByText('19,641 Anlas')).not.toHaveLength(0)
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Query nai-poor' }))

    expect(await screen.findAllByText('50 Anlas')).toHaveLength(2)
    expect(screen.queryByText('19,641 Anlas')).not.toBeInTheDocument()
  })

  test("Query Balance on another channel does not keep the first one's attention-only filter", async () => {
    const many = Array.from({ length: 12 }, (_, index) => ({
      ...ownerKey,
      index,
    }))
    const few = [0, 1, 2].map((index) => ({ ...ownerKey, index }))
    mockDetails({ 64: detailOf(many), 65: detailOf(few) })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={client}>
        <ChannelsProvider>
          <QueryBalanceHarness
            channels={[
              novelAIChannel(summaryOf(ownerKey), {
                channel_info: { is_multi_key: true, multi_key_size: 12 },
              }),
              novelAIChannel(summaryOf(ownerKey), {
                id: 65,
                name: 'nai-few',
                channel_info: { is_multi_key: true, multi_key_size: 3 },
              }),
            ]}
          />
        </ChannelsProvider>
      </QueryClientProvider>
    )

    await user.click(screen.getByRole('button', { name: 'Query nai-pool' }))
    await user.click(
      await screen.findByRole('switch', {
        name: 'Only keys that need attention',
      })
    )
    expect(screen.queryByText('Key #1')).not.toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: 'Query nai-few' }))

    expect(await screen.findByText('Key #3')).toBeInTheDocument()
    expect(screen.getByText('Key #1')).toBeInTheDocument()
  })

  test('the Anlas shown follow the channel once the dialog opens again after the list refetched', async () => {
    const get = mockDetail(detailOf([ownerKey]))
    const { rerender } = renderDialog(novelAIChannel(summaryOf(ownerKey)))
    expect(await screen.findAllByText('19,641 Anlas')).not.toHaveLength(0)
    const view = (channel: Channel, open: boolean) => (
      <QueryClientProvider client={client}>
        <ChannelsProvider>
          <NovelAIAccountDialog
            channel={channel}
            open={open}
            onOpenChange={vi.fn()}
          />
        </ChannelsProvider>
      </QueryClientProvider>
    )
    const refilled = { ...ownerKey, anlas: 50, anlas_purchased: 50 }
    rerender(view(novelAIChannel(summaryOf(ownerKey)), false))
    get.mockRestore()
    mockDetail(detailOf([refilled]))

    rerender(view(novelAIChannel(summaryOf(refilled)), true))

    expect(await screen.findAllByText('50 Anlas')).toHaveLength(2)
    expect(screen.queryByText('19,641 Anlas')).not.toBeInTheDocument()
  })

  test.each([
    ['root', { id: 1, username: 'root', role: ROLE.SUPER_ADMIN }, true],
    [
      'a deputy admin',
      {
        id: 2,
        username: 'deputy',
        role: ROLE.ADMIN,
        permissions: {
          admin_permissions: { channel: { read: true, operate: true } },
        },
      },
      false,
    ],
    [
      'an admin who may read billing',
      {
        id: 3,
        username: 'admin',
        role: ROLE.ADMIN,
        permissions: {
          admin_permissions: {
            channel: { read: true },
            billing: { read: true },
          },
        },
      },
      true,
    ],
  ])('%s sees where to buy more: %s', async (_who, account, sees) => {
    useAuthStore.getState().auth.setUser(account)
    mockDetail(detailOf([ownerKey]))
    renderDialog(novelAIChannel(summaryOf(ownerKey)))

    expect(await screen.findByText('Key #1')).toBeInTheDocument()
    const hint = screen.queryByText(
      "To buy more, sign in to this key's NovelAI account on NovelAI's website and open its subscription settings."
    )
    const after = screen.queryByText(
      'After buying, update the balance to read the account again.'
    )
    expect(Boolean(hint)).toBe(sees)
    expect(Boolean(after)).toBe(sees)
  })

  test('the balance update needs the channel operate permission', async () => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'reader',
      role: ROLE.ADMIN,
      permissions: { admin_permissions: { channel: { read: true } } },
    })
    mockDetail(detailOf([ownerKey]))
    renderDialog(novelAIChannel(summaryOf(ownerKey)))

    expect(await screen.findByText('Key #1')).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Update Balance' })
    ).not.toBeInTheDocument()
  })

  test('a partial update of many keys says how many were read', async () => {
    const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/channel/64/novelai_account') {
        return { data: { success: true, data: detailOf([ownerKey]) } }
      }
      if (url === '/api/channel/update_balance/64') {
        return {
          data: {
            success: true,
            message: '',
            balance: 19641,
            keys_total: 5,
            keys_read: 3,
            keys_failed: 0,
            keys_skipped: 2,
          },
        }
      }
      return { data: { success: true, data: [] } }
    })
    const info = vi.spyOn(toast, 'info')
    const user = userEvent.setup()
    renderDialog(novelAIChannel(summaryOf(ownerKey)))

    await user.click(
      await screen.findByRole('button', { name: 'Update Balance' })
    )

    await waitFor(() =>
      expect(info).toHaveBeenCalledWith(
        'Read 3 of 5 keys; update again to read the rest'
      )
    )
    expect(
      get.mock.calls.some(([url]) => url === '/api/channel/update_balance/64')
    ).toBe(true)
  })

  test('an estimated key is marked as an estimate and shows its share as last read', async () => {
    const estimated: NovelAIKeyView = {
      ...ownerKey,
      state: 'low',
      estimated: true,
      usage: { percent: 0, purchased_percent: 0, negative: true },
      recover_at: NOW - 60,
    }
    mockDetail(detailOf([estimated]))
    renderDialog(novelAIChannel(summaryOf(estimated)))

    expect(await screen.findByText('Key #1')).toBeInTheDocument()
    expect(screen.getByText('V5 low (estimated)')).toBeInTheDocument()
    expect(
      screen.getAllByText('As last read: subscription 0% + purchased 0%')
    ).not.toHaveLength(0)
    expect(
      screen.queryByText('Subscription 0% + purchased 0%')
    ).not.toBeInTheDocument()
  })

  test('an update whose missing keys failed says they failed, not to update again', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/channel/64/novelai_account') {
        return { data: { success: true, data: detailOf([ownerKey]) } }
      }
      if (url === '/api/channel/update_balance/64') {
        return {
          data: {
            success: true,
            message: '',
            balance: 19641,
            keys_total: 5,
            keys_read: 4,
            keys_failed: 1,
            keys_skipped: 0,
          },
        }
      }
      return { data: { success: true, data: [] } }
    })
    const info = vi.spyOn(toast, 'info')
    const warning = vi.spyOn(toast, 'warning')
    const user = userEvent.setup()
    renderDialog(novelAIChannel(summaryOf(ownerKey)))

    await user.click(
      await screen.findByRole('button', { name: 'Update Balance' })
    )

    await waitFor(() =>
      expect(warning).toHaveBeenCalledWith(
        'Could not read 1 of 5 keys; the NovelAI account details show why'
      )
    )
    expect(info).not.toHaveBeenCalled()
  })

  test('a key NovelAI refused shows its read as failed and why, in the interface language', async () => {
    i18next.addResourceBundle('zh', 'translation', {
      'Read failed': '读取失败',
      'Last read failed: {{error}}': '上次读取失败：{{error}}',
      'NovelAI account answered HTTP {{status}}: {{message}}':
        'NovelAI 账户接口返回 HTTP {{status}}：{{message}}',
    })
    await act(() => i18next.changeLanguage('zh'))
    try {
      const refused = { ...refusedKey, index: 1 }
      mockDetail(detailOf([ownerKey, refused], { keys_read_failed: 1 }))
      renderDialog(
        novelAIChannel(summaryOf(ownerKey), {
          channel_info: { is_multi_key: true, multi_key_size: 2 },
        })
      )

      const failure = await screen.findByText(
        '上次读取失败：NovelAI 账户接口返回 HTTP 401：Invalid accessToken.'
      )
      const row = failure.closest('tr')
      if (!row) throw new Error('the failure is not in a table row')
      expect(within(row).getByText('读取失败')).toBeInTheDocument()
      expect(within(row).queryByText('Not read yet')).not.toBeInTheDocument()
    } finally {
      await act(() => i18next.changeLanguage('en'))
      i18next.removeResourceBundle('zh', 'translation')
    }
  })

  test('a key whose latest read failed but keeps an older reading needs attention and says the read failed', async () => {
    const keys: NovelAIKeyView[] = Array.from({ length: 9 }, (_, index) => ({
      ...ownerKey,
      index,
    }))
    keys[4] = {
      ...ownerKey,
      index: 4,
      usage: { percent: 80, purchased_percent: 0, negative: false },
      error: refusedKey.error,
      error_at: NOW - 30,
      error_key: refusedKey.error_key,
      error_params: refusedKey.error_params,
    }
    mockDetail(detailOf(keys, { keys_read_failed: 1 }))
    const user = userEvent.setup()
    renderDialog(
      novelAIChannel(summaryOf(ownerKey, { keys_read_failed: 1 }), {
        channel_info: { is_multi_key: true, multi_key_size: 9 },
      })
    )

    expect(await screen.findByText('Key #5')).toBeInTheDocument()
    const rows = screen.getAllByRole('row').slice(1)
    expect(rows).toHaveLength(9)
    expect(within(rows[0]).getByText('Key #5')).toBeInTheDocument()
    expect(within(rows[0]).getByText('Read failed')).toBeInTheDocument()
    expect(
      within(rows[0]).getAllByText('Subscription 80% + purchased 0%')
    ).not.toHaveLength(0)
    expect(within(rows[1]).getByText('Key #1')).toBeInTheDocument()
    expect(within(rows[1]).queryByText('Read failed')).not.toBeInTheDocument()

    await user.click(
      screen.getByRole('switch', { name: 'Only keys that need attention' })
    )

    const shown = screen.getAllByRole('row').slice(1)
    expect(shown).toHaveLength(1)
    expect(within(shown[0]).getByText('Key #5')).toBeInTheDocument()
  })

  test('a long read failure wraps inside the desktop table', async () => {
    mockDetail(detailOf([ownerKey, { ...refusedKey, index: 1 }]))
    renderDialog(novelAIChannel(summaryOf(ownerKey)))

    const failure = await screen.findByText(/^Last read failed:/)
    expect(failure).toHaveClass('wrap-anywhere')
    expect(failure.closest('td')).toHaveClass('whitespace-normal')
  })

  test('a low-Anlas key in the details names the price of one V5 image apart from its Anlas', async () => {
    const poor: NovelAIKeyView = {
      ...ownerKey,
      state: 'used_up',
      anlas: 12,
      anlas_low: true,
      usage: { percent: 0, purchased_percent: 0, negative: true },
    }
    mockDetail(detailOf([poor]))
    renderDialog(novelAIChannel(summaryOf(poor)))

    expect(
      await screen.findByText(
        'Only 12 Anlas left; a V5 image at the basic size paid with Anlas costs 30 Anlas'
      )
    ).toBeInTheDocument()
  })

  test('an answer of another shape reads as not read yet, not as an error', async () => {
    mockDetail([])
    renderDialog(novelAIChannel(undefined))

    expect(await screen.findByText('Not read yet')).toBeInTheDocument()
    expect(
      screen.queryByText('Failed to load NovelAI account')
    ).not.toBeInTheDocument()
  })

  test('a phone lists each key as a card, a desktop as a table', async () => {
    setMobile(true)
    mockDetail(detailOf([ownerKey]))
    const { unmount } = renderDialog(novelAIChannel(summaryOf(ownerKey)))
    expect(await screen.findByText('Key #1')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    unmount()

    vi.mocked(window.matchMedia).mockRestore()
    setMobile(false)
    renderDialog(novelAIChannel(summaryOf(ownerKey)))
    expect(await screen.findByRole('table')).toBeInTheDocument()
  })
})
