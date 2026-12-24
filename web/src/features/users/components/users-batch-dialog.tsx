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
import { useMutation } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Checkbox } from '@/components/ui/checkbox'
import { Label } from '@/components/ui/label'
import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import { createServerError } from '@/lib/server-error-message'

import { manageUsersBatch } from '../api'
import { ERROR_MESSAGES, USER_STATUS } from '../constants'
import { describeBatchFailures, listNames } from '../lib'
import type { ManageUsersBatchResult, UsersBatchRequest } from '../types'
import { useUsers } from './users-provider'

/** Confirms and runs an action on the users of the provider's batchRequest. */
export function UsersBatchDialog() {
  const { batchRequest } = useUsers()
  // Remounted per request, so the checkbox starts unchecked every time.
  return batchRequest ? (
    <BatchConfirmation
      key={`${batchRequest.action}:${batchRequest.users.map((user) => user.id).join()}`}
      request={batchRequest}
    />
  ) : null
}

function BatchConfirmation(props: { request: UsersBatchRequest }) {
  const { t } = useTranslation()
  const linkedId = useId()
  const {
    setBatchRequest,
    triggerRefresh,
    requestVerification,
    verificationActive,
  } = useUsers()
  const { action, users } = props.request
  const [includeLinked, setIncludeLinked] = useState(false)

  const disabledUsers = users.filter(
    (user) => user.status === USER_STATUS.DISABLED
  )
  const hasLinked = users.some((user) => (user.linked_ban_count ?? 0) > 0)
  // Every user is enabled already: only the accounts disabled together with
  // them are left to enable.
  const linkedOnly = action === 'enable' && disabledUsers.length === 0
  const withLinked =
    action === 'enable' && hasLinked && (linkedOnly || includeLinked)
  const targets =
    action === 'enable' && !withLinked ? disabledUsers : [...users]
  const names = listNames(
    t,
    (linkedOnly ? users : targets).map((user) => user.username)
  )

  const batch = useMutation({
    mutationFn: async (): Promise<ManageUsersBatchResult | null> => {
      const payload = {
        ids: targets.map((user) => user.id),
        action,
        include_linked: withLinked,
      }
      const proof = await requestVerification({
        scope: 'admin.user.batch',
        context: {
          user_ids: payload.ids,
          action: payload.action,
          include_linked: payload.include_linked,
        },
        title: t('Verify to manage users'),
        description: t(
          'Confirm your identity before changing {{count}} accounts.',
          { count: payload.ids.length }
        ),
      })
      if (!proof) return null
      const response = await manageUsersBatch(payload, proof.proof_token)
      if (!response.success || !response.data) {
        throw createServerError(response)
      }
      return response.data
    },
    onSuccess: (result) => {
      if (!result) return // verification cancelled: back to the confirmation
      const changed = result.changed + result.linked_changed
      if (changed > 0) {
        const messages = {
          enable: t('Enabled {{count}} users', { count: changed }),
          disable: t('Disabled {{count}} users', { count: changed }),
          delete: t('Deleted {{count}} users', { count: changed }),
        }
        toast.success(messages[action])
      } else if (result.failed.length === 0 && result.remaining === 0) {
        toast.info(t('Nothing to change: the users already have this status'))
      }
      if (result.failed.length > 0) {
        toast.warning(
          t('Not changed: {{users}}', {
            users: describeBatchFailures(t, result.failed),
            interpolation: { escapeValue: false },
          })
        )
      }
      if (result.remaining > 0) {
        toast.warning(
          t(
            '{{count}} users are left because it took too long. Run the action again for them.',
            { count: result.remaining }
          )
        )
      } else {
        props.request.onDone?.()
      }
      setBatchRequest(null)
      triggerRefresh()
    },
    onError: (error) => {
      handleServerError(
        AuthOperationError.from(error),
        t(ERROR_MESSAGES.UNEXPECTED)
      )
    },
  })

  let title = ''
  let description = ''
  let confirmText = ''
  switch (action) {
    case 'enable':
      title = linkedOnly
        ? t('Enable the accounts disabled together with these users?')
        : t('Enable {{count}} users?', { count: disabledUsers.length })
      description = t(
        'They can sign in and use their API keys again. Accounts disabled for invite abuse are exempt from automatic invite bans from then on.'
      )
      confirmText = t('Enable')
      break
    case 'disable':
      title = t('Disable {{count}} users?', { count: targets.length })
      description = t(
        'They are signed out and their API keys stop working until you enable them again.'
      )
      confirmText = t('Disable')
      break
    case 'delete':
      title = t('Delete {{count}} users?', { count: targets.length })
      description = t(
        'The accounts and their API keys are deleted permanently. This action cannot be undone.'
      )
      confirmText = t('Delete')
      break
  }

  const linkedCount =
    users.length === 1 ? (users[0].linked_ban_count ?? 0) : null
  return (
    <ConfirmDialog
      open={!verificationActive}
      onOpenChange={(open) => {
        if (!open && !batch.isPending) setBatchRequest(null)
      }}
      title={title}
      desc={
        <div className='space-y-2'>
          <p className='text-foreground font-medium [overflow-wrap:anywhere]'>
            {names}
          </p>
          {linkedOnly && linkedCount !== null && (
            <p>
              {t('Accounts still disabled: {{count}}', { count: linkedCount })}
            </p>
          )}
          <p>{description}</p>
        </div>
      }
      confirmText={confirmText}
      destructive={action !== 'enable'}
      isLoading={batch.isPending}
      handleConfirm={() => batch.mutate()}
    >
      {action === 'enable' && hasLinked && !linkedOnly && (
        <div className='flex items-start gap-2 rounded-lg border p-3'>
          <Checkbox
            id={linkedId}
            checked={includeLinked}
            onCheckedChange={(checked) => setIncludeLinked(checked === true)}
            disabled={batch.isPending}
            aria-describedby={`${linkedId}-hint`}
          />
          <div className='space-y-1'>
            <Label htmlFor={linkedId} className='leading-5'>
              {linkedCount === null
                ? t('Also enable the accounts disabled together with them')
                : t(
                    'Also enable the {{count}} accounts disabled together with this user',
                    { count: linkedCount }
                  )}
            </Label>
            <p
              id={`${linkedId}-hint`}
              className='text-muted-foreground text-xs'
            >
              {t(
                'The inviter and the invited users that the invite abuse rule disabled as one group.'
              )}
            </p>
          </div>
        </div>
      )}
    </ConfirmDialog>
  )
}
