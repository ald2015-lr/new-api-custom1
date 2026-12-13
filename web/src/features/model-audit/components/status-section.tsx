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
import type { ColumnFiltersState } from '@tanstack/react-table'
import type { TFunction } from 'i18next'
import { Plus } from 'lucide-react'
import { useCallback, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { bulkUpdateTargets, updateTarget } from '../api'
import {
  OPTION_KEYS,
  OVERVIEW_WARNING_PRIORITY,
  OVERVIEW_WARNINGS,
  QUICK_FRESH_DAYS_DEFAULT,
} from '../constants'
import {
  TARGET_CHANGE_KEYS,
  useAuditMutation,
  useOverview,
  useTargets,
} from '../hooks/use-model-audit'
import { hasNoCheck } from '../lib/public-state'
import type { SetupRequest } from '../lib/registration'
import type { ModelAuditSectionProps } from '../section-meta'
import type {
  AdminOverview,
  AuditTarget,
  QuickCheckEstimateRequest,
  QuickCheckSet,
} from '../types'
import { AddSiteNamesDialog } from './add-site-names-dialog'
import { BulkTargetActions } from './bulk-target-actions'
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

/** Counter tiles over the public states, in the user page's rank order. */
const COUNTER_TILES = [
  {
    value: 'inconsistent',
    labelKey: 'Does not match',
    states: ['inconsistent'],
  },
  {
    value: 'pending_review',
    labelKey: 'Pending review',
    states: ['pending_review'],
  },
  {
    value: 'consistent',
    labelKey: 'No mismatch found',
    states: ['consistent'],
  },
  {
    value: 'no_result',
    labelKey: 'No result yet',
    states: ['insufficient', 'not_audited'],
  },
  { value: 'relay', labelKey: 'Relay line', states: ['relay'] },
] as const

/**
 * A warning's text; the cycle warning names its numbers, or says that no
 * name fits in a day (the server sends no cycle when today's budget picks
 * none of the rotation).
 */
function warningText(t: TFunction, code: string, overview: AdminOverview) {
  const entry = Object.hasOwn(OVERVIEW_WARNINGS, code)
    ? OVERVIEW_WARNINGS[code]
    : undefined
  if (!entry) return code
  const cycle = overview.quick_coverage?.cycle_days ?? 0
  if (code === 'quick_cycle_too_long' && cycle <= 0) {
    return t(
      "With today's budget not a single name of the regular quick checks fits in a day: raise the daily budget"
    )
  }
  return t(entry.labelKey, {
    cycle,
    fresh: overview.quick_coverage?.fresh_days ?? 0,
  })
}

/** Warnings shown before "Show N more warnings". */
const WARNINGS_SHOWN = 3

/**
 * The warning codes with those of OVERVIEW_WARNING_PRIORITY first, in its
 * order; the others keep the server's order.
 */
function byWarningPriority(codes: string[]) {
  const rank = (code: string) => {
    const i = (OVERVIEW_WARNING_PRIORITY as readonly string[]).indexOf(code)
    return i < 0 ? OVERVIEW_WARNING_PRIORITY.length : i
  }
  return [...codes].sort((a, b) => rank(a) - rank(b))
}

/**
 * The overview's warnings in one block, the first few shown: nine separate
 * banners would push the site-name table off the screen.
 */
function OverviewWarnings(props: { texts: string[] }) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const listId = useId()
  if (props.texts.length === 0) return null
  const hidden = props.texts.length - WARNINGS_SHOWN
  const shown = expanded ? props.texts : props.texts.slice(0, WARNINGS_SHOWN)
  return (
    <Alert variant='destructive'>
      <AlertDescription className='space-y-1'>
        <ul id={listId} aria-label={t('Warnings')} className='list-disc ps-5'>
          {shown.map((text) => (
            <li key={text}>{text}</li>
          ))}
        </ul>
        {hidden > 0 && (
          <Button
            type='button'
            variant='link'
            size='sm'
            className='text-destructive h-auto p-0'
            aria-expanded={expanded}
            aria-controls={listId}
            onClick={() => setExpanded((open) => !open)}
          >
            {expanded
              ? t('Show fewer warnings')
              : t('Show {{n}} more warnings', { n: hidden })}
          </Button>
        )}
      </AlertDescription>
    </Alert>
  )
}

/**
 * What users see, per public state, as filters of the table below, with
 * how far the daily quick checks get.
 */
