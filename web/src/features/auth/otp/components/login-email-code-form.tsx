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
import { REGEXP_ONLY_DIGITS } from 'input-otp'
import { Loader2 } from 'lucide-react'
import { useEffect, useId, useRef } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from '@/components/ui/input-otp'
import { Label } from '@/components/ui/label'

import { OTP_LENGTH } from '../../constants'
import { formatWait } from '../../lib/auth-guard'
import type { LoginEmailCode } from '../hooks/use-login-email-code'
import {
  LoginEmailChangeNote,
  LoginEmailHint,
  LoginEmailProblemAlert,
} from './login-email-notes'

/** The code in a pasted text: written `123 456`, or in a line of the mail. */
function pastedCode(text: string): string {
  const digits = text.normalize('NFKC').match(/\d+/g) ?? []
  return digits.find((run) => run.length === OTP_LENGTH) ?? digits.join('')
}

/** Asks for the mailed code and mails another one. */
export function LoginEmailCodeForm(props: { email: LoginEmailCode }) {
  const { t } = useTranslation()
  const inputId = useId()
  const input = useRef<HTMLInputElement>(null)
  const sendButton = useRef<HTMLButtonElement>(null)
  const { email } = props
  const { codeSent, sending, verifying, problem, wait } = email
  const busy = sending || verifying
  const invalid = problem?.part === 'code'

  // Once a request is answered the next thing to use has the focus: the code,
  // or the button that sends one.
  useEffect(() => {
    if (busy) return
    if (codeSent === 'yes') input.current?.focus()
    else sendButton.current?.focus()
  }, [busy, codeSent])

  const recipient = { email: email.recipient }
  let status = t(
    'To finish signing in, you need a 6-digit code sent to {{email}}.',
    recipient
  )
  if (sending) {
    status = t('Sending a 6-digit code to {{email}}...', recipient)
  } else if (codeSent === 'maybe') {
    status = t('If a code arrives at {{email}}, enter it here.', recipient)
  } else if (codeSent === 'yes') {
    status = t(
      'Enter the 6-digit code sent to {{email}}. Only the newest code works.',
      recipient
    )
  }

  let sendLabel = codeSent === 'no' ? t('Send code') : t('Send a new code')
  if (wait.active) {
    sendLabel = t('New code in {{time}}', {
      time: formatWait(wait.secondsLeft),
    })
  }

  return (
    <form
      className='grid gap-4'
      onSubmit={(event) => {
        event.preventDefault()
        email.submitCode()
      }}
    >
      <p role='status' className='text-sm wrap-anywhere'>
        {status}
      </p>
      {!email.binding && email.option.email_change_required && (
        <LoginEmailChangeNote option={email.option} />
      )}
      {codeSent !== 'no' && (
        <div className='grid gap-2'>
          <Label htmlFor={inputId}>{t('Verification code')}</Label>
          <InputOTP
            ref={input}
            id={inputId}
            maxLength={OTP_LENGTH}
            pattern={REGEXP_ONLY_DIGITS}
            pasteTransformer={pastedCode}
            value={email.code}
            onChange={email.enterCode}
            aria-invalid={invalid}
            containerClassName='w-full'
          >
            <InputOTPGroup className='min-w-0 flex-1'>
              {Array.from({ length: OTP_LENGTH }, (_, index) => (
                <InputOTPSlot
                  key={index}
                  index={index}
                  aria-invalid={invalid}
                  className='h-11 w-full max-w-11 text-lg'
                />
              ))}
            </InputOTPGroup>
          </InputOTP>
        </div>
      )}
      <LoginEmailProblemAlert email={email} />
      {codeSent !== 'no' && (
        <Button
          type='submit'
          size='lg'
          className='w-full'
          disabled={busy || email.code.length < OTP_LENGTH}
        >
          {verifying && <Loader2 className='animate-spin' />}
          {t('Verify')}
        </Button>
      )}
      <Button
        ref={sendButton}
        type='button'
        size='lg'
        variant={codeSent === 'yes' ? 'outline' : 'default'}
        className='w-full'
        disabled={busy || wait.active}
        onClick={email.resend}
      >
        {sending && <Loader2 className='animate-spin' />}
        {sendLabel}
      </Button>
      {email.binding && (
        <Button
          type='button'
          variant='link'
          disabled={busy}
          onClick={email.changeAddress}
        >
          {t('Use a different address')}
        </Button>
      )}
      <LoginEmailHint />
    </form>
  )
}
