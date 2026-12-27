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
import { Link } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription } from '@/components/ui/alert'

import { LOGIN_EMAIL_LIMIT, readAuthGuardRefusal } from '../../lib/auth-guard'
import type { LoginEmailOption } from '../../secure-verification/types'
import type { LoginEmailCode } from '../hooks/use-login-email-code'
import { loginEmailProblemText } from '../lib/login-email-problem'

/** Why the last request failed; a wait is not shown longer than it lasts. */
export function LoginEmailProblemAlert(props: { email: LoginEmailCode }) {
  const { t } = useTranslation()
  const { email } = props
  const { problem, wait } = email
  // The address field shows its own refusals.
  if (!problem || problem.part === 'address') return null
  if (problem.timed && !wait.active) return null
  // Whoever knows the password can use up the codes. A new password ends that
  // and clears the limit; it needs the address the account has.
  const offersReset =
    readAuthGuardRefusal(problem.error)?.code === LOGIN_EMAIL_LIMIT &&
    (!email.binding || email.option.email_change_required)
  return (
    <Alert variant='destructive'>
      <AlertDescription>
        <p>{loginEmailProblemText(t, problem)}</p>
        {offersReset && (
          <p>
            {t(
              'If you did not request them, somebody else may know your password. Reset it, then you can get a new code right away.'
            )}{' '}
            <Link to='/forgot-password'>{t('Forgot password?')}</Link>
          </p>
        )}
      </AlertDescription>
    </Alert>
  )
}

/** Says before the code that the address has to be replaced after it. */
export function LoginEmailChangeNote(props: { option: LoginEmailOption }) {
  const { t } = useTranslation()
  return (
    <Alert role='note'>
      <AlertDescription>
        {props.option.email_change_reason === 'qq_number'
          ? t(
              'This site now only supports QQ number mailboxes. After this code you have to switch to yours.'
            )
          : t(
              'This site no longer accepts this address. After this code you have to switch to one it accepts.'
            )}
      </AlertDescription>
    </Alert>
  )
}

/** The way on for somebody whose mail does not arrive. */
export function LoginEmailHint() {
  const { t } = useTranslation()
  return (
    <p className='text-muted-foreground text-sm'>
      {t(
        'No email? It can take a few minutes, and it may be in your spam folder. If it does not arrive, contact the administrator.'
      )}
    </p>
  )
}
