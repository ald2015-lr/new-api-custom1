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
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { ChannelTypeLogo } from '@/features/channels/components/channel-type-badge'
import { getChannelTypeLabel } from '@/features/channels/lib/channel-utils'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { getRequestDetail } from '../api'
import type { RequestDetailSource } from '../types'
import { RequestDetailView } from './request-detail-view'

interface RequestDetailDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  source: RequestDetailSource
}

/** A recorded request with its answer, from the list or from a usage log. */
export function RequestDetailDialog(props: RequestDetailDialogProps) {
  const { t } = useTranslation()
  const query = useQuery({
    queryKey: ['request-detail', props.source],
    queryFn: ({ signal }) => getRequestDetail(props.source, signal),
    // A record never changes. It can have many megabytes, so it is not kept.
    staleTime: Infinity,
    gcTime: 0,
    // The dialog shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const record = query.data

  let title = <>{t('Request and response')}</>
  let content
  if (record) {
    const channel =
      record.channel_id > 0 &&
      (record.channel_name || t(getChannelTypeLabel(record.channel_type)))
    title = (
      <>
        {channel && (
          <>
            <ChannelTypeLogo type={record.channel_type} size={18} />
            <span>{channel}</span>
            <span aria-hidden='true'>/</span>
          </>
        )}
        <span>{record.model_name || t('Unknown model')}</span>
      </>
    )
    content = <RequestDetailView record={record} />
  } else if (query.isLoading) {
    content = <LoadingState />
  } else {
    content = (
      <ErrorState
        title={t('Failed to load')}
        description={getServerErrorMessage(
          query.error,
          t('Please try again later.')
        )}
        onRetry={() => void query.refetch()}
      />
    )
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={title}
      description={record && `${record.username} (ID: ${record.user_id})`}
      contentClassName='shadow-2xl sm:max-w-[min(96vw,90rem)]'
      contentHeight='min(84dvh, 1100px)'
      bodyClassName='lg:h-full'
      titleClassName='flex flex-wrap items-center gap-x-1.5 pr-8 [overflow-wrap:anywhere]'
      descriptionClassName='[overflow-wrap:anywhere]'
    >
      {content}
    </Dialog>
  )
}
