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
import type { TFunction } from 'i18next'
import { Loader2, Mail } from 'lucide-react'
import { useEffect, useMemo } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import type { z } from 'zod'

import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'

import { loginEmailFormSchema } from '../../constants'
import { formatWait } from '../../lib/auth-guard'
import { isNonNumericQQEmail } from '../../lib/validation'
import type { LoginEmailOption } from '../../secure-verification/types'
import type { LoginEmailCode } from '../hooks/use-login-email-code'
import { loginEmailProblemText } from '../lib/login-email-problem'
import { LoginEmailHint, LoginEmailProblemAlert } from './login-email-notes'

/** Why the account needs an address now. */
function addressReason(t: TFunction, option: LoginEmailOption): string {
  if (!option.email_change_required) {
    return t(
      'Your account has no email address yet. Add one to finish signing in: from now on a code sent to it confirms your sign-ins.'
    )
  }
  if (option.email_change_reason === 'qq_number') {
    return t(
      'Your old address is confirmed. This site now only supports QQ number mailboxes, so enter yours, for example 123456789@qq.com. It is the same mailbox as your old letter address: the emails arrive in the same inbox.'
    )
  }
  return t(
    'Your old address is confirmed, but this site no longer accepts it. Enter another one to finish signing in: it replaces the old address of your account.'
  )
}

/** Which addresses the site accepts, as far as the reason does not say it. */
function addressRules(t: TFunction, option: LoginEmailOption): string[] {
  const rules = option.email_rules
  const texts: string[] = []
  if (rules?.domains?.length) {
    const domains = rules.domains.map((domain) => `@${domain}`).join(', ')
    texts.push(t('Accepted here: {{domains}}', { domains }))
  }
  if (rules?.qq_number && option.email_change_reason !== 'qq_number') {
    texts.push(
      t('A QQ mailbox needs the QQ number, for example 123456789@qq.com.')
    )
  }
  if (rules?.no_alias) {
    texts.push(t('No dot or plus sign before the @.'))
  }
  return texts
}

/** Asks for the address of an account that has none, or for another one. */
export function LoginEmailAddressForm(props: { email: LoginEmailCode }) {
  const { t } = useTranslation()
  const { address, option, problem, sending, wait, sendTo } = props.email
  const rules = option.email_rules
  const schema = useMemo(
    () =>
      rules?.qq_number
        ? loginEmailFormSchema.refine(
            (values) => !isNonNumericQQEmail(values.email),
            {
              message:
                'QQ mail addresses must use the QQ number, for example 123456789@qq.com.',
              path: ['email'],
            }
          )
        : loginEmailFormSchema,
    [rules?.qq_number]
  )
  const form = useForm<z.infer<typeof loginEmailFormSchema>>({
    resolver: zodResolver(schema),
    defaultValues: { email: address },
  })
  const accepted = addressRules(t, option)
  const qqOnly =
    option.email_change_reason === 'qq_number' ||
    (rules?.qq_number && rules.domains?.join() === 'qq.com')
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
    action = t('Send code in {{time}}', { time: formatWait(wait.secondsLeft) })
  }

  return (
    <Form {...form}>
      <form
        onSubmit={form.handleSubmit((values) => sendTo(values.email))}
        noValidate
        className='grid gap-4'
      >
        <p className='text-sm'>{addressReason(t, option)}</p>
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
                  placeholder={
                    qqOnly ? '123456789@qq.com' : t('name@example.com')
                  }
                />
              </FormControl>
              {accepted.length > 0 && (
                <FormDescription className='whitespace-pre-line'>
                  {accepted.join('\n')}
                </FormDescription>
              )}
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
