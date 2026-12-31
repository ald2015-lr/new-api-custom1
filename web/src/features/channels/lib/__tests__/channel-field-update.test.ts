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
import { act, renderHook, waitFor } from '@testing-library/react'
import { AxiosError, AxiosHeaders, type AxiosResponse } from 'axios'
import { createElement, type ReactNode } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { useChannelMutateForm } from '../../hooks/use-channel-mutate-form'
import type { Channel } from '../../types'
import {
  channelsQueryKeys,
  handleBatchDisable,
  handleUpdateChannelField,
} from '../channel-actions'
import {
  CHANNEL_FIELD_UPDATE_DELAY_MS,
  createChannelFieldUpdateScheduler,
} from '../channel-field-update'
import { CHANNEL_FORM_DEFAULT_VALUES, channelFormSchema } from '../channel-form'

function createFakeTimers() {
  const pending = new Map<number, () => void>()
  let nextId = 1

  return {
    timers: {
      setTimeout: (callback: () => void, delay: number) => {
        expect(delay).toBe(CHANNEL_FIELD_UPDATE_DELAY_MS)
        const id = nextId++
        pending.set(id, callback)
        return id
      },
      clearTimeout: (id: number) => {
        pending.delete(id)
      },
    },
    fireAll() {
      const callbacks = [...pending.values()]
      pending.clear()
      for (const callback of callbacks) callback()
    },
    get pendingCount() {
      return pending.size
    },
  }
}

describe('channel field update scheduler', () => {
  test('coalesces rapid schedules into one update with the latest value', () => {
    const fake = createFakeTimers()
    const updates: number[] = []
    const scheduler = createChannelFieldUpdateScheduler(
      (value) => updates.push(value),
      fake.timers
    )

    scheduler.schedule(1)
    scheduler.schedule(2)
    scheduler.schedule(3)
    expect(updates).toEqual([])
    expect(fake.pendingCount).toBe(1)

    fake.fireAll()
    expect(updates).toEqual([3])
  })

  test('flush commits the pending value immediately and cancels the timer', () => {
    const fake = createFakeTimers()
    const updates: number[] = []
    const scheduler = createChannelFieldUpdateScheduler(
      (value) => updates.push(value),
      fake.timers
    )

    scheduler.schedule(7)
    scheduler.flush()
    expect(updates).toEqual([7])
    expect(fake.pendingCount).toBe(0)

    fake.fireAll()
    expect(updates).toEqual([7])
  })

  test('flush without a pending value does nothing', () => {
    const fake = createFakeTimers()
    const updates: number[] = []
    const scheduler = createChannelFieldUpdateScheduler(
      (value) => updates.push(value),
      fake.timers
    )

    scheduler.flush()
    scheduler.schedule(5)
    scheduler.flush()
    scheduler.flush()
    expect(updates).toEqual([5])
  })

  test('preserves a pending value of 0', () => {
    const fake = createFakeTimers()
    const updates: number[] = []
    const scheduler = createChannelFieldUpdateScheduler(
      (value) => updates.push(value),
      fake.timers
    )

    scheduler.schedule(0)
    scheduler.flush()
    expect(updates).toEqual([0])
  })
})

describe('two values entered into one cell while the first is being saved', () => {
  test('are saved one after the other, the last one entered last', async () => {
    const fake = createFakeTimers()
    const saves: { value: number; finish: () => void }[] = []
    const settled = vi.fn()
    const scheduler = createChannelFieldUpdateScheduler(
      (value) =>
        new Promise<void>((resolve) => saves.push({ value, finish: resolve })),
      fake.timers,
      settled
    )

    for (const value of [1, 2, 3]) {
      scheduler.schedule(value)
      scheduler.flush()
    }
    expect(saves.map((save) => save.value)).toEqual([1])

    saves[0].finish()
    await vi.waitFor(() => expect(saves).toHaveLength(2))
    expect(saves[1].value).toBe(3)
    expect(settled).not.toHaveBeenCalled()

    saves[1].finish()
    await vi.waitFor(() => expect(settled).toHaveBeenCalledOnce())
    expect(saves).toHaveLength(2)
  })
})

