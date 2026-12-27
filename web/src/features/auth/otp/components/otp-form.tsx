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
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import {
  useAuthStore,
  type PendingLoginVerification,
} from '@/stores/auth-store'

import { useAuthRedirect } from '../../hooks/use-auth-redirect'
import {
  getLoginEmailOption,
  SecureVerificationDialog,
  useSecureVerification,
} from '../../secure-verification'
import {
  forgetLoginEmailStep,
  readLoginEmailStep,
  type SavedLoginEmailStep,
} from '../lib/saved-login-email-step'
import { LoginEmailStep } from './login-email-step'

/** The email step as a sign-in begins it, null for another second step. */
function beginLoginEmailStep(
  pending: PendingLoginVerification
): SavedLoginEmailStep | null {
  const option = getLoginEmailOption(pending.challenge)
  if (!option) return null
  return {
    startedAt: Date.now(),
    flowToken: pending.challenge.flow_token,
    redirectTo: pending.redirectTo,
    option,
    step: option.email_required ? 'address' : 'code',
    address: '',
    recipient: option.email ?? '',
    codeSent: 'no',
    nextMailAt: null,
  }
}

export function OtpForm() {
  // Transfer the pending challenge from the navigation handoff into this page's
  // lifetime. After a reload only the email step can go on, from the storage of
  // the tab; leaving the page ends every one.
  const [pending] = useState(
    () => useAuthStore.getState().auth.pendingLoginVerification
  )
  const [emailStep] = useState(() =>
    pending ? beginLoginEmailStep(pending) : readLoginEmailStep()
  )

  if (emailStep && emailStep !== 'expired') {
    return <LoginEmailStep start={emailStep} />
  }
  return (
    <LoginFactorDialog pending={pending} expired={emailStep === 'expired'} />
  )
}

/** Finishes a sign-in with the account's authenticator code or passkey. */
function LoginFactorDialog(props: {
  pending: PendingLoginVerification | null
  /** The page was loaded again after the sign-in could be finished. */
  expired: boolean
}) {
  const { t } = useTranslation()
  const { pending, expired } = props
  const initialSessionID = useRef(
    useAuthStore.getState().auth.session?.sid
  ).current
  const sessionID = useAuthStore((state) => state.auth.session?.sid)
  const verification = useSecureVerification()
  const { requestLoginVerification, cancel } = verification
  const { handleLoginSuccess, redirectToLogin } = useAuthRedirect()
  const completed = useRef(false)

  useEffect(() => {
    if (completed.current) return
    if (!pending) {
      if (expired) {
        forgetLoginEmailStep()
        const ended = t('Login flow expired. Please sign in again.')
        toast.error(ended, { id: ended })
      }
      redirectToLogin()
      return
    }
    if (sessionID !== initialSessionID) {
      cancel()
      return
    }
    if (useAuthStore.getState().auth.pendingLoginVerification === pending) {
      useAuthStore.getState().auth.setPendingLoginVerification(null)
    }
    let active = true
    void (async () => {
      try {
        const bundle = await requestLoginVerification(pending.challenge)
        if (
          !active ||
          useAuthStore.getState().auth.session?.sid !== initialSessionID
        ) {
          return
        }
        if (!bundle) {
          redirectToLogin()
          return
        }
        completed.current = true
        await handleLoginSuccess(bundle, pending.redirectTo)
        toast.success(t('Signed in'))
      } catch (error) {
        if (!active) return
        handleServerError(AuthOperationError.from(error))
        redirectToLogin()
      }
    })()
    return () => {
      active = false
      cancel()
    }
  }, [
    pending,
    expired,
    initialSessionID,
    sessionID,
    requestLoginVerification,
    cancel,
    handleLoginSuccess,
    redirectToLogin,
    t,
  ])

  return <SecureVerificationDialog {...verification.dialogProps} />
}
