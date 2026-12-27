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
import { api, isAuthBundle } from '@/lib/api'
import {
  AuthOperationError,
  authRequestOptions,
} from '@/lib/secure-verification'
import { requireServerSuccess } from '@/lib/server-error-message'
import type { AuthBundle } from '@/stores/auth-store'

import {
  getLoginEmailOption,
  isLoginChallenge,
} from '../secure-verification/api'
import type { LoginChallenge } from '../secure-verification/types'

const loginStepOptions = { ...authRequestOptions, skipAuthRefresh: true }

/** Answer of POST /api/user/login/email/send; times in Unix seconds. */
export interface LoginEmailCodeSent {
  /** Masked, unless the user typed it */
  email: string
  expires_at: number
  resend_at: number
  /** The mail service did not confirm the mail; its code works if it arrives. */
  unconfirmed?: boolean
}

/**
 * Mails a new code for the pending sign-in: to the address of the account, or
 * to `email` while the step needs one. A refusal keeps its code and data.
 */
export async function sendLoginEmailCode(
  flowToken: string,
  email?: string
): Promise<LoginEmailCodeSent> {
  const res = await api.post(
    '/api/user/login/email/send',
    { flow_token: flowToken, ...(email ? { email } : {}) },
    loginStepOptions
  )
  return requireServerSuccess(res.data).data
}

/**
 * Checks the mailed code: it finishes the pending sign-in, or leads to its next
 * step when the site refuses the address the code went to.
 */
export async function verifyLoginEmailCode(
  flowToken: string,
  code: string,
  signal: AbortSignal
): Promise<AuthBundle | LoginChallenge> {
  const res = await api.post(
    '/api/user/login/email/verify',
    { flow_token: flowToken, code },
    { ...loginStepOptions, signal }
  )
  const result: unknown = requireServerSuccess(res.data).data
  if (isAuthBundle(result)) return result
  if (isLoginChallenge(result) && getLoginEmailOption(result)) return result
  throw new AuthOperationError('Login failed')
}