function lostAnswer(status?: number): AxiosError {
  const config = { headers: new AxiosHeaders() }
  const response = status
    ? ({ status, data: '<html>gateway</html>', config } as AxiosResponse)
    : undefined
  return new AxiosError(
    'Network Error',
    'ERR_NETWORK',
    config,
    undefined,
    response
  )
}

const SAVE_CHECK_URL = /^\/api\/channel\/save\/(.+)$/

/** What the server says of a save it does not have, or as given. */
function saveState(
  state: {
    saved?: boolean
    withdrawn?: boolean
    running?: boolean
    channel_ids?: number[]
  } = {}
) {
  return {
    data: {
      success: true,
      data: {
        saved: false,
        withdrawn: false,
        running: false,
        channel_ids: null,
        ...state,
      },
    },
  }
}

describe('a channel save whose answer gets lost', () => {
  let queryClient: QueryClient

  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    queryClient = new QueryClient()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  /** Runs save until its checks are over. */
  async function settle(save: Promise<void>): Promise<void> {
    await vi.advanceTimersByTimeAsync(10_000)
    await save
  }

  test('counts as saved when the server has it, and asks by the name it was sent under', async () => {
    const put = vi.spyOn(api, 'put').mockRejectedValue(lostAnswer(504))
    const get = vi
      .spyOn(api, 'get')
      .mockRejectedValueOnce(lostAnswer())
      .mockResolvedValue(saveState({ saved: true, channel_ids: [7] }))
    const success = vi.spyOn(toast, 'success')
    const error = vi.spyOn(toast, 'error')

    await settle(handleUpdateChannelField(7, 'priority', 3, queryClient))

    expect(success).toHaveBeenCalledOnce()
    expect(error).not.toHaveBeenCalled()
    expect(put).toHaveBeenCalledOnce()
    const saveId = put.mock.calls[0][2]?.headers?.['X-Save-Id']
    expect(saveId).toBeTruthy()
    expect(SAVE_CHECK_URL.exec(get.mock.calls[0][0])?.[1]).toBe(saveId)
  })

  test('says that nothing was saved only after withdrawing the save', async () => {
    const put = vi.spyOn(api, 'put').mockRejectedValue(lostAnswer())
    const get = vi.spyOn(api, 'get').mockResolvedValue(saveState())
    const withdraw = vi
      .spyOn(api, 'post')
      .mockResolvedValue(saveState({ withdrawn: true }))
    const error = vi.spyOn(toast, 'error')

    await settle(handleUpdateChannelField(7, 'priority', 3, queryClient))

    expect(get).toHaveBeenCalledTimes(3)
    expect(withdraw).toHaveBeenCalledOnce()
    const saveId = put.mock.calls[0][2]?.headers?.['X-Save-Id']
    expect(withdraw.mock.calls[0][0]).toBe(
      `/api/channel/save/${saveId}/withdraw`
    )
    expect(error).toHaveBeenCalledExactlyOnceWith(
      'The server did not answer in time. Nothing was saved, please try again.'
    )
  })

  test('counts as saved when it was stored before it could be withdrawn', async () => {
    vi.spyOn(api, 'put').mockRejectedValue(lostAnswer())
    vi.spyOn(api, 'get').mockResolvedValue(saveState())
    vi.spyOn(api, 'post').mockResolvedValue(
      saveState({ saved: true, channel_ids: [7] })
    )
    const success = vi.spyOn(toast, 'success')
    const error = vi.spyOn(toast, 'error')

    await settle(handleUpdateChannelField(7, 'priority', 3, queryClient))

    expect(success).toHaveBeenCalledOnce()
    expect(error).not.toHaveBeenCalled()
  })

  test('is waited for while the server is still at it', async () => {
    vi.spyOn(api, 'put').mockRejectedValue(lostAnswer(504))
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValue(saveState({ running: true }))
    const withdraw = vi.spyOn(api, 'post')
    const success = vi.spyOn(toast, 'success')

    const save = handleUpdateChannelField(7, 'priority', 3, queryClient)
    await vi.advanceTimersByTimeAsync(120_000)
    expect(success).not.toHaveBeenCalled()
    get.mockResolvedValue(saveState({ saved: true, channel_ids: [7] }))
    await settle(save)

    expect(success).toHaveBeenCalledOnce()
    expect(withdraw).not.toHaveBeenCalled()
  })

  test('says that it is not known when the server cannot be asked', async () => {
    vi.spyOn(api, 'put').mockRejectedValue(lostAnswer())
    vi.spyOn(api, 'get').mockRejectedValue(lostAnswer())
    vi.spyOn(api, 'post').mockRejectedValue(lostAnswer())
    const error = vi.spyOn(toast, 'error')

    await settle(handleUpdateChannelField(7, 'priority', 3, queryClient))

    expect(error).toHaveBeenCalledExactlyOnceWith(
      'The server did not answer, and it could not be checked whether the change was saved. Reload the page and check before you try again.'
    )
  })

  test('is not looked up when the server itself refused it', async () => {
    vi.spyOn(api, 'put').mockResolvedValue({
      data: { success: false, message: 'Channel does not exist' },
    })
    const get = vi.spyOn(api, 'get')
    const error = vi.spyOn(toast, 'error')

    await settle(handleUpdateChannelField(7, 'priority', 3, queryClient))

    expect(error).toHaveBeenCalledWith('Channel does not exist')
    expect(get).not.toHaveBeenCalled()
  })

  test('of a batch reloads the list and asks to check it', async () => {
    vi.spyOn(api, 'post').mockRejectedValue(lostAnswer(504))
    const error = vi.spyOn(toast, 'error')
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')

    await handleBatchDisable([1, 2], queryClient)

    expect(error).toHaveBeenCalledExactlyOnceWith(
      'The server did not answer in time and may still be saving. Refresh the list in a few minutes and check it before you try again.'
    )
    expect(invalidate).toHaveBeenCalledWith({
      queryKey: channelsQueryKeys.lists(),
    })
  })

  /** Presses the button that adds a channel, and again when that failed. */
  async function addTwice(): Promise<ReturnType<typeof vi.fn>> {
    useAuthStore.getState().auth.setUser(null)
    const onSuccess = vi.fn()
    const { result } = renderHook(
      () =>
        useChannelMutateForm({
          open: true,
          isEditing: false,
          isMultiKeyChannel: false,
          onSuccess,
        }),
      {
        wrapper: (props: { children: ReactNode }) =>
          createElement(
            QueryClientProvider,
            { client: queryClient },
            props.children
          ),
      }
    )
    const values = {
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'new',
      type: 1,
      key: 'sk-new',
      models: 'gpt-4o',
    }

    act(() => result.current.mutate(values))
    await act(() => vi.advanceTimersByTimeAsync(10_000))
    await waitFor(() => expect(result.current.isError).toBe(true))
    act(() => result.current.mutate(values))
    await waitFor(() => expect(onSuccess).toHaveBeenCalledOnce())
    return onSuccess
  }

  const namesOf = (post: { mock: { calls: unknown[][] } }) =>
    post.mock.calls.map(
      (call) =>
        (call[2] as { headers: Record<string, string> }).headers['X-Save-Id']
    )

  /** The saves and the withdrawals, which both are POST requests. */
  function spyOnPosts() {
    const post = vi.fn()
    const withdraw = vi.fn().mockRejectedValue(lostAnswer())
    vi.spyOn(api, 'post').mockImplementation((...call) =>
      call[0].endsWith('/withdraw') ? withdraw(...call) : post(...call)
    )
    return { post, withdraw }
  }

  test('does not add the channel twice when the button is pressed again', async () => {
    const { post } = spyOnPosts()
    post.mockRejectedValueOnce(lostAnswer()).mockResolvedValue({
      data: { success: true, data: { ids: [9], already_added: true } },
    })
    vi.spyOn(api, 'get').mockRejectedValue(lostAnswer())
    const success = vi.spyOn(toast, 'success')

    await addTwice()

    const names = namesOf(post)
    expect(names[0]).toBeTruthy()
    expect(names).toEqual([names[0], names[0]])
    expect(success).toHaveBeenCalledWith(
      'Your earlier attempt had already added this channel. Open it to change anything else.'
    )
  })

  test('can be added again under a new name once it is withdrawn', async () => {
    const added = { data: { success: true, data: { ids: [9] } } }
    const { post, withdraw } = spyOnPosts()
    post.mockRejectedValueOnce(lostAnswer()).mockResolvedValue(added)
    vi.spyOn(api, 'get').mockResolvedValue(saveState())
    withdraw.mockResolvedValue(saveState({ withdrawn: true }))

    await addTwice()
    expect(new Set(namesOf(post)).size).toBe(2)

    // The browser did not learn that the server withdrew it.
    post.mockReset()
    post
      .mockRejectedValueOnce(lostAnswer())
      .mockResolvedValueOnce({
        data: { success: false, message: 'withdrawn', save_withdrawn: true },
      })
      .mockResolvedValue(added)
    withdraw.mockRejectedValue(lostAnswer())
    await addTwice()
    const names = namesOf(post)
    expect(names).toEqual([names[0], names[0], names[2]])
    expect(names[2]).not.toBe(names[0])
  })
})

