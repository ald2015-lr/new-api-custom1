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
import { Loader2, ShieldAlert } from 'lucide-react'
import { useEffect, useId, useMemo } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { isNonNumericQQEmail } from '@/features/auth/lib/validation'
import { useStatus } from '@/hooks/use-status'
import { AuthOperationError } from '@/lib/secure-verification'
import {
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { updateUserEmail } from '../../api'
import type { User } from '../../types'
import { useUsers } from '../users-provider'

const normalizeEmail = (email: string) => email.trim().toLowerCase()

/** The server's rules that can be checked here; the server stays the authority. */
function userEmailSchema(currentEmail: string, qqNumberOnly: boolean) {
  return z
    .object({ email: z.string(), remove: z.boolean() })
    .superRefine((values, context) => {
      if (values.remove) return
      const email = normalizeEmail(values.email)
      let message = ''
      if (!z.string().email().max(50).safeParse(email).success) {
        message = 'Please enter a valid email address'
      } else if (qqNumberOnly && isNonNumericQQEmail(email)) {
        message =
          'QQ mail addresses must use the QQ number, for example 123456789@qq.com.'
      } else if (email === normalizeEmail(currentEmail)) {
        message = 'This is already the email address of this user.'
      }
      if (message) {
        context.addIssue({ code: 'custom', path: ['email'], message })
      }
    })
}
type UserEmailValues = z.infer<ReturnType<typeof userEmailSchema>>
const EMPTY_FORM: UserEmailValues = { email: '', remove: false }

interface UserEmailDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: Pick<User, 'id' | 'username'>
  currentEmail: string
  /** Called with the stored address, empty when it was removed. */
  onSaved: (email: string) => void
}

export function UserEmailDialog(props: UserEmailDialogProps) {
  const { t } = useTranslation()
  const { requestVerification } = useUsers()
  const { status } = useStatus()
  const removeId = useId()
  const qqNumberOnly = Boolean(status?.email_qq_numeric_only)
  const schema = useMemo(
    () => userEmailSchema(props.currentEmail, qqNumberOnly),
    [props.currentEmail, qqNumberOnly]
  )
  const form = useForm<UserEmailValues>({
    resolver: zodResolver(schema),
    defaultValues: EMPTY_FORM,
  })
  const reset = form.reset
  useEffect(() => {
    if (props.open) reset(EMPTY_FORM)
  }, [props.open, reset])

  const remove = form.watch('remove')
  const pending = form.formState.isSubmitting

  const submit = async (values: UserEmailValues) => {
    const email = values.remove ? '' : normalizeEmail(values.email)
    try {
      const proof = await requestVerification({
        scope: 'admin.user.email.update',
        context: { user_id: props.user.id, email },
        title: t('Verify to change email address'),
        description: t(
          'Confirm your identity before changing the account {{username}}.',
          { username: props.user.username }
        ),
      })
      if (!proof) return // cancelled: back to the form as it was
      requireServerSuccess(
        await updateUserEmail(props.user.id, email, proof.proof_token)
      )
    } catch (error) {
      form.setError('email', {
        type: 'server',
        message: getServerErrorMessage(
          AuthOperationError.from(error),
          t('Failed to change the email address')
        ),
      })
      return
    }
    toast.success(
      email ? t('Email address changed') : t('Email address removed')
    )
    props.onSaved(email)
    props.onOpenChange(false)
  }

  return (
    <Dialog
      // Open below the verification dialog too: closing for it would give the
      // focus back to the drawer, away from the code field.
      open={props.open}
      onOpenChange={(open) => {
        if (open || !pending) props.onOpenChange(open)
      }}
      title={t('Change email address')}
      description={`${props.user.username} (ID: ${props.user.id})`}
      contentClassName='sm:max-w-md'
      descriptionClassName='[overflow-wrap:anywhere]'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            disabled={pending}
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='submit'
            form='user-email-form'
            variant={remove ? 'destructive' : 'default'}
            disabled={pending}
          >
            {pending && <Loader2 className='size-4 animate-spin' />}
            {remove ? t('Remove email address') : t('Change email address')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id='user-email-form'
          noValidate
          onSubmit={form.handleSubmit(submit)}
          className='space-y-4'
        >
          <Alert role='note'>
            <ShieldAlert aria-hidden='true' />
            <AlertTitle>
              {t('Make sure first that this person owns the account')}
            </AlertTitle>
            <AlertDescription>
              {t(
                'Password reset emails will go to the new address: whoever can read them can take over the account.'
              )}
            </AlertDescription>
          </Alert>

          <div className='space-y-1 text-sm'>
            <p className='text-muted-foreground'>
              {t('Current email address')}
            </p>
            <p className='font-medium [overflow-wrap:anywhere]'>
              {props.currentEmail || t('None')}
            </p>
            {props.currentEmail && (
              <p className='text-muted-foreground text-xs'>
                {t(
                  'It gets an email that an administrator changed the address.'
                )}
              </p>
            )}
          </div>

          <FormField
            control={form.control}
            name='email'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('New email address')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    type='email'
                    autoComplete='off'
                    disabled={pending || remove}
                    placeholder={
                      qqNumberOnly ? '123456789@qq.com' : 'name@example.com'
                    }
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          {props.currentEmail && (
            <FormField
              control={form.control}
              name='remove'
              render={({ field }) => (
                <div className='flex items-start gap-2 rounded-lg border p-3'>
                  <Checkbox
                    id={removeId}
                    checked={field.value}
                    onCheckedChange={(checked) => {
                      field.onChange(checked === true)
                      form.clearErrors('email')
                    }}
                    disabled={pending}
                    aria-describedby={`${removeId}-hint`}
                  />
                  <div className='space-y-1'>
                    <Label htmlFor={removeId} className='leading-5'>
                      {t('Only remove the current address')}
                    </Label>
                    <p
                      id={`${removeId}-hint`}
                      className='text-muted-foreground text-xs'
                    >
                      {t(
                        'The account then has no email address, and a forgotten password cannot be reset by email until a new one is added.'
                      )}
                    </p>
                  </div>
                </div>
              )}
            />
          )}
        </form>
      </Form>
    </Dialog>
  )
}
