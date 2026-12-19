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
import { markServerErrorHandled } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import { useAuthStore } from '@/stores/auth-store'

/**
 * Response identity checks.
 *
 * Authenticated dashboard responses carry `X-Auth-User-Id`, the user the
 * server answered for. A shared cache between the browser and the server (a
 * reverse proxy or CDN that ignores `Cache-Control`) stores that header with
 * the body, so a replayed response names its real owner. The client compares
 * it with the user the request was sent as and never hands another user's
 * data to the page. The server stays authoritative; this is defence in depth.
 */

export const AUTH_USER_ID_HEADER = 'X-Auth-User-Id'
export const AUTH_RESPONSE_USER_MISMATCH = 'AUTH_RESPONSE_USER_MISMATCH'
export const RESPONSE_USER_MISMATCH_MESSAGE =
  "A network intermediary returned another account's data. It was blocked. Please contact the site administrator."
export const PROFILE_OWNER_MISMATCH = 'PROFILE_OWNER_MISMATCH'
export const PROFILE_OWNER_MISMATCH_MESSAGE =
  'This page shows data that does not belong to your account, so nothing was saved. Reload the page and try again.'

const AUTH_USER_ID_PATTERN = /^[1-9][0-9]{0,15}$/

const mismatchListeners = new Set<() => void>()

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object'
}

/**
 * The echoed user id, trimmed, or undefined when the header is absent. Reads
 * AxiosHeaders, fetch Headers and plain header objects.
 */
export function readAuthUserId(headers: unknown): string | undefined {
  if (!isRecord(headers)) return undefined
  let value: unknown
  if (typeof headers.get === 'function') {
    // AxiosHeaders and fetch Headers both look names up case-insensitively.
    value = (headers.get as (name: string) => unknown).call(
      headers,
      AUTH_USER_ID_HEADER
    )
  } else {
    const wanted = AUTH_USER_ID_HEADER.toLowerCase()
    value = Object.entries(headers).find(
      ([name]) => name.toLowerCase() === wanted
    )?.[1]
  }
  if (value === undefined || value === null) return undefined
  return (Array.isArray(value) ? value.join(', ') : String(value)).trim()
}

/**
 * True only when the echoed value is a plain positive integer equal to the
 * expected user id. Any other value (padding, a sign, a list) counts as
 * another user.
 */
export function isSameAuthUserId(echoed: string, expected: number): boolean {
  return AUTH_USER_ID_PATTERN.test(echoed) && Number(echoed) === expected
}

/**
 * Create the error for a response answered for another user, mark it handled
 * and notify the listeners (the root shows one notice and clears the query
 * cache). The error never carries the foreign response or its data.
 */
export function reportResponseUserMismatch(): AuthOperationError {
  const error = new AuthOperationError(
    RESPONSE_USER_MISMATCH_MESSAGE,
    AUTH_RESPONSE_USER_MISMATCH
  )
  markServerErrorHandled(error)
  for (const listener of mismatchListeners) {
    try {
      listener()
    } catch {
      // One failing listener must not hide the mismatch from the others.
    }
  }
  return error
}

export function subscribeResponseUserMismatch(
  listener: () => void
): () => void {
  mismatchListeners.add(listener)
  return () => {
    mismatchListeners.delete(listener)
  }
}

/**
 * For `/api/user/self` payloads: a successful profile must belong to the
 * signed-in user. This also covers responses without `X-Auth-User-Id`
 * (entries cached before the header existed, older nodes).
 */
export function assertOwnUserProfile<
  T extends { success?: boolean; data?: unknown },
>(response: T): T {
  if (!isRecord(response) || !response.success || response.data == null) {
    return response
  }
  const userId = useAuthStore.getState().auth.user?.id
  if (userId === undefined) return response
  const profileId = isRecord(response.data) ? response.data.id : undefined
  if (typeof profileId !== 'number' || profileId !== userId) {
    throw reportResponseUserMismatch()
  }
  return response
}