describe('a channel edit', () => {
  test('sends of the fields that the list changes too only those the form changed', async () => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const loaded = {
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'prod',
      type: 1,
      models: 'gpt-4o',
      group: ['default'],
      priority: 3,
      weight: 2,
      tag: 'a',
      base_url: 'https://example.com',
    }
    const { result } = renderHook(
      () =>
        useChannelMutateForm({
          open: true,
          currentRow: { id: 7 } as Channel,
          isEditing: true,
          isMultiKeyChannel: false,
          loadedValues: () => loaded,
          onSuccess: vi.fn(),
        }),
      {
        wrapper: (props: { children: ReactNode }) =>
          createElement(
            QueryClientProvider,
            { client: new QueryClient() },
            props.children
          ),
      }
    )

    await act(() =>
      result.current.mutateAsync({ ...loaded, name: 'renamed', tag: '' })
    )

    const sent = put.mock.calls[0][1] as Record<string, unknown>
    expect(sent).toMatchObject({
      id: 7,
      type: 1,
      base_url: 'https://example.com',
      name: 'renamed',
      tag: '',
    })
    for (const field of [
      'priority',
      'weight',
      'models',
      'group',
      'remark',
      'settings',
    ]) {
      expect(sent).not.toHaveProperty(field)
    }

    await act(() =>
      result.current.mutateAsync({ ...loaded, allow_service_tier: true })
    )
    expect(
      JSON.parse((put.mock.calls[1][1] as { settings: string }).settings)
    ).toMatchObject({ allow_service_tier: true })
    vi.restoreAllMocks()
  })
})

describe('group and model names in the channel form', () => {
  const issuesOf = (values: { models?: string; group?: string[] }) => {
    const result = channelFormSchema.safeParse({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      name: 'lengths',
      type: 1,
      key: 'sk-test',
      models: 'gpt-4o',
      ...values,
    })
    return result.success
      ? []
      : result.error.issues.map((issue) => String(issue.path[0]))
  }

  test('may be as long as the database stores them, counted in characters', () => {
    const groups = Array.from({ length: 15 }, (_, i) => `${i}`.padEnd(64, '组'))
    expect(
      issuesOf({ group: groups, models: `gpt-4o,${'模'.repeat(255)}` })
    ).toEqual([])
  })

  test('are refused beyond that', () => {
    expect(issuesOf({ group: ['g'.repeat(65)] })).toEqual(['group'])
    expect(
      issuesOf({
        group: Array.from({ length: 20 }, (_, i) => `${i}`.padEnd(64, 'g')),
      })
    ).toEqual(['group'])
    expect(issuesOf({ models: `gpt-4o,${'m'.repeat(256)}` })).toEqual([
      'models',
    ])
  })
})
