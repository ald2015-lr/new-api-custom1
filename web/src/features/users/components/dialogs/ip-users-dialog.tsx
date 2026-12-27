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
import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import {
  createServerError,
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { getIpUsers } from '../../api'
import { CallIpList, CallIpUsageRows, CallLogsLink } from '../call-ip-list'

interface IpUsersDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  ip: string
  days: number
  /** The user whose addresses the dialog was opened from */
  userId: number
}

/** Who else called the API from an address. */
export function IpUsersDialog(props: IpUsersDialogProps) {
  const { t } = useTranslation()
  const [now] = useState(() => Date.now() / 1000)
  const query = useQuery({
    queryKey: ['ip-users', props.ip, props.days],
    queryFn: async ({ signal }) => {
      const { data } = requireServerSuccess(
        await getIpUsers(props.ip, props.days, signal)
      )
      if (!data) throw createServerError(null)
      return data
    },
    enabled: props.open,
    // The dialog shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const report = query.data

  let content
  if (query.isLoading) {
    content = <LoadingState />
  } else if (!report) {
    content = (
      <ErrorState
        className='min-h-[200px]'
        title={t('Failed to load')}
        description={getServerErrorMessage(
          query.error,
          t('Please try again later.')
        )}
        onRetry={() => void query.refetch()}
      />
    )
  } else if (report.users.length === 0) {
    content = (
      <EmptyState
        className='min-h-[200px]'
        title={t('No calls recorded yet')}
        description={t(
          'No call from this address was recorded in this period.'
        )}
      />
    )
  } else {
    content = (
      <>
        {props.ip.includes('/') && (
          <p className='text-muted-foreground text-xs'>
            {t(
              'IPv6 addresses are listed by their first half (/64): one connection keeps changing the second half.'
            )}
          </p>
        )}
        <CallIpList
          label={t('Users')}
          items={report.users}
          getKey={(user) => user.user_id}
          renderItem={(user) => (
            <>
              <div className='flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1'>
                <span className='min-w-0 text-sm font-medium [overflow-wrap:anywhere]'>
                  {user.username || t('Deleted', { context: 'instance' })} (ID:{' '}
                  {user.user_id})
                </span>
                {user.user_id === props.userId && (
                  <StatusBadge
                    label={t('This user')}
                    variant='neutral'
                    copyable={false}
                  />
                )}
                {user.requests > 0 && (
                  <CallLogsLink
                    ip={props.ip}
                    username={user.username}
                    usage={user}
                    days={props.days}
                    now={now}
                  />
                )}
              </div>
              <CallIpUsageRows usage={user} userAgent={user.user_agent} />
            </>
          )}
        />
        {report.truncated && (
          <p className='text-muted-foreground text-xs'>
            {t('More users used this address. Only {{count}} are listed.', {
              count: report.users.length,
            })}
          </p>
        )}
      </>
    )
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('Who used {{ip}}', { ip: props.ip })}
      description={t('Last {{days}} days', { days: props.days })}
      contentClassName='shadow-2xl sm:max-w-2xl'
      titleClassName='pr-6 [overflow-wrap:anywhere]'
      bodyClassName='space-y-3'
    >
      {content}
    </Dialog>
  )
}
