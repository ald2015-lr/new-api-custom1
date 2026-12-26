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
import { zodResolver } from '@hookform/resolvers/zod'
import { Loader2, Mail } from 'lucide-react'
import { useEffect } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import type { z } from 'zod'

import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'

import { loginEmailFormSchema } from '../../constants'
import { formatWait } from '../../lib/auth-guard'
import type { LoginEmailCode } from '../hooks/use-login-email-code'
import { loginEmailProblemText } from '../lib/login-email-problem'
import { LoginEmailHint, LoginEmailProblemAlert } from './login-email-notes'

/** Asks for the address of an account that has none. */
export function LoginEmailAddressForm(props: { email: LoginEmailCode }) {
  const { t } = useTranslation()
  const { address, problem, sending, wait, sendTo } = props.email
  const form = useForm<z.infer<typeof loginEmailFormSchema>>({
    resolver: zodResolver(loginEmailFormSchema),
    defaultValues: { email: address },
  })
  const setError = form.setError

  useEffect(() => {
    if (problem?.part !== 'address') return
    setError(
      'email',
      { type: 'server', message: loginEmailProblemText(t, problem) },
      { shouldFocus: true }
    )
  }, [problem, setError, t])

  let action = t('Send code')
  if (wait.active) {
    action = t('New code in {{time}}', { time: formatWait(wait.secondsLeft) })
  }

  return (
    <Form {...form}>
      <form
        onSubmit={form.handleSubmit((values) => sendTo(values.email))}
        noValidate
        className='grid gap-4'
      >
        <p className='text-sm'>
          {t(
            'Your account has no email address yet. Add one to finish signing in: from now on a code sent to it confirms your sign-ins.'
          )}
        </p>
        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Email Address')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  type='email'
                  autoComplete='email'
                  autoFocus
                  readOnly={sending}
                  placeholder={t('name@example.com')}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <LoginEmailProblemAlert email={props.email} />
        <Button
          type='submit'
          size='lg'
          className='w-full'
          disabled={sending || wait.active}
        >
          {sending ? <Loader2 className='animate-spin' /> : <Mail />}
          {action}
        </Button>
        {props.email.codeSent !== 'no' && (
          <Button
            type='button'
            variant='link'
            disabled={sending}
            onClick={props.email.keepAddress}
          >
            {t('Enter the code already sent')}
          </Button>
        )}
        <LoginEmailHint />
      </form>
    </Form>
  )
}
