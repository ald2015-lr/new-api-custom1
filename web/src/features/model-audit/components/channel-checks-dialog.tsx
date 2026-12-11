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
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'

import { useTargetChannels } from '../hooks/use-model-audit'
import type { AuditTarget } from '../types'
import { ChannelRunsTable } from './channel-runs-table'

type ChannelChecksDialogProps = {
  target: AuditTarget | null
  onOpenChange: (open: boolean) => void
}

/** The latest channel check of each channel behind a site name. */
export function ChannelChecksDialog(props: ChannelChecksDialogProps) {
  const { t } = useTranslation()
  const query = useTargetChannels(props.target?.id ?? null)

  let content = <LoadingState />
  if (query.isError) {
    content = <ErrorState onRetry={() => void query.refetch()} />
  } else if (query.data) {
    content = (
      <ChannelRunsTable
        runs={query.data}
        emptyText={t('No channel check yet')}
      />
    )
  }

  return (
    <Dialog
      open={props.target != null}
      onOpenChange={props.onOpenChange}
      title={t('Check channels')}
      description={props.target?.public_name}
      contentClassName='sm:max-w-5xl'
    >
      <div aria-live='polite'>{content}</div>
    </Dialog>
  )
}
