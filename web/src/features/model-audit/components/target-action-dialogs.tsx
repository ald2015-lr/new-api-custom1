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
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { getServerErrorMessage } from '@/lib/server-error-message'

import {
  cancelRun,
  deleteTarget,
  startAudit,
  startChannelDiagnosis,
  updateTarget,
} from '../api'
import {
  TARGET_CHANGE_KEYS,
  modelAuditKeys,
  useAuditMutation,
} from '../hooks/use-model-audit'
import { hasPublicAccusation } from '../lib/public-state'
import { serverRefusal } from '../lib/server-refusal'
import type { AuditTarget } from '../types'

export type ConfirmedTargetAction = {
  kind: 'audit' | 'channels' | 'delete' | 'disable'
  target: AuditTarget
}

type TargetActionDialogsProps = {
  action: ConfirmedTargetAction | null
  onClose: () => void
  /** After channel checks were queued, to show the channel results. */
  onChannelsQueued: (target: AuditTarget) => void
}

const RUN_KEYS = [modelAuditKeys.runs, modelAuditKeys.targetChannels]

/** The busy refusal of DELETE /audit-targets/:id (spec 4.1). */
const BUSY_REFUSAL =
  'Site name {{name}} cannot be deleted: run #{{run}} has not finished'

type DeleteRefusal = { text: string; runId: number | null }

/** The permanent log annotation a delete or disable writes (spec 4.1). */
function LoggedStateWarning(props: { target: AuditTarget | undefined }) {
  const { t } = useTranslation()
  if (!props.target?.logged_state) return null
  return (
    <Alert variant='destructive'>
      <AlertDescription>
        {t(
          'This site name already has public audit results. Deleting or disabling it leaves a permanent "audits stopped" entry in the transparency log that cannot be undone.'
        )}
      </AlertDescription>
    </Alert>
  )
}

/** The confirmations of the spending and irreversible row actions. */
export function TargetActionDialogs(props: TargetActionDialogsProps) {
  const { t } = useTranslation()
  const [refusal, setRefusal] = useState<DeleteRefusal | null>(null)
  const action = props.action

  useEffect(() => {
    setRefusal(null)
  }, [action])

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
    toastErrors: false,
  })
  const disable = useAuditMutation({
    mutationFn: (target: AuditTarget) =>
      updateTarget(target.id, { enabled: false }),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const cancel = useAuditMutation({
    mutationFn: (runId: number) => cancelRun(runId),
    invalidates: [...RUN_KEYS, ...TARGET_CHANGE_KEYS],
    successMessage: 'Cancelled',
    errorMessage: 'Failed to cancel the run',
  })

  const onOpenChange = (open: boolean) => {
    if (!open) props.onClose()
  }
  const confirmDelete = () => {
    if (!action) return
    remove.mutate(action.target, {
      onSuccess: props.onClose,
      onError: (error) => {
        const found = serverRefusal(error)
        const run = Number(found?.params.run)
        setRefusal({
          text: found
            ? t(found.key, found.params)
            : getServerErrorMessage(error, t('Delete failed')),
          runId:
            found?.key === BUSY_REFUSAL && Number.isInteger(run) && run > 0
              ? run
              : null,
        })
      },
    })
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
        handleConfirm={confirmDelete}
      >
        <LoggedStateWarning target={action?.target} />
        {action && hasPublicAccusation(action.target) && (
          <Alert>
            <AlertDescription>
              {t(
                'This name currently shows a public mismatch or pending review; deleting it removes it from the user page.'
              )}
            </AlertDescription>
          </Alert>
        )}
        {refusal && (
          <Alert variant='destructive'>
            <AlertDescription className='flex flex-wrap items-center gap-2'>
              <span>{refusal.text}</span>
              {refusal.runId != null && (
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  disabled={cancel.isPending}
                  onClick={() => {
                    if (refusal.runId == null) return
                    // The run is cancelled: "Delete" can be tried again.
                    cancel.mutate(refusal.runId, {
                      onSuccess: () => setRefusal(null),
                    })
                  }}
                >
                  {t('Cancel this run')}
                </Button>
              )}
            </AlertDescription>
          </Alert>
        )}
      </ConfirmDialog>
      <ConfirmDialog
        open={action?.kind === 'disable'}
        onOpenChange={onOpenChange}
        title={t('Turn off deep comparison')}
        desc={t('Stop auditing this site name?')}
        destructive
        confirmText={t('Disable')}
        isLoading={disable.isPending}
        handleConfirm={() => {
          if (!action) return
          disable.mutate(action.target, { onSuccess: props.onClose })
        }}
      >
        <LoggedStateWarning target={action?.target} />
      </ConfirmDialog>
    </>
  )
}
