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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'

import { cancelRun } from '../api'
import {
  AUDIT_RUN_KINDS,
  AUDIT_STOPS,
  FAILURE_CLASSES,
  REGISTRATION_RUN_KINDS,
  RUN_KINDS,
  RUN_REASONS,
  RUN_RESULTS,
  RUN_STATUSES,
  RUN_TRIGGERS,
  codeLabel,
  codeVariant,
} from '../constants'
import {
  isRunActive,
  modelAuditKeys,
  useAuditMutation,
  useRun,
  useTargets,
} from '../hooks/use-model-audit'
import type { Run } from '../types'
import { RunAuditDetail } from './run-audit-detail'
import { RunRegistrationDetail } from './run-registration-detail'

/** Why a run ended: its decision, its stop, its message, its raw error. */
function WhyItEnded(props: { run: Run }) {
  const { t } = useTranslation()
  const run = props.run
  const stop = run.audit?.stop || run.progress?.stopped || ''
  const stopClass = run.progress?.stop_class
  const stopStatus = run.progress?.stop_status
  const message = run.progress?.error_message
  const lines: { key: string; text: string }[] = []
  if (run.decision_reason) {
    lines.push({
      key: 'decision',
      text: codeLabel(t, RUN_REASONS, run.decision_reason),
    })
  }
  if (stop) {
    lines.push({
      key: 'stop',
      text: t('Stopped: {{reason}}', {
        reason: codeLabel(t, AUDIT_STOPS, stop),
      }),
    })
  }
  if (stopClass) {
    lines.push({
      key: 'class',
      text: `${t('Stop class')}: ${codeLabel(t, FAILURE_CLASSES, stopClass)}`,
    })
  }
  if (stopStatus) {
    lines.push({ key: 'status', text: `${t('HTTP status')}: ${stopStatus}` })
  }
  if (message) {
    lines.push({ key: 'message', text: t(message.key, message.params) })
  }
  if (lines.length === 0 && !run.error) return null

  return (
    <section className='space-y-2'>
      <h3 className='text-sm font-semibold'>{t('Why it ended')}</h3>
      <ul className='list-disc space-y-1 ps-5 text-sm'>
        {lines.map((line) => (
          <li key={line.key}>{line.text}</li>
        ))}
      </ul>
      {run.error && (
        <div className='space-y-1'>
          <div className='flex items-center gap-1 text-sm'>
            {t('Technical detail')}
            <CopyButton value={run.error} className='size-6' />
          </div>
          <pre className='bg-muted max-h-40 overflow-auto rounded p-2 font-mono text-xs whitespace-pre-wrap'>
            {run.error}
          </pre>
        </div>
      )}
    </section>
  )
}

type RunDetailDialogProps = {
  runId: number | null
  onOpenChange: (open: boolean) => void
}

/** A run's detail: why it ended, then its kind's detail. */
export function RunDetailDialog(props: RunDetailDialogProps) {
  const { t } = useTranslation()
  const query = useRun(props.runId, 10_000)
  const targetsQuery = useTargets()
  const [confirmCancel, setConfirmCancel] = useState(false)
  const cancel = useAuditMutation({
    mutationFn: (id: number) => cancelRun(id),
    invalidates: [modelAuditKeys.run, modelAuditKeys.runs],
    successMessage: 'Cancellation requested',
    errorMessage: 'Failed to cancel the run',
  })
  const run = query.data
  const target = targetsQuery.data?.find(
    (item) => item.id === run?.audit_target_id
  )

  let content = <LoadingState />
  if (query.isError) {
    content = <ErrorState onRetry={() => void query.refetch()} />
  } else if (run) {
    content = (
      <div className='space-y-4' aria-live='polite'>
        <div className='flex flex-wrap items-center gap-2 text-sm'>
          <span className='font-medium'>
            {codeLabel(t, RUN_KINDS, run.kind)}
          </span>
          {run.trigger_kind && (
            <span className='text-muted-foreground'>
              {codeLabel(t, RUN_TRIGGERS, run.trigger_kind)}
            </span>
          )}
          <StatusBadge
            label={codeLabel(t, RUN_STATUSES, run.status)}
            variant={codeVariant(RUN_STATUSES, run.status)}
            copyable={false}
          />
          {run.result && (
            <StatusBadge
              label={codeLabel(t, RUN_RESULTS, run.result)}
              variant={codeVariant(RUN_RESULTS, run.result)}
              copyable={false}
            />
          )}
          <span className='font-mono'>#{run.id}</span>
          <CopyButton value={String(run.id)} className='size-6' />
        </div>
        {target?.relay && (
          <Alert>
            <AlertDescription>
              {t(
                'Reference only: this name goes through a relay that adds its own prompts. The result compares the relay with the official model.'
              )}
            </AlertDescription>
          </Alert>
        )}
        <WhyItEnded run={run} />
        {AUDIT_RUN_KINDS.includes(run.kind) && <RunAuditDetail run={run} />}
        {REGISTRATION_RUN_KINDS.includes(run.kind) && (
          <RunRegistrationDetail run={run} />
        )}
        {isRunActive(run.status) && AUDIT_RUN_KINDS.includes(run.kind) && (
          <Button
            variant='outline'
            size='sm'
            onClick={() => setConfirmCancel(true)}
          >
            {t('Cancel run')}
          </Button>
        )}
      </div>
    )
  }

  return (
    <Dialog
      open={props.runId != null}
      onOpenChange={props.onOpenChange}
      title={t('Run detail')}
      description={run?.model_key}
      contentClassName='sm:max-w-4xl'
    >
      {content}
      <ConfirmDialog
        open={confirmCancel}
        onOpenChange={setConfirmCancel}
        title={t('Cancel run')}
        desc={t('Cancel this run?')}
        destructive
        isLoading={cancel.isPending}
        handleConfirm={() => {
          if (!run) return
          cancel.mutate(run.id, { onSuccess: () => setConfirmCancel(false) })
        }}
      />
    </Dialog>
  )
}
