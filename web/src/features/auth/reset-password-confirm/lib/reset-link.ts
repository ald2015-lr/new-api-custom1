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
import { z } from 'zod'

import {
  readAuthGuardRefusal,
  type ServerText,
} from '@/features/auth/lib/auth-guard'

// Answers to a reset link that can no longer be used. Any other failure
// (network, server error, rate limit) leaves the link usable for a retry.
export const PASSWORD_RESET_LINK_EXPIRED = 'PASSWORD_RESET_LINK_EXPIRED'
export const PASSWORD_RESET_LINK_USED = 'PASSWORD_RESET_LINK_USED'
export const PASSWORD_RESET_LINK_REVOKED = 'PASSWORD_RESET_LINK_REVOKED'
export const PASSWORD_RESET_LINK_INVALID = 'PASSWORD_RESET_LINK_INVALID'

const FINAL_CODES = new Set([
  PASSWORD_RESET_LINK_EXPIRED,
  PASSWORD_RESET_LINK_USED,
  PASSWORD_RESET_LINK_REVOKED,
  PASSWORD_RESET_LINK_INVALID,
])

/**
 * Search params of the reset pages (/user/reset, which the email links to,
 * and /reset). TanStack Router parses search values as JSON, so a token made
 * of digits arrives as a number; it is read back as text. The link carries
 * no address: an `email` param of an older link is ignored.
 */
export const resetPasswordSearchSchema = z.object({
  token: z
    .unknown()
    .optional()
    .transform((value) =>
      value === undefined || value === null
        ? undefined
        : String(value).trim() || undefined
    ),
})

export type ResetPasswordSearch = z.infer<typeof resetPasswordSearchSchema>

/** Why a reset link cannot be used any more. */
export type ResetLinkFailure = {
  code: string
  message: ServerText
  /** Unix seconds the link was used at; set for PASSWORD_RESET_LINK_USED. */
  usedAt?: number
}

/**
 * The failure of a link that cannot be used any more, read from the reset
 * reply; null for any other answer, after which the page offers a retry.
 */
export function readResetLinkFailure(reply: unknown): ResetLinkFailure | null {
  const refusal = readAuthGuardRefusal(reply)
  if (!refusal || !FINAL_CODES.has(refusal.code)) return null
  const usedAt = Number((reply as { used_at?: unknown } | null)?.used_at)
  return {
    code: refusal.code,
    message: refusal.message,
    usedAt: Number.isFinite(usedAt) && usedAt > 0 ? usedAt : undefined,
  }
}
