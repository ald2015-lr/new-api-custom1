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
import { Plus } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'

import { updateTarget } from '../api'
import { OVERVIEW_WARNINGS, codeLabel } from '../constants'
import {
  TARGET_CHANGE_KEYS,
  useAuditMutation,
  useModelStatuses,
  useOverview,
  useTargets,
} from '../hooks/use-model-audit'
import { buildStatusRows } from '../lib/status-rows'
import type { AuditTarget } from '../types'
import { ChannelChecksDialog } from './channel-checks-dialog'
import {
  type ConvertibleTarget,
  ConvertTargetDialog,
} from './convert-target-dialog'
import { SettingsCard } from './settings-card'
import { SiteNamesTable, type TargetRowAction } from './site-names-table'
import {
  type ConfirmedTargetAction,
  TargetActionDialogs,
} from './target-action-dialogs'
import { TargetDialog } from './target-dialog'

type TargetDialogState = { target: AuditTarget | null } | null

/** Overview warnings, settings, and the audited site names. */
export function StatusSection() {
  const { t } = useTranslation()
  const overviewQuery = useOverview()
  const targetsQuery = useTargets()
  const statusesQuery = useModelStatuses()
  const [dialog, setDialog] = useState<TargetDialogState>(null)
  const [confirmed, setConfirmed] = useState<ConfirmedTargetAction | null>(null)
  const [converting, setConverting] = useState<ConvertibleTarget | null>(null)
  const [channelsTarget, setChannelsTarget] = useState<AuditTarget | null>(null)
  const toggle = useAuditMutation({
    mutationFn: (target: AuditTarget) =>
      updateTarget(target.id, { enabled: !target.enabled }),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const onAction = (action: TargetRowAction, target: AuditTarget) => {
    if (action === 'edit') setDialog({ target })
    else if (action === 'toggle') toggle.mutate(target)
    else if (action === 'convert') setConverting(target)
    else setConfirmed({ kind: action, target })
  }

  const targets = targetsQuery.data ?? []
  let table = <LoadingState />
  if (targetsQuery.isError || statusesQuery.isError) {
    table = (
      <ErrorState
        onRetry={() => {
          void targetsQuery.refetch()
          void statusesQuery.refetch()
        }}
      />
    )
  } else if (targetsQuery.data && targets.length === 0) {
    table = (
      <EmptyState
        title={t('No site name is audited yet')}
        action={
          <Button size='sm' onClick={() => setDialog({ target: null })}>
            {t('Add site name')}
          </Button>
        }
      />
    )
  } else if (targetsQuery.data && statusesQuery.data) {
    table = (
      <SiteNamesTable
        rows={buildStatusRows(targets, statusesQuery.data)}
        onAction={onAction}
      />
    )
  }

  return (
    <div className='space-y-4'>
      {(overviewQuery.data?.warnings ?? []).map((code) => (
        <Alert key={code} variant='destructive'>
          <AlertDescription>
            {codeLabel(t, OVERVIEW_WARNINGS, code)}
          </AlertDescription>
        </Alert>
      ))}
      {overviewQuery.isError && (
        <ErrorState onRetry={() => void overviewQuery.refetch()} />
      )}
      <SettingsCard overview={overviewQuery.data} targets={targets} />
      <section className='space-y-3'>
        <div className='flex items-center justify-between gap-2'>
          <h2 className='text-base font-semibold'>{t('Site name')}</h2>
          <Button size='sm' onClick={() => setDialog({ target: null })}>
            <Plus className='size-4' aria-hidden='true' />
            {t('Add site name')}
          </Button>
        </div>
        {table}
      </section>
      <TargetDialog
        open={dialog != null}
        onOpenChange={(open) => {
          if (!open) setDialog(null)
        }}
        target={dialog?.target ?? null}
        onConvert={(target) => {
          // The name is audited already: converting replaces adding it.
          setDialog(null)
          setConverting(target)
        }}
      />
      <TargetActionDialogs
        action={confirmed}
        onClose={() => setConfirmed(null)}
        onChannelsQueued={setChannelsTarget}
      />
      <ConvertTargetDialog
        target={converting}
        onOpenChange={(open) => {
          if (!open) setConverting(null)
        }}
      />
      <ChannelChecksDialog
        target={channelsTarget}
        onOpenChange={(open) => {
          if (!open) setChannelsTarget(null)
        }}
      />
    </div>
  )
}
