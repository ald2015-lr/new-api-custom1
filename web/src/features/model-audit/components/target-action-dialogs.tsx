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

import { ConfirmDialog } from '@/components/confirm-dialog'

import { deleteTarget, startAudit, startChannelDiagnosis } from '../api'
import {
  TARGET_CHANGE_KEYS,
  modelAuditKeys,
  useAuditMutation,
} from '../hooks/use-model-audit'
import type { AuditTarget } from '../types'

export type ConfirmedTargetAction = {
  kind: 'audit' | 'channels' | 'delete'
  target: AuditTarget
}

type TargetActionDialogsProps = {
  action: ConfirmedTargetAction | null
  onClose: () => void
  /** After channel checks were queued, to show the channel results. */
  onChannelsQueued: (target: AuditTarget) => void
}

const RUN_KEYS = [modelAuditKeys.runs, modelAuditKeys.targetChannels]

/** The confirmations of the spending and irreversible row actions. */
export function TargetActionDialogs(props: TargetActionDialogsProps) {
  const { t } = useTranslation()
  const audit = useAuditMutation({
    mutationFn: (target: AuditTarget) => startAudit(target.id),
    invalidates: RUN_KEYS,
    successMessage: 'Audit queued',
    errorMessage: 'Failed to start the audit',
  })
  const channels = useAuditMutation({
    mutationFn: (target: AuditTarget) => startChannelDiagnosis(target.id),
    invalidates: RUN_KEYS,
    successMessage: 'Channel diagnosis queued',
    errorMessage: 'Failed to start the channel check',
  })
  const remove = useAuditMutation({
    mutationFn: (target: AuditTarget) => deleteTarget(target.id),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Deleted successfully',
    errorMessage: 'Delete failed',
  })

  const action = props.action
  const onOpenChange = (open: boolean) => {
    if (!open) props.onClose()
  }

  return (
    <>
      <ConfirmDialog
        open={action?.kind === 'audit'}
        onOpenChange={onOpenChange}
        title={t('Audit now')}
        desc={t('Start an audit now? It spends end-to-end budget.')}
        isLoading={audit.isPending}
        handleConfirm={() => {
          if (!action) return
          audit.mutate(action.target, { onSuccess: props.onClose })
        }}
      />
      <ConfirmDialog
        open={action?.kind === 'channels'}
        onOpenChange={onOpenChange}
        title={t('Check channels')}
        desc={t(
          'Check the channels of this name now? It spends end-to-end budget.'
        )}
        isLoading={channels.isPending}
        handleConfirm={() => {
          if (!action) return
          const target = action.target
          channels.mutate(target, {
            onSuccess: () => {
              props.onClose()
              props.onChannelsQueued(target)
            },
          })
        }}
      />
      <ConfirmDialog
        open={action?.kind === 'delete'}
        onOpenChange={onOpenChange}
        title={t('Delete site name')}
        desc={t('Delete this site name? Its history stays in the log.')}
        destructive
        confirmText={t('Delete')}
        isLoading={remove.isPending}
        handleConfirm={() => {
          if (!action) return
          remove.mutate(action.target, { onSuccess: props.onClose })
        }}
      />
    </>
  )
}
