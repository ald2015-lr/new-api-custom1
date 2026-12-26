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
import {
  useAuthStore,
  type AuthBundle,
  type PendingLoginVerification,
} from '@/stores/auth-store'

import { useAuthRedirect } from '../../hooks/use-auth-redirect'
import { readAuthGuardRefusal, serverText } from '../../lib/auth-guard'
import type { LoginEmailOption } from '../../secure-verification/types'
import { useLoginEmailCode } from '../hooks/use-login-email-code'
import { LoginEmailAddressForm } from './login-email-address-form'
import { LoginEmailCodeForm } from './login-email-code-form'

/** The server's text for any ended flow; it does not say to sign in again. */
const FLOW_EXPIRED = 'Verification flow expired'

interface LoginEmailStepProps {
  pending: PendingLoginVerification
  option: LoginEmailOption
}

/** Finishes a sign-in with a code mailed to the address of the account. */
export function LoginEmailStep(props: LoginEmailStepProps) {
  const { t } = useTranslation()
  const pending = props.pending
  const { handleLoginSuccess, redirectToLogin } = useAuthRedirect()
  const initialSessionID = useRef(
    useAuthStore.getState().auth.session?.sid
  ).current
  const sessionID = useAuthStore((state) => state.auth.session?.sid)
  const completed = useRef(false)

  const email = useLoginEmailCode({
    flowToken: pending.challenge.flow_token,
    option: props.option,
    onVerified: async (bundle: AuthBundle) => {
      if (useAuthStore.getState().auth.session?.sid !== initialSessionID) return
      completed.current = true
      await handleLoginSuccess(bundle, pending.redirectTo)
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
    // Only this page may use the challenge; it is not kept in the browser.
    if (useAuthStore.getState().auth.pendingLoginVerification === pending) {
      useAuthStore.getState().auth.setPendingLoginVerification(null)
    }
  }, [pending])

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
