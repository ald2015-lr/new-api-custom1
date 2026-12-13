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
import { useNavigate } from '@tanstack/react-router'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { resetPasswordWithLink } from '@/features/auth/api'
import { serverText } from '@/features/auth/lib/auth-guard'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import { createServerError } from '@/lib/server-error-message'

import { AuthLayout } from '../auth-layout'
import { readResetLinkFailure, type ResetLinkFailure } from './lib/reset-link'

type ResetPasswordConfirmProps = {
  /** Token of the email link; the link carries no address. */
  token?: string
}

/**
 * The page the reset email links to. Nothing is sent until the user taps
 * confirm, so a mail scanner that opens the link uses nothing up. The new
 * password is shown once, selectable, with a copy button: an automatic copy
 * after the answer fails in chat apps' in-app browsers, which allow the
 * clipboard only during a tap.
 *
 * The page is left by full page loads only: the no-referrer policy of this
 * document (response header and meta tag) would otherwise stay in force for
 * every later page of the tab, and payment form posts would carry
 * `Origin: null`.
 */
export function ResetPasswordConfirm(props: ResetPasswordConfirmProps) {
  const { t, i18n } = useTranslation()
  const navigate = useNavigate()
  const { status } = useStatus()
  const [result, setResult] = useState<{ password: string; email: string }>()
  const [failure, setFailure] = useState<ResetLinkFailure>()
  const [loading, setLoading] = useState(false)
  const [copied, setCopied] = useState<boolean>()
  // A second tap before React renders the disabled button sends nothing.
  const inFlight = useRef(false)
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)

  async function handleSubmit() {
    if (!props.token || inFlight.current) return
    inFlight.current = true
    setLoading(true)
    try {
      const reply = await resetPasswordWithLink(props.token)
      if (reply?.success && typeof reply.data === 'string') {
        setResult({ password: reply.data, email: reply.email ?? '' })
        return
      }
      const linkFailure = readResetLinkFailure(reply)
      if (linkFailure) {
        setFailure(linkFailure)
      } else {
        handleServerError(createServerError(reply, t('Request failed')))
      }
    } catch (error) {
      handleServerError(AuthOperationError.from(error))
    } finally {
      inFlight.current = false
      setLoading(false)
    }
  }

  const backToLogin = (
    <Button
      variant='link'
      className='w-full'
      onClick={() =>
        navigate({ to: '/sign-in', replace: true, reloadDocument: true })
      }
    >
      {t('Back to login')}
    </Button>
  )

  return (
    <AuthLayout reloadDocument>
      <meta name='referrer' content='no-referrer' />
      <div className='w-full space-y-8'>
        <div className='space-y-2'>
          <h2 className='text-center text-2xl font-semibold tracking-tight sm:text-left'>
            {t('Reset password')}
          </h2>
          <p className='text-muted-foreground text-left text-sm sm:text-base'>
            {result
              ? t('auth.resetPasswordConfirm.success')
              : t('auth.resetPasswordConfirm.description')}
          </p>
        </div>

        {result && (
          <div className='space-y-4'>
            {/* Where the confirm button was: a tap here selects, never leaves. */}
            <div className='space-y-2'>
              <Label htmlFor='new-password'>{t('New password')}</Label>
              <div className='flex gap-2'>
                <Input
                  id='new-password'
                  value={result.password}
                  readOnly
                  autoComplete='off'
                  autoCapitalize='off'
                  spellCheck={false}
                  className='font-mono'
                  onFocus={(event) => event.currentTarget.select()}
                />
                <CopyButton
                  value={result.password}
                  variant='outline'
                  aria-label={t('Copy password')}
                  onCopyResult={setCopied}
                />
              </div>
            </div>
            <div aria-live='polite' className='space-y-2 text-sm'>
              {copied === true && (
                <p>{t('Password has been copied to clipboard')}</p>
              )}
              {copied === false && (
                <p className='text-destructive'>
                  {t(
                    'Copy failed. Press and hold the password to select and copy it, or write it down before leaving this page.'
                  )}
                </p>
              )}
              <p className='font-medium'>
                {t(
                  'Save this password now: it is shown only once, and opening the reset link again will not show it.'
                )}
              </p>
              {status?.password_login_enabled && result.email && (
                <p>
                  {t('Sign in with {{email}} and this password.', {
                    email: result.email,
                  })}
                </p>
              )}
            </div>
            {backToLogin}
          </div>
        )}

        {failure && (
          <div className='space-y-4'>
            <Alert variant='destructive'>
              <AlertDescription>
                <p>{serverText(t, failure.message)}</p>
                {failure.usedAt !== undefined && (
                  <p>
                    {t('Used at {{time}}', {
                      time: new Date(failure.usedAt * 1000).toLocaleString(
                        locale
                      ),
                    })}
                  </p>
                )}
              </AlertDescription>
            </Alert>
            <Button
              className='w-full'
              onClick={() =>
                navigate({ to: '/forgot-password', reloadDocument: true })
              }
            >
              {t('Request a new reset email')}
            </Button>
            {backToLogin}
          </div>
        )}

        {!result && !failure && (
          <div className='space-y-4'>
            {!props.token && (
              <Alert variant='destructive'>
                <AlertDescription>
                  {t(
                    'Invalid reset link, please request a new password reset.'
                  )}
                </AlertDescription>
              </Alert>
            )}
            <Button
              className='w-full'
              onClick={handleSubmit}
              disabled={loading || !props.token}
            >
              {t('auth.resetPasswordConfirm.confirm')}
            </Button>
            {backToLogin}
          </div>
        )}
      </div>
    </AuthLayout>
  )
}
