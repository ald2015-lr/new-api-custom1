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
import { isAxiosError, isCancel } from 'axios'
import { t } from 'i18next'

import { api, type ApiRequestConfig } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

/** A save that has no answer by then is looked up instead of waited for. */
const SAVE_TIMEOUT_MS = 60_000

/**
 * The waits before each look at what is stored: the server may still be at it
 * when the connection to it breaks.
 */
const SAVE_CHECK_DELAYS_MS = [1_000, 2_000, 4_000]

/** The browser's name for one save, which the server stores only once. */
export function newSaveId(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  return `${Date.now()}-${Math.random().toString(36).slice(2)}-${Math.random().toString(36).slice(2)}`
}

/**
 * Whether a change got no answer from the server: none at all, or that of a
 * proxy that gave up waiting. The change may be stored or not.
 */
export function isAnswerLost(error: unknown): boolean {
  if (!isAxiosError(error) || isCancel(error)) return false
  if (!error.response) return true
  const { status, data } = error.response
  if (typeof (data as { success?: unknown } | null)?.success === 'boolean') {
    return false
  }
  return [408, 502, 503, 504].includes(status) || (status > 519 && status < 528)
}

async function findChannelSave(
  saveId: string
): Promise<{ saved: boolean; channel_ids: number[] | null }> {
  const response = await api.get<{
    success: boolean
    data: { saved: boolean; channel_ids: number[] | null }
  }>(`/api/channel/save/${encodeURIComponent(saveId)}`, {
    disableDuplicate: true,
    skipErrorHandler: true,
    timeout: 10_000,
  })
  return requireServerSuccess(response.data).data
}

/**
 * Sends a save under the name `saveId`. When its answer gets lost, it asks the
 * server whether the save is stored: `onStored` then makes the answer from the
 * channels it changed, and otherwise the error says that nothing was saved, or
 * that nobody knows.
 */
export async function sendConfirmedSave<T>(
  saveId: string,
  send: (config: ApiRequestConfig) => Promise<T>,
  onStored: (channelIds: number[]) => T
): Promise<T> {
  try {
    return await send({
      headers: { 'X-Save-Id': saveId },
      timeout: SAVE_TIMEOUT_MS,
    })
  } catch (error) {
    if (!isAnswerLost(error)) throw error
  }
  let checked = false
  for (const delay of SAVE_CHECK_DELAYS_MS) {
    await new Promise((resolve) => setTimeout(resolve, delay))
    try {
      const result = await findChannelSave(saveId)
      if (result.saved) return onStored(result.channel_ids ?? [])
      checked = true
    } catch {
      // The next look may get through.
      checked = false
    }
  }
  throw createServerError({
    message: checked
      ? t(
          'The server did not answer in time. Nothing was saved, please try again.'
        )
      : t(
          'The server did not answer, and it could not be checked whether the change was saved. Reload the page and check before you try again.'
        ),
  })
}
