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
import { useEffect, useEffectEvent, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

import { useAuthRedirect } from '../../hooks/use-auth-redirect'
import { readAuthGuardRefusal, serverText } from '../../lib/auth-guard'
import { useLoginEmailCode } from '../hooks/use-login-email-code'
import type { SavedLoginEmailStep } from '../lib/saved-login-email-step'
import { LoginEmailAddressForm } from './login-email-address-form'
import { LoginEmailCodeForm } from './login-email-code-form'

/** The server's text for any ended flow; it does not say to sign in again. */
const FLOW_EXPIRED = 'Verification flow expired'

/** Finishes a sign-in with a code mailed to the address of the account. */
export function LoginEmailStep(props: { start: SavedLoginEmailStep }) {
  const { t } = useTranslation()
  const { handleLoginSuccess, redirectToLogin } = useAuthRedirect()
  const initialSessionID = useRef(
    useAuthStore.getState().auth.session?.sid
  ).current
  const sessionID = useAuthStore((state) => state.auth.session?.sid)
  const completed = useRef(false)

  const email = useLoginEmailCode({
    start: props.start,
    onVerified: async (bundle: AuthBundle) => {
      if (useAuthStore.getState().auth.session?.sid !== initialSessionID) return
      completed.current = true
      await handleLoginSuccess(bundle, props.start.redirectTo)
      toast.success(t('Signed in'))
    },
    onEnded: (error: unknown) => {
      const message = readAuthGuardRefusal(error)?.message
      const title =
        message?.key && message.key !== FLOW_EXPIRED
          ? serverText(t, message)
          : t('Login flow expired. Please sign in again.')
      handleServerError(error, undefined, { title })
      redirectToLogin()
    },
  })

  useEffect(() => {
    // Only this page may use the challenge.
    useAuthStore.getState().auth.setPendingLoginVerification(null)
  }, [])

  const leaveOnOtherSession = useEffectEvent(() => {
    if (completed.current || sessionID === initialSessionID) return
    // Another tab signed this browser in.
    email.cancel()
    redirectToLogin()
  })
  useEffect(() => leaveOnOtherSession(), [sessionID])

  return email.step === 'address' ? (
    <LoginEmailAddressForm email={email} />
  ) : (
    <LoginEmailCodeForm email={email} />
  )
}
