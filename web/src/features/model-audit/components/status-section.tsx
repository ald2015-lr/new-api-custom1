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
import { useCallback, useMemo, useState } from 'react'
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
import type { SetupRequest } from '../lib/registration'
import { buildStatusRows } from '../lib/status-rows'
import type { ModelAuditSectionProps } from '../section-meta'
import type { AuditTarget } from '../types'
import { AddSiteNamesDialog } from './add-site-names-dialog'
import { ChannelChecksDialog } from './channel-checks-dialog'
import {
  type ConvertibleTarget,
  ConvertTargetDialog,
} from './convert-target-dialog'
import { PendingEnableBanner } from './pending-enable-banner'
import { QuickCheckCostDialog } from './quick-check-cost-dialog'
import { QuickCheckDetailDialog } from './quick-check-detail-dialog'
import { QuickSetupDialog } from './quick-setup-dialog'
import { SettingsCard } from './settings-card'
import { SiteNamesTable, type TargetRowAction } from './site-names-table'
import {
  type ConfirmedTargetAction,
  TargetActionDialogs,
} from './target-action-dialogs'
import { TargetDialog } from './target-dialog'

const EMPTY_TARGETS: AuditTarget[] = []

/**
 * Overview warnings, waiting names, settings, and the audited site names.
 * Its first load sends five requests whatever the number of names (spec
 * 7.3); dialogs load their data when opened.
 */
export function StatusSection(props: ModelAuditSectionProps) {
  const { t } = useTranslation()
  const onOpenSection = props.onOpenSection
  const overviewQuery = useOverview()
  const targetsQuery = useTargets()
  const statusesQuery = useModelStatuses()
  const [editing, setEditing] = useState<AuditTarget | null>(null)
  const [adding, setAdding] = useState(false)
  const [setup, setSetup] = useState<SetupRequest | null>(null)
  const [quickCheckIds, setQuickCheckIds] = useState<number[] | null>(null)
  const [detailId, setDetailId] = useState<number | null>(null)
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
  const toggleMutate = toggle.mutate

  const onAction = useCallback(
    (action: TargetRowAction, target: AuditTarget) => {
      switch (action) {
        case 'edit':
          setEditing(target)
          return
        case 'toggle':
          // Disabling a logged name writes a permanent log entry: confirm.
          if (target.enabled && target.logged_state) {
            setConfirmed({ kind: 'disable', target })
            return
          }
          toggleMutate(target)
          return
        case 'convert':
          setConverting(target)
          return
        case 'prepare':
          setSetup({
            names: [target.public_name],
            auditGroup: target.audit_group ?? '',
          })
          return
        case 'quick_check':
          // The chip opens the reading of this name's newest check.
          setDetailId(target.latest_quick_check?.id ?? null)
          return
        default:
          setConfirmed({ kind: action, target })
      }
    },
    [toggleMutate]
  )

  const targets = targetsQuery.data ?? EMPTY_TARGETS
  const rows = useMemo(
    () =>
      targetsQuery.data && statusesQuery.data
        ? buildStatusRows(targetsQuery.data, statusesQuery.data)
        : null,
    [targetsQuery.data, statusesQuery.data]
  )
  const overview = overviewQuery.data
  const setupLeft =
    overview?.setup != null && overview.setup.next_step !== 'done'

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
          <Button size='sm' onClick={() => setAdding(true)}>
            {t('Add site names')}
          </Button>
        }
      />
    )
  } else if (rows) {
    table = <SiteNamesTable rows={rows} onAction={onAction} />
  }

  return (
    <div className='space-y-4'>
      {setupLeft && (
        <Alert>
          <AlertDescription className='flex flex-wrap items-center gap-2'>
            <span>{t('A few setup steps are left: open the "Setup" tab')}</span>
            {onOpenSection && (
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => onOpenSection('setup')}
              >
                {t('Setup')}
              </Button>
            )}
          </AlertDescription>
        </Alert>
      )}
      {(overview?.warnings ?? []).map((code) => (
        <Alert key={code} variant='destructive'>
          <AlertDescription>
            {codeLabel(t, OVERVIEW_WARNINGS, code)}
          </AlertDescription>
        </Alert>
      ))}
      {overviewQuery.isError && (
        <ErrorState onRetry={() => void overviewQuery.refetch()} />
      )}
      <PendingEnableBanner
        overview={overview}
        targets={targets}
        onPrepare={setSetup}
        onOpenSection={onOpenSection}
      />
      <SettingsCard overview={overview} targets={targets} />
      <section className='space-y-3'>
        <div className='flex items-center justify-between gap-2'>
          <h2 className='text-base font-semibold'>{t('Site name')}</h2>
          <Button size='sm' onClick={() => setAdding(true)}>
            <Plus className='size-4' aria-hidden='true' />
            {t('Add site names')}
          </Button>
        </div>
        {table}
      </section>
      {adding && (
        <AddSiteNamesDialog
          open
          onOpenChange={setAdding}
          onPrepare={setSetup}
          onQuickCheck={setQuickCheckIds}
        />
      )}
      {setup && (
        <QuickSetupDialog
          names={setup.names}
          auditGroup={setup.auditGroup}
          onOpenChange={(open) => {
            if (!open) setSetup(null)
          }}
          onOpenSection={onOpenSection}
        />
      )}
      {quickCheckIds && (
        <QuickCheckCostDialog
          request={{
            target_ids: quickCheckIds,
            path: 'site',
            check_set: 'lite',
            daily: false,
          }}
          onOpenChange={(open) => {
            if (!open) setQuickCheckIds(null)
          }}
        />
      )}
      <QuickCheckDetailDialog
        checkId={detailId}
        onOpenChange={(open) => {
          if (!open) setDetailId(null)
        }}
      />
      <TargetDialog
        target={editing}
        onOpenChange={(open) => {
          if (!open) setEditing(null)
        }}
        onConvert={(target) => {
          // The name is audited under another key: converting fixes it.
          setEditing(null)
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