function OverviewCounters(props: {
  overview: AdminOverview
  onFilter: (bucket: string) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const counts = props.overview.public_counts
  const coverage = props.overview.quick_coverage
  const targets = props.overview.targets
  if (!counts) return null
  const tiles = COUNTER_TILES.map((tile) => ({
    ...tile,
    count: tile.states.reduce((sum, state) => sum + (counts[state] ?? 0), 0),
  })).filter((tile) => tile.value !== 'relay' || tile.count > 0)
  return (
    <section className='space-y-2'>
      <h2 className='text-base font-semibold'>{t('Public status')}</h2>
      <div className='grid grid-cols-[repeat(auto-fit,minmax(8rem,1fr))] gap-2'>
        {tiles.map((tile) => (
          <Button
            key={tile.value}
            type='button'
            variant='outline'
            className='h-auto flex-col items-start gap-0.5 px-3 py-2 text-start whitespace-normal'
            aria-label={`${t(tile.labelKey)}, ${formatNumber(tile.count, locale)}`}
            onClick={() => props.onFilter(tile.value)}
          >
            <span className='text-lg leading-tight font-semibold tabular-nums'>
              {formatNumber(tile.count, locale)}
            </span>
            <span className='text-muted-foreground text-xs'>
              {t(tile.labelKey)}
            </span>
          </Button>
        ))}
      </div>
      <div className='text-muted-foreground flex flex-wrap gap-x-4 gap-y-1 text-sm'>
        {targets &&
          (targets.enabled > 0 || (targets.deep_waiting ?? 0) > 0) && (
            <span>
              {t('Deep comparison on {{n}}, waiting for a baseline {{m}}', {
                n: formatNumber(targets.enabled, locale),
                m: formatNumber(targets.deep_waiting ?? 0, locale),
              })}
            </span>
          )}
        {coverage && coverage.eligible > 0 && (
          <>
            {coverage.cycle_days > 0 && (
              <span>
                {t(
                  "With today's budget each name is checked about every {{days}} days.",
                  { days: formatNumber(coverage.cycle_days, locale) }
                )}
              </span>
            )}
            <span>
              {t('Checked in the last 7 days: {{checked}} of {{eligible}}', {
                checked: formatNumber(coverage.checked_7d, locale),
                eligible: formatNumber(coverage.eligible, locale),
              })}
            </span>
            {coverage.never_checked > 0 && (
              <span>
                {t('Never checked: {{n}}', {
                  n: formatNumber(coverage.never_checked, locale),
                })}
              </span>
            )}
          </>
        )}
      </div>
    </section>
  )
}

/**
 * The overview: what users see per state, warnings, waiting names, every
 * site name with bulk actions, then the settings. Its first load sends
 * four requests whatever the number of names (status, targets, budget,
 * options); dialogs load their data when opened.
 */
export function StatusSection(props: ModelAuditSectionProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const onOpenSection = props.onOpenSection
  const overviewQuery = useOverview()
  const targetsQuery = useTargets()
  const optionsQuery = useSystemOptions()
  const [editing, setEditing] = useState<AuditTarget | null>(null)
  const [adding, setAdding] = useState(false)
  const [setup, setSetup] = useState<SetupRequest | null>(null)
  const [quickRequest, setQuickRequest] =
    useState<QuickCheckEstimateRequest | null>(null)
  const [detailId, setDetailId] = useState<number | null>(null)
  const [confirmed, setConfirmed] = useState<ConfirmedTargetAction | null>(null)
  const [converting, setConverting] = useState<ConvertibleTarget | null>(null)
  const [channelsTarget, setChannelsTarget] = useState<AuditTarget | null>(null)
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([])
  const checkSet: QuickCheckSet =
    optionsQuery.data?.data?.find((o) => o.key === OPTION_KEYS.quickSet)
      ?.value === 'standard'
      ? 'standard'
      : 'lite'
  const setDeep = useAuditMutation({
    mutationFn: (change: { target: AuditTarget; on: boolean }) =>
      updateTarget(
        change.target.id,
        change.on
          ? { enabled: true, enable_when_ready: true }
          : { enabled: false }
      ),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const quickAll = useAuditMutation({
    mutationFn: (ids: number[]) =>
      bulkUpdateTargets({ ids, quick_check: true }),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const setDeepMutate = setDeep.mutate

  const quickCheck = useCallback(
    (ids: number[], path: 'site' | 'channels' = 'site') =>
      setQuickRequest({
        target_ids: ids,
        path,
        check_set: checkSet,
        daily: false,
      }),
    [checkSet]
  )

  const onAction = useCallback(
    (action: TargetRowAction, target: AuditTarget) => {
      switch (action) {
        case 'edit':
          setEditing(target)
          return
        case 'quick_check':
          quickCheck([target.id])
          return
        case 'quick_check_channels':
          quickCheck([target.id], 'channels')
          return
        case 'reading':
          setDetailId(target.quick?.reading?.id ?? null)
          return
        case 'deep_on':
          setDeepMutate({ target, on: true })
          return
        case 'deep_off':
          // Stopping a logged name writes a permanent log entry: confirm.
          if (target.enabled && target.logged_state) {
            setConfirmed({ kind: 'disable', target })
            return
          }
          setDeepMutate({ target, on: false })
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
        default:
          setConfirmed({ kind: action, target })
      }
    },
    [quickCheck, setDeepMutate]
  )

  const targets = targetsQuery.data ?? EMPTY_TARGETS
  const unaudited = useMemo(() => targets.filter(hasNoCheck), [targets])
  const overview = overviewQuery.data
  const freshDays =
    overview?.quick_coverage?.fresh_days ??
    overview?.quick_check?.fresh_days ??
    QUICK_FRESH_DAYS_DEFAULT
  const setupLeft = overview?.setup != null && overview.setup.next_step !== ''
  const filterPublic = (bucket: string) =>
    setColumnFilters((previous) => [
      ...previous.filter((filter) => filter.id !== 'public'),
      { id: 'public', value: [bucket] },
    ])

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
      {unaudited.length > 0 && (
        <Alert>
          <AlertDescription className='flex flex-wrap items-center gap-2'>
            <span>
              {t(
                '{{n}} site names have no check turned on; users do not see them.',
                { n: formatNumber(unaudited.length, locale) }
              )}
            </span>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={quickAll.isPending}
              onClick={() =>
                quickAll.mutate(unaudited.map((target) => target.id))
              }
            >
              {t('Turn on quick check for all of them')}
            </Button>
            <span className='text-muted-foreground'>
              {t('This does not raise the daily budget.')}
            </span>
          </AlertDescription>
        </Alert>
      )}
      {overview && (
        <OverviewWarnings
          texts={byWarningPriority(overview.warnings ?? [])
            .filter((code) => code !== 'names_not_audited')
            .map((code) => warningText(t, code, overview))}
        />
      )}
      {overviewQuery.isError && (
        <ErrorState onRetry={() => void overviewQuery.refetch()} />
      )}
      {overview && (
        <OverviewCounters overview={overview} onFilter={filterPublic} />
      )}
      <PendingEnableBanner
        overview={overview}
        targets={targets}
        onPrepare={setSetup}
        onOpenSection={onOpenSection}
      />
      <section className='space-y-3'>
        <div className='flex items-center justify-between gap-2'>
          <h2 className='text-base font-semibold'>{t('Site name')}</h2>
          <Button size='sm' onClick={() => setAdding(true)}>
            <Plus className='size-4' aria-hidden='true' />
            {t('Add site names')}
          </Button>
        </div>
        {targetsQuery.isError ? (
          <ErrorState onRetry={() => void targetsQuery.refetch()} />
        ) : (
          <SiteNamesTable
            targets={targets}
            freshDays={freshDays}
            columnFilters={columnFilters}
            onColumnFiltersChange={setColumnFilters}
            onAction={onAction}
            isLoading={!targetsQuery.data}
            isFetching={targetsQuery.isFetching}
            renderBulkActions={(table) => (
              <BulkTargetActions
                table={table}
                onQuickCheck={(ids) => quickCheck(ids)}
                onPrepare={setSetup}
              />
            )}
          />
        )}
      </section>
      {/* Settings after the table: the table is what root works in. */}
      <SettingsCard overview={overview} targets={targets} />
      {adding && (
        <AddSiteNamesDialog
          open
          onOpenChange={setAdding}
          onPrepare={setSetup}
          onQuickCheck={(ids) => quickCheck(ids)}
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
      {quickRequest && (
        <QuickCheckCostDialog
          request={quickRequest}
          onOpenChange={(open) => {
            if (!open) setQuickRequest(null)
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
