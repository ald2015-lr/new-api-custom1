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
import { t } from 'i18next'

import { api, type ApiRequestConfig } from '@/lib/api'
import {
  createServerError,
  isAnswerMissing,
  requireServerSuccess,
} from '@/lib/server-error-message'

/** A save that has no answer by then is looked up instead of waited for. */
const SAVE_TIMEOUT_MS = 60_000

/** The waits before each look at what is stored. */
const SAVE_CHECK_DELAYS_MS = [1_000, 2_000, 4_000]

/** The wait between looks while the server says that it is still saving. */
const RUNNING_CHECK_DELAY_MS = 5_000
const RUNNING_LIMIT_MS = 10 * 60_000

/**
 * The browser's name for one save, which the server stores only once. The name
 * changes when the server says that nothing will ever be stored under it.
 */
export type SaveName = { current: string }

export function newSaveId(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  return `${Date.now()}-${Math.random().toString(36).slice(2)}-${Math.random().toString(36).slice(2)}`
}

interface SaveState {
  saved: boolean
  /** Nothing is stored, and nothing will be. */
  withdrawn: boolean
  /** The server that answered is still at it. */
  running: boolean
  channel_ids: number[] | null
}

const ABOUT_A_SAVE = { skipErrorHandler: true, timeout: 20_000 }

async function askAboutSave(saveId: string): Promise<SaveState> {
  const response = await api.get<{ success: boolean; data: SaveState }>(
    `/api/channel/save/${encodeURIComponent(saveId)}`,
    { ...ABOUT_A_SAVE, disableDuplicate: true }
  )
  return requireServerSuccess(response.data).data
}

/**
 * Finds out what became of a save whose answer got lost. The server may still
 * be saving when the connection to it breaks, so a save that is not stored is
 * withdrawn before anybody is told so: then it cannot be stored later either.
 */
async function settleSave(saveId: string): Promise<SaveState> {
  const wait = (delay: number) =>
    new Promise((resolve) => setTimeout(resolve, delay))
  const giveUpAt = Date.now() + RUNNING_LIMIT_MS
  let looks = 0
  let delay = SAVE_CHECK_DELAYS_MS[0]
  while (looks < SAVE_CHECK_DELAYS_MS.length) {
    await wait(delay)
    // A look that fails counts too; the next one may get through.
    const state = await askAboutSave(saveId).catch(() => null)
    if (state?.saved || state?.withdrawn) return state
    if (state?.running) {
      if (Date.now() > giveUpAt) return state
      delay = RUNNING_CHECK_DELAY_MS
      continue
    }
    looks++
    delay = SAVE_CHECK_DELAYS_MS[looks]
  }
  const withdrawn = await api.post<{ success: boolean; data: SaveState }>(
    `/api/channel/save/${encodeURIComponent(saveId)}/withdraw`,
    undefined,
    ABOUT_A_SAVE
  )
  return requireServerSuccess(withdrawn.data).data
}

/**
 * Sends a save under `name`. When its answer gets lost, it asks the server
 * what became of the save: `onStored` then makes the answer from the channels
 * it changed, and otherwise the error says that nothing was saved, that the
 * server is still saving, or that nobody knows.
 */
export async function sendConfirmedSave<T extends object>(
  name: SaveName,
  send: (config: ApiRequestConfig) => Promise<T>,
  onStored: (channelIds: number[]) => T
): Promise<T> {
  let saveId = name.current
  const rename = () => {
    const used = saveId
    saveId = newSaveId()
    if (name.current === used) name.current = saveId
  }
  const sendNamed = () =>
    send({ headers: { 'X-Save-Id': saveId }, timeout: SAVE_TIMEOUT_MS })
  try {
    const answer = await sendNamed()
    if (!('save_withdrawn' in answer && answer.save_withdrawn)) return answer
    // An earlier attempt was withdrawn without the browser learning of it.
    rename()
    return await sendNamed()
  } catch (error) {
    if (!isAnswerMissing(error)) throw error
  }
  const state = await settleSave(saveId).catch(() => null)
  if (state?.saved) return onStored(state.channel_ids ?? [])
  if (state?.withdrawn) {
    rename()
    throw createServerError({
      message: t(
        'The server did not answer in time. Nothing was saved, please try again.'
      ),
    })
  }
  throw createServerError({
    message: state?.running
      ? t(
          'The server is still saving this change. Reload the page in a few minutes and check before you try again.'
        )
      : t(
          'The server did not answer, and it could not be checked whether the change was saved. Reload the page and check before you try again.'
        ),
  })
}
