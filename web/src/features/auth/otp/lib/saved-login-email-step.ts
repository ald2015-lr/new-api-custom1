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

import type { LoginEmailOption } from '../../secure-verification/types'

/**
 * The mailed code step of a sign-in, kept for a reload of its page: whoever
 * changes to the mail app on a phone often comes back to a page that the
 * browser has dropped and loads again. It is in the sessionStorage of the tab,
 * from the first step until the page is left. Its flow token is worth no more
 * than the password that was entered: it signs nobody in without the code from
 * the mailbox, and the server ends it after 30 minutes.
 */
const STORAGE_KEY = 'login_email_step'
/** As long as the server keeps the step. */
const MAX_AGE_MS = 30 * 60 * 1000

const savedStepSchema = z.object({
  /** When the step began, by the clock of this device. */
  startedAt: z.number(),
  flowToken: z.string().min(1),
  redirectTo: z.string().optional(),
  option: z.custom<LoginEmailOption>(
    (value) => (value as LoginEmailOption | null)?.method === 'email'
  ),
  step: z.enum(['address', 'code']),
  address: z.string(),
  recipient: z.string(),
  codeSent: z.enum(['no', 'maybe', 'yes']),
  nextMailAt: z.number().nullable(),
})

export type SavedLoginEmailStep = z.infer<typeof savedStepSchema>

export function saveLoginEmailStep(step: SavedLoginEmailStep): void {
  try {
    window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(step))
  } catch {
    /* Storage may be disabled; a reload then starts the sign-in again. */
  }
}

export function forgetLoginEmailStep(): void {
  try {
    window.sessionStorage.removeItem(STORAGE_KEY)
  } catch {
    /* Storage may be disabled. */
  }
}

/** The step this tab was in; `expired` when it is too old to be finished. */
export function readLoginEmailStep(): SavedLoginEmailStep | 'expired' | null {
  try {
    const stored = window.sessionStorage.getItem(STORAGE_KEY)
    if (!stored) return null
    const step = savedStepSchema.safeParse(JSON.parse(stored))
    if (!step.success) return null
    const age = Date.now() - step.data.startedAt
    return age >= 0 && age < MAX_AGE_MS ? step.data : 'expired'
  } catch {
    return null
  }
}
