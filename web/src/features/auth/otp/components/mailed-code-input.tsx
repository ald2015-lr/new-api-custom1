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
import { useId, type Ref } from 'react'
import { useTranslation } from 'react-i18next'

import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from '@/components/ui/input-otp'
import { Label } from '@/components/ui/label'

import { OTP_LENGTH } from '../../constants'

/** The code in a pasted text: written `123 456`, or in a line of the mail. */
function pastedCode(text: string): string {
  const digits = text.normalize('NFKC').match(/\d+/g) ?? []
  return digits.find((run) => run.length === OTP_LENGTH) ?? digits.join('')
}

/** The labelled field for a 6-digit code from an email. */
export function MailedCodeInput(props: {
  value: string
  onChange: (value: string) => void
  invalid: boolean
  ref?: Ref<HTMLInputElement>
}) {
  const { t } = useTranslation()
  const inputId = useId()
  return (
    <div className='grid gap-2'>
      <Label htmlFor={inputId}>{t('Verification code')}</Label>
      <InputOTP
        ref={props.ref}
        id={inputId}
        maxLength={OTP_LENGTH}
        pattern={REGEXP_ONLY_DIGITS}
        pasteTransformer={pastedCode}
        value={props.value}
        onChange={props.onChange}
        aria-invalid={props.invalid}
        containerClassName='w-full'
      >
        <InputOTPGroup className='max-w-66 min-w-0 flex-1'>
          {Array.from({ length: OTP_LENGTH }, (_, index) => (
            <InputOTPSlot
              key={index}
              index={index}
              aria-invalid={props.invalid}
              className='h-11 w-full max-w-11 text-lg'
            />
          ))}
        </InputOTPGroup>
      </InputOTP>
    </div>
  )
}
