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
import type { TFunction } from 'i18next'

import { getServerErrorSources } from '@/lib/server-error-message'

import type { ServerMessage } from '../types'

/** The console message key and params a refused request answered with. */
export type ServerRefusal = {
  key: string
  params: Record<string, unknown>
}

/** The message of a `success: false` answer carried by error, if any. */
export function serverRefusal(error: unknown): ServerRefusal | null {
  for (const source of getServerErrorSources(error)) {
    if (typeof source.message_key === 'string' && source.message_key) {
      const params =
        source.message_params && typeof source.message_params === 'object'
          ? (source.message_params as Record<string, unknown>)
          : {}
      return { key: source.message_key, params }
    }
  }
  return null
}

/**
 * The translated text of a stored server message (`{key, params}`), or of
 * an English message text; '' for none.
 */
export function messageText(
  t: TFunction,
  message: ServerMessage | string | null | undefined
): string {
  if (!message) return ''
  if (typeof message === 'string') return t(message)
  return t(message.key, message.params ?? {})
}
