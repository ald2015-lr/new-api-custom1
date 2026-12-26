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
import { Loader2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { OTP_LENGTH } from '@/features/auth/constants'
import { MailedCodeInput } from '@/features/auth/otp/components/mailed-code-input'
import {
  createServerError,
  getServerErrorMessage,
  getServerErrorSources,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { updateSystemOption } from '../api'
import type { SaveRequest } from '../hooks/use-update-option'
import type { MailTest, UpdateOptionResponse } from '../types'

/**
 * Asks for the code of a test email and saves with it. Reading the code is the
 * proof that these emails arrive; until then nothing has changed.
 */
export function MailTestDialog(props: {
  request: SaveRequest
  test: MailTest
  onSaved: (response: UpdateOptionResponse) => void
  onFailed: (error: unknown) => void
}) {
  const { t } = useTranslation()
  const { request, test, onSaved, onFailed } = props
  const input = useRef<HTMLInputElement>(null)
  const [code, setCode] = useState('')
  const [saving, setSaving] = useState(false)
  const [wrong, setWrong] = useState<string | null>(null)

  useEffect(() => {
    if (wrong) input.current?.focus()
  }, [wrong])

  const save = async (value: string) => {
    if (saving || value.length < OTP_LENGTH) return
    setSaving(true)
    setWrong(null)
    try {
      onSaved(
        requireServerSuccess(
          await updateSystemOption(request, {
            flow_token: test.flow_token,
            code: value,
          })
        )
      )
    } catch (error) {
      const isWrong = getServerErrorSources(error).some(
        (source) => source.code === 'MAIL_TEST_CODE_INVALID'
      )
      if (!isWrong) {
        onFailed(error)
        return
      }
      setSaving(false)
      setCode('')
      setWrong(getServerErrorMessage(error))
    }
  }

  const cancel = () => {
    if (saving) return
    const message = 'The code from the test email was not entered.'
    onFailed(createServerError({ message, message_key: message }))
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) cancel()
      }}
      title={t('Enter the code from the test email')}
      description={t(
        'A test email with a 6-digit code was sent to {{email}}. Open that mailbox now and enter the code: it proves that sign-in codes arrive. Nothing is saved before that.',
        { email: test.email }
      )}
      contentClassName='sm:max-w-md'
      initialFocus={input}
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            disabled={saving}
            onClick={cancel}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='button'
            disabled={saving || code.length < OTP_LENGTH}
            onClick={() => void save(code)}
          >
            {saving && <Loader2 className='animate-spin' />}
            {t('Save Changes')}
          </Button>
        </>
      }
    >
      <div className='grid gap-4'>
        <MailedCodeInput
          ref={input}
          value={code}
          onChange={(value) => {
            if (saving) return
            setCode(value)
            if (value !== code) void save(value)
          }}
          invalid={wrong !== null}
        />
        {wrong && (
          <Alert variant='destructive'>
            <AlertDescription>{wrong}</AlertDescription>
          </Alert>
        )}
        <p className='text-muted-foreground text-sm'>
          {t(
            'No email? Look in the spam folder. If it does not arrive, or you cannot open this mailbox, cancel and change the email address of your own account or the mail settings first.'
          )}
        </p>
      </div>
    </Dialog>
  )
}
