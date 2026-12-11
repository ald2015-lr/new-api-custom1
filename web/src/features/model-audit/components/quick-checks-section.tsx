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
import { useQueryClient } from '@tanstack/react-query'
import { getRouteApi } from '@tanstack/react-router'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  DataTableRowActionMenu,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { SettingsSwitchField } from '@/features/system-settings/components/settings-form-layout'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import { updateTarget } from '../api'
import {
  OPTION_KEYS,
  QUICK_CHECK_MAX_REQUESTS,
  QUICK_CHECK_SET_LABELS,
  QUICK_CHECK_STATUSES,
  QUICK_CHECK_VERDICTS,
  codeLabel,
} from '../constants'
import {
  TARGET_CHANGE_KEYS,
  markAuditWrite,
  modelAuditKeys,
  useAuditMutation,
  useQuickCheckEstimate,
  useQuickChecksLatest,
  useTargets,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import {
  channelSummary,
  detectedText,
  quickCheckChip,
} from '../lib/quick-check'
import type {
  AuditTarget,
  QuickCheckEstimateRequest,
  QuickCheckLatest,
  QuickCheckSet,
} from '../types'
import { BudgetCaps } from './budget-caps'
import { PagedNameTable } from './paged-name-table'
import { QuickCheckCostDialog } from './quick-check-cost-dialog'
import { QuickCheckDetailDialog } from './quick-check-detail-dialog'
import { QuickCheckHistory } from './quick-check-history'

const route = getRouteApi('/_authenticated/model-audit/$section')

const DAILY_SWITCH_ID = 'fp-quick-daily-switch'
const PUBLIC_SWITCH_ID = 'fp-quick-public-switch'

type QuickCheckRow = { target: AuditTarget; latest: QuickCheckLatest | null }

/** The site result of a name: its chip, or "Checking" while one runs. */
function SiteResult(props: {
  row: QuickCheckRow
  onOpen: (id: number) => void
}) {
  const { t } = useTranslation()
  const latest = props.row.latest
  const running = (latest?.active ?? []).some((a) => a.path === 'site')
  if (running) {
    return (
      <StatusBadge
        label={codeLabel(t, QUICK_CHECK_STATUSES, 'running')}
        variant='info'
        copyable={false}
      />
    )
  }
  const site = latest?.site
  if (!site) return <span className='text-muted-foreground'>-</span>
  const chip = quickCheckChip(t, site)
  const detected = detectedText(t, site)
  return (
    <div className='flex flex-col items-start gap-0.5'>
      <Button
        type='button'
        variant='link'
        size='sm'
        className='h-auto p-0'
        onClick={() => props.onOpen(site.id)}
      >
        <StatusBadge
          label={chip.label}
          variant={chip.variant}
          copyable={false}
        />
      </Button>
      {detected && (
        <span className='text-muted-foreground text-xs'>
          {t('Detected: {{model}}', { model: detected })}
        </span>
      )}
    </div>
  )
}

/** "3 channels: 2 No problem found, 1 Looks like another vendor's model". */
function ChannelResults(props: { latest: QuickCheckLatest | null }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const summary = channelSummary(props.latest?.channels ?? [])
  if (summary.total === 0) {
    return <span className='text-muted-foreground'>-</span>
  }
  const parts = summary.counts.map(
    (entry) =>
      `${formatNumber(entry.count, locale)} ${
        Object.hasOwn(QUICK_CHECK_VERDICTS, entry.verdict)
          ? codeLabel(t, QUICK_CHECK_VERDICTS, entry.verdict)
          : codeLabel(t, QUICK_CHECK_STATUSES, entry.verdict)
      }`
  )
  return (
    <span className='text-sm'>
      {t('{{count}} channels', {
        count: formatNumber(summary.total, locale),
      })}
      : {parts.join(', ')}
    </span>
  )
}

/** The newest finish time of a name's checks. */
function lastFinished(latest: QuickCheckLatest | null) {
  const times = [
    latest?.site?.finished_at ?? 0,
    ...(latest?.channels ?? []).map((check) => check.finished_at),
  ]
  return Math.max(0, ...times)
}

/** Daily switch, set, budget and the user-page switch of quick checks. */
function QuickCheckSettings(props: { anyDaily: boolean }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const optionsQuery = useSystemOptions()
  const updateOption = useUpdateOption()
  const [dailyOpen, setDailyOpen] = useState(false)
  const [publicOpen, setPublicOpen] = useState(false)
  const options = optionsQuery.data?.data ?? []
  const option = (key: string) => options.find((o) => o.key === key)?.value
  const dailyOn = option(OPTION_KEYS.quickEnabled) === 'true'
  const publicOn = option(OPTION_KEYS.quickPublic) === 'true'
  const checkSet: QuickCheckSet =
    option(OPTION_KEYS.quickSet) === 'standard' ? 'standard' : 'lite'
  const dailyEstimate = useQuickCheckEstimate(
    props.anyDaily ? { path: 'site', check_set: checkSet, daily: true } : null
  )
  const save = (key: string, value: string, onDone?: () => void) =>
    updateOption.mutate(
      { key, value },
      {
        onSuccess: () => {
          markAuditWrite()
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.overview,
          })
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.quickCheckEstimate,
          })
        },
        onSettled: onDone,
      }
    )
  const syncNote = t(
    'Other servers apply this at their next sync (within a minute by default)'
  )
  // Names without a price never run unattended: say so next to the cost.
  const unpricedDaily = (dailyEstimate.data?.items ?? []).filter(
    (item) => item.skip === 'price_unknown'
  ).length

  return (
    <section className='bg-card space-y-3 rounded-lg border p-4'>
      <SettingsSwitchField
        controlId={DAILY_SWITCH_ID}
        checked={dailyOn}
        disabled={updateOption.isPending || !optionsQuery.data}
        onCheckedChange={(checked) => {
          if (checked) setDailyOpen(true)
          else save(OPTION_KEYS.quickEnabled, 'false')
        }}
        label={t('Check every day')}
        description={syncNote}
      />
      {dailyEstimate.data && (
        <p className='text-muted-foreground text-sm'>
          {t('About {{amount}} a day, cap {{cap}}', {
            amount: formatUsd(dailyEstimate.data.total_usd, locale),
            cap: formatUsd(dailyEstimate.data.budget.cap_usd, locale),
          })}
          {(dailyEstimate.data.over_cap_names ?? 0) > 0 && (
            <>
              {' '}
              {t('{{count}} names would not be checked that day', {
                count: formatNumber(dailyEstimate.data.over_cap_names, locale),
              })}
            </>
          )}
          {unpricedDaily > 0 && (
            <>
              {' '}
              {t(
                '{{count}} names have no price estimate, so they are not checked automatically',
                { count: formatNumber(unpricedDaily, locale) }
              )}
            </>
          )}
        </p>
      )}
      <div className='flex flex-wrap items-center gap-2 text-sm'>
        <Label htmlFor='fp-quick-daily-set'>{t('Check set')}</Label>
        <NativeSelect
          id='fp-quick-daily-set'
          value={checkSet}
          disabled={updateOption.isPending || !optionsQuery.data}
          onChange={(event) => save(OPTION_KEYS.quickSet, event.target.value)}
        >
          {Object.keys(QUICK_CHECK_SET_LABELS).map((set) => (
            <NativeSelectOption key={set} value={set}>
              {codeLabel(t, QUICK_CHECK_SET_LABELS, set)}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      <BudgetCaps />
      <SettingsSwitchField
        controlId={PUBLIC_SWITCH_ID}
        checked={publicOn}
        disabled={updateOption.isPending || !optionsQuery.data}
        onCheckedChange={(checked) => {
          if (checked) setPublicOpen(true)
          else save(OPTION_KEYS.quickPublic, 'false')
        }}
        label={t('Show strong findings on the user page')}
        description={t(
          'Users then see one line such as "answers looked like another vendor\'s model (for reference only)" on names with a strong finding.'
        )}
      />
      {dailyOpen && (
        <QuickCheckCostDialog
          request={{ path: 'site', check_set: checkSet, daily: true }}
          onOpenChange={setDailyOpen}
          confirmDailyPending={updateOption.isPending}
          onConfirmDaily={() =>
            save(OPTION_KEYS.quickEnabled, 'true', () => setDailyOpen(false))
          }
        />
      )}
      <ConfirmDialog
        open={publicOpen}
        onOpenChange={setPublicOpen}
        title={t('Show strong findings on the user page')}
        desc={t(
          'Users then see one line such as "answers looked like another vendor\'s model (for reference only)" on names with a strong finding.'
        )}
        isLoading={updateOption.isPending}
        handleConfirm={() =>
          save(OPTION_KEYS.quickPublic, 'true', () => setPublicOpen(false))
        }
        finalFocus={() =>
          document.querySelector<HTMLElement>(`#${PUBLIC_SWITCH_ID}`)
        }
      />
    </section>
  )
}

/**
 * Key-less quick checks (spec 8.8): which vendor and generation answers
 * behind each name, from token counts and error behaviour, per name or per
 * channel, with the cost shown before anything runs.
 */
export function QuickChecksSection() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const targetsQuery = useTargets()
  const latestQuery = useQuickChecksLatest()
  const [selected, setSelected] = useState<ReadonlySet<number>>(new Set())
  const [costRequest, setCostRequest] =
    useState<QuickCheckEstimateRequest | null>(null)
  const [detailId, setDetailId] = useState<number | null>(null)
  const daily = useAuditMutation({
    mutationFn: (target: AuditTarget) =>
      updateTarget(target.id, { quick_check: !target.quick_check }),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const rows = useMemo<QuickCheckRow[]>(() => {
    const byTarget = new Map(
      (latestQuery.data ?? []).map((item) => [item.target_id, item])
    )
    return (targetsQuery.data ?? []).map((target) => ({
      target,
      latest: byTarget.get(target.id) ?? null,
    }))
  }, [targetsQuery.data, latestQuery.data])
  const anyDaily = rows.some((row) => row.target.quick_check)
  const historyTarget = rows.find((row) => row.target.id === search.qTarget)

  const check = (targetIds: number[], path: 'site' | 'channels') =>
    setCostRequest({
      target_ids: targetIds,
      path,
      check_set: 'lite',
      daily: false,
    })
  const toggleSelected = (id: number) =>
    setSelected((previous) => {
      const next = new Set(previous)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })

  const columns: StaticDataTableColumn<QuickCheckRow>[] = [
    {
      id: 'select',
      header: <span className='sr-only'>{t('Select')}</span>,
      cell: (row) => (
        <Checkbox
          checked={selected.has(row.target.id)}
          onCheckedChange={() => toggleSelected(row.target.id)}
          aria-label={t('Select {{name}}', { name: row.target.public_name })}
        />
      ),
    },
    {
      id: 'name',
      header: t('Site name'),
      cell: (row) => (
        <div className='flex flex-col'>
          <span className='font-mono'>{row.target.public_name}</span>
          <span className='text-muted-foreground text-xs'>
            {t('The name says {{model}}', {
              model: row.target.baseline_model_key || row.target.public_name,
            })}
          </span>
        </div>
      ),
    },
    {
      id: 'site',
      header: t('Through the site'),
      cell: (row) => <SiteResult row={row} onOpen={setDetailId} />,
    },
    {
      id: 'channels',
      header: t('Channels'),
      cell: (row) => <ChannelResults latest={row.latest} />,
    },
    {
      id: 'last',
      header: t('Last check'),
      cell: (row) => {
        const at = lastFinished(row.latest)
        return at > 0 ? formatTimestampToDate(at) : '-'
      },
    },
    {
      id: 'daily',
      header: t('Check every day'),
      cell: (row) => (
        <Checkbox
          checked={row.target.quick_check === true}
          disabled={daily.isPending}
          onCheckedChange={() => daily.mutate(row.target)}
          aria-label={t('Check {{name}} every day', {
            name: row.target.public_name,
          })}
        />
      ),
    },
    {
      id: 'actions',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (row) => (
        <DataTableRowActionMenu
          ariaLabel={t('Actions for {{name}}', {
            name: row.target.public_name,
          })}
        >
          <DropdownMenuItem onClick={() => check([row.target.id], 'site')}>
            {t('Check now')}
          </DropdownMenuItem>
          <DropdownMenuItem onClick={() => check([row.target.id], 'channels')}>
            {t('Check each channel')}
          </DropdownMenuItem>
          <DropdownMenuItem
            onClick={() =>
              void navigate({
                search: (previous) => ({
                  ...previous,
                  qTarget: row.target.id,
                  qPage: undefined,
                }),
              })
            }
          >
            {t('History')}
          </DropdownMenuItem>
        </DataTableRowActionMenu>
      ),
    },
  ]

  let table = <LoadingState />
  if (targetsQuery.isError || latestQuery.isError) {
    table = (
      <ErrorState
        onRetry={() => {
          void targetsQuery.refetch()
          void latestQuery.refetch()
        }}
      />
    )
  } else if (targetsQuery.data && latestQuery.data) {
    table = (
      <PagedNameTable
        columns={columns}
        rows={rows}
        getRowKey={(row) => row.target.id}
        searchText={(row) => row.target.public_name}
        emptyContent={t('No site name is audited yet')}
      />
    )
  }

  return (
    <div className='space-y-4'>
      <section className='space-y-2 text-sm'>
        <p>
          {t(
            'Quick checks need no official key: the audit account calls the name like a normal user and sends about a dozen short questions, then reads the token counts and error messages to tell which vendor and generation answers. It cannot tell models of one generation apart (for example 3.8 Flash and 3.5 Flash), and the results are for reference only. To confirm the exact model, use the full audit.'
          )}
        </p>
        <p className='text-muted-foreground'>
          {t(
            'Per-call priced names are charged per request: lite sends {{lite}} requests, standard up to {{standard}}.',
            {
              lite: formatNumber(QUICK_CHECK_MAX_REQUESTS.lite, locale),
              standard: formatNumber(QUICK_CHECK_MAX_REQUESTS.standard, locale),
            }
          )}
        </p>
        <p className='text-muted-foreground text-xs'>
          {t(
            'Method: LLMprobe-engine identity signals (BazaarLink, AGPL-3.0), ported into this system. It never contacts bazaarlink.ai.'
          )}
        </p>
      </section>
      <QuickCheckSettings anyDaily={anyDaily} />
      <section className='space-y-3'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <h2 className='text-base font-semibold'>{t('Quick checks')}</h2>
          <Button
            size='sm'
            disabled={selected.size === 0}
            onClick={() => check([...selected], 'site')}
          >
            {t('Check selected names')}
          </Button>
        </div>
        {table}
      </section>
      <QuickCheckHistory
        target={
          historyTarget
            ? {
                id: historyTarget.target.id,
                name: historyTarget.target.public_name,
              }
            : null
        }
        onOpenCheck={setDetailId}
      />
      {costRequest && (
        <QuickCheckCostDialog
          request={costRequest}
          onOpenChange={(open) => {
            if (!open) setCostRequest(null)
          }}
          // Queued names leave the selection, so a closed dialog leaves
          // only the names still to check selected.
          onStarted={(ids) =>
            setSelected((previous) => {
              const next = new Set(previous)
              for (const id of ids) next.delete(id)
              return next
            })
          }
        />
      )}
      <QuickCheckDetailDialog
        checkId={detailId}
        onOpenChange={(open) => {
          if (!open) setDetailId(null)
        }}
      />
    </div>
  )
}
