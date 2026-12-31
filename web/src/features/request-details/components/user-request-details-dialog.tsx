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
import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { formatTimestampToDate } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { setRequestDetailEnabled } from '../api'
import {
  REQUEST_DETAIL_USERS_KEY,
  useRequestDetailUser,
} from '../hooks/use-request-detail-user'
import type { RequestDetailUser } from '../types'
import { RecordedRequests } from './recorded-requests'

type TargetUser = { id: number; username: string }

interface UserRequestDetailsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: TargetUser
}

/** The switch for a user's detailed logs, and the requests recorded so far. */
export function UserRequestDetailsDialog(props: UserRequestDetailsDialogProps) {
  const { t } = useTranslation()
  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('Detailed logs')}
      description={`${props.user.username} (ID: ${props.user.id})`}
      descriptionClassName='[overflow-wrap:anywhere]'
      contentClassName='sm:max-w-3xl'
      contentHeight='min(76dvh, 760px)'
      bodyClassName='space-y-4'
    >
      <UserRequestDetails key={props.user.id} user={props.user} />
    </Dialog>
  )
}

function UserRequestDetails(props: { user: TargetUser }) {
  const { t } = useTranslation()
  const isRoot = useAuthStore(
    (state) => state.auth.user?.role === ROLE.SUPER_ADMIN
  )
  const state = useRequestDetailUser(props.user.id)

  if (state.isLoading) return <LoadingState />
  if (state.isError && !state.data) {
    return (
      <ErrorState
        title={t('Failed to load')}
        description={getServerErrorMessage(
          state.error,
          t('Please try again later.')
        )}
        onRetry={() => void state.refetch()}
      />
    )
  }
  return (
    <>
      {isRoot ? (
        <RecordingSwitch user={props.user} state={state.data} />
      ) : (
        <p className='text-sm'>
          {state.data?.enabled
            ? t('Detailed logs are on since {{time}}.', {
                time: formatTimestampToDate(state.data.enabled_at),
              })
            : t('Detailed logs are off. New requests are not saved.')}
        </p>
      )}
      <RecordedRequests
        user={props.user}
        state={state.data}
        canDelete={isRoot}
      />
    </>
  )
}

function RecordingSwitch(props: {
  user: TargetUser
  state?: RequestDetailUser
}) {
  const { t } = useTranslation()
  const id = useId()
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: (enabled: boolean) =>
      setRequestDetailEnabled(props.user.id, enabled),
    onSuccess: (saved) => {
      queryClient.setQueryData<RequestDetailUser[]>(
        REQUEST_DETAIL_USERS_KEY,
        (users = []) => [
          ...users.filter((user) => user.user_id !== saved.user_id),
          saved,
        ]
      )
    },
    // Without an answer nobody knows whether it was saved.
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: REQUEST_DETAIL_USERS_KEY })
    },
  })
  const enabled = props.state?.enabled === true

  return (
    <div className='flex items-start gap-3 rounded-lg border p-3'>
      <div className='min-w-0 flex-1 space-y-1'>
        <Label htmlFor={id}>{t('Save detailed logs of this user')}</Label>
        <p id={`${id}-effect`} className='text-muted-foreground text-xs'>
          {t(
            'While this is on, the complete requests and answers of this user are saved. Only root and the administrators root allows can see them, and they are deleted after 7 days.'
          )}
        </p>
        {enabled && (
          <p className='text-xs font-medium'>
            {t('On since {{time}}', {
              time: formatTimestampToDate(props.state?.enabled_at),
            })}
          </p>
        )}
      </div>
      <Switch
        id={id}
        aria-describedby={`${id}-effect`}
        checked={enabled}
        disabled={mutation.isPending}
        onCheckedChange={(checked) => mutation.mutate(checked)}
      />
    </div>
  )
}
