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
import { createFileRoute, useNavigate, useSearch } from '@tanstack/react-router'
import i18next from 'i18next'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { wechatLoginByCode } from '@/features/auth/api'
import { sanitizeAuthRedirect } from '@/features/auth/lib/auth-redirect'
import { applyAuthBundle, isAuthBundle } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import { createServerError } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

function OAuthComponent() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const search = useSearch({ from: '/(auth)/oauth' }) as {
    redirect?: string
    provider?: 'github' | 'discord' | 'oidc' | 'linuxdo' | 'telegram' | 'wechat'
    code?: string
    state?: string
  }
  // A WeChat code link is not bound to this browser: when someone is signed
  // in, ask before it replaces their account.
  const [signedInAs] = useState(() => {
    const user = useAuthStore.getState().auth.user
    return user ? user.display_name || user.username : null
  })
  const [switchConfirmed, setSwitchConfirmed] = useState(false)
  const awaitingConfirmation =
    search?.provider === 'wechat' &&
    Boolean(search.code) &&
    signedInAs !== null &&
    !switchConfirmed

  useEffect(() => {
    if (awaitingConfirmation) return
    ;(async () => {
      try {
        if (search?.provider === 'wechat' && search.code) {
          const res = await wechatLoginByCode(search.code)
          if (res?.success && isAuthBundle(res.data)) {
            applyAuthBundle(res.data)
            const target =
              sanitizeAuthRedirect(search?.redirect, window.location.origin) ??
              '/dashboard'
            navigate({ href: target, replace: true })
            return
          }
          throw createServerError(res, i18next.t('OAuth failed'))
        }
        handleServerError(new AuthOperationError(i18next.t('OAuth failed')))
      } catch (error: unknown) {
        handleServerError(
          AuthOperationError.from(error, i18next.t('OAuth failed'))
        )
      }
      navigate({ to: '/sign-in', replace: true })
    })()
  }, [awaitingConfirmation, navigate, search])

  return (
    <ConfirmDialog
      open={awaitingConfirmation}
      onOpenChange={(open) => {
        if (!open) void navigate({ to: '/dashboard', replace: true })
      }}
      title={t('Switch account?')}
      desc={t(
        'You are signed in as {{name}}. Sign in with this {{provider}} account instead?',
        { name: signedInAs ?? '', provider: 'WeChat' }
      )}
      confirmText={t('Switch account')}
      handleConfirm={() => setSwitchConfirmed(true)}
    />
  )
}

export const Route = createFileRoute('/(auth)/oauth')({
  component: OAuthComponent,
})
