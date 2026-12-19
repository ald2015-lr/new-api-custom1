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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ShieldAlert } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { handleServerError } from '@/lib/handle-server-error'
import { ROLE } from '@/lib/roles'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { updateSystemOption } from '../api'
import { getOptionValue, useSystemOptions } from '../hooks/use-system-options'

const REVIEW_REQUIRED_KEY = 'PrivilegedSignInReviewRequired'

/**
 * Warns that OIDC, custom OAuth and WeChat sign-ins into administrator and
 * root accounts, and password reset emails to them, are paused: an
 * administrator changed sign-in or email delivery settings, which could
 * otherwise let them sign in as root or reset root's password. Only root may
 * mark the settings reviewed; the server refuses that write to anyone else.
 */
export function PrivilegedSignInReviewNotice() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const isRoot = useAuthStore(
    (state) => state.auth.user?.role === ROLE.SUPER_ADMIN
  )
  const [confirmOpen, setConfirmOpen] = useState(false)
  const { data } = useSystemOptions()
  const reviewRequired = getOptionValue(data?.data, {
    [REVIEW_REQUIRED_KEY]: false,
  })[REVIEW_REQUIRED_KEY]
  const markReviewed = useMutation({
    mutationFn: async () =>
      requireServerSuccess(
        await updateSystemOption({ key: REVIEW_REQUIRED_KEY, value: false })
      ),
    onSuccess: async () => {
      setConfirmOpen(false)
      toast.success(t('Sign-in settings marked as reviewed'))
      await queryClient.invalidateQueries({ queryKey: ['system-options'] })
    },
    onError: (error: Error) =>
      handleServerError(error, t('Failed to update setting')),
  })

  if (!reviewRequired) return null

  return (
    <>
      <Alert>
        <ShieldAlert aria-hidden='true' />
        <AlertTitle>{t('Sign-in settings need root review')}</AlertTitle>
        <AlertDescription>
          <p>
            {t(
              'An administrator changed sign-in or email delivery settings. Until root reviews them and confirms, administrator and root accounts cannot sign in with OIDC, custom OAuth or WeChat, and password reset emails are not sent to them.'
            )}
          </p>
          {isRoot && (
            <Button
              type='button'
              variant='outline'
              size='sm'
              className='mt-2'
              onClick={() => setConfirmOpen(true)}
            >
              {t('Mark as reviewed')}
            </Button>
          )}
        </AlertDescription>
      </Alert>
      {isRoot && (
        <ConfirmDialog
          open={confirmOpen}
          onOpenChange={setConfirmOpen}
          title={t('Mark sign-in settings as reviewed?')}
          desc={t(
            'Confirm that the OIDC, custom OAuth, WeChat, email delivery and server address settings are correct.'
          )}
          confirmText={t('Mark as reviewed')}
          isLoading={markReviewed.isPending}
          handleConfirm={() => markReviewed.mutate()}
        />
      )}
    </>
  )
}
