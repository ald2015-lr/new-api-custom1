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
import type {
  ColumnDef,
  ColumnFiltersState,
  FilterFn,
  OnChangeFn,
  Table,
} from '@tanstack/react-table'
import { useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  DataTablePage,
  DataTableRowActionMenu,
  useDataTable,
} from '@/components/data-table'
import { StatusBadge } from '@/components/status-badge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import {
  STATUS_FILTERS,
  VENDOR_LABEL_KEYS,
  VENDOR_ORDER,
} from '@/features/model-status/constants'
import {
  cardSentence,
  statusBadgeOf,
} from '@/features/model-status/lib/view-model'
import type { Vendor } from '@/features/model-status/types'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  AUDIT_GATES,
  MODEL_STATES,
  QUICK_CHECK_READINGS,
  STATE_REASONS,
  codeLabel,
  codeVariant,
} from '../constants'
import {
  compareTargetsByPublicRank,
  deepFacetOf,
  publicFacetOf,
  publicSummaryOf,
} from '../lib/public-state'
import { quickCheckChip } from '../lib/quick-check'
import { isLegacyTarget } from '../lib/status-rows'
import type { AuditTarget } from '../types'

export type TargetRowAction =
  | 'quick_check'
  | 'quick_check_channels'
  | 'reading'
  | 'audit'
  | 'channels'
  | 'edit'
  | 'deep_on'
  | 'deep_off'
  | 'convert'
  | 'delete'
  | 'prepare'

type SiteNamesTableProps = {
  targets: AuditTarget[]
  /** Days a quick result stays valid (for the stale sentence). */
  freshDays: number
  columnFilters: ColumnFiltersState
  onColumnFiltersChange: OnChangeFn<ColumnFiltersState>
  onAction: (action: TargetRowAction, target: AuditTarget) => void
  /** The bulk action bar for the selected rows. */
  renderBulkActions: (table: Table<AuditTarget>) => ReactNode
  isLoading: boolean
  isFetching: boolean
}

/** Rows whose facet value is one of the picked values. */
const inPicked: FilterFn<AuditTarget> = (row, columnId, value: unknown) => {
  if (!Array.isArray(value) || value.length === 0) return true
  return value.includes(row.getValue(columnId))
}

/** The public state users see, with its sentence and the paused tag. */
function PublicCell(props: { target: AuditTarget; freshDays: number }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const summary = publicSummaryOf(props.target, props.freshDays)
  if (!summary) {
    return (
      <span className='text-muted-foreground text-sm'>
        {t('Not public: no check is on')}
      </span>
    )
  }
  const badge = statusBadgeOf(summary)
  const sentence = cardSentence(summary, { locale, now: new Date() })
  return (
    <div className='flex max-w-md min-w-48 flex-col items-start gap-1 whitespace-normal'>
      <div className='flex flex-wrap items-center gap-1.5'>
        <StatusBadge
          icon={badge.icon ?? undefined}
          variant={badge.variant}
          copyable={false}
          className={cn(
            badge.tone,
            'h-auto min-h-6 py-0.5 leading-snug whitespace-normal'
          )}
        >
          <span>{t(badge.labelKey)}</span>
        </StatusBadge>
        {summary.paused && (
          <Badge variant='outline' className='font-normal'>
            {t('Paused')}
          </Badge>
        )}
      </div>
      {sentence && (
        <span className='text-muted-foreground text-xs leading-snug'>
          {t(sentence.key, {
            ...sentence.params,
            ...(sentence.vendorLabelKey
              ? { vendor: t(sentence.vendorLabelKey) }
              : {}),
          })}
        </span>
      )}
    </div>
  )
}

/** The newest quick reading, what runs or waits, or Off. */
function QuickCell(props: { target: AuditTarget; onOpen: () => void }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const target = props.target
  const quick = target.quick
  const reading = quick?.reading ?? null
  const lines: ReactNode[] = []
  if (reading) {
    const known =
      reading.reading && Object.hasOwn(QUICK_CHECK_READINGS, reading.reading)
    const chip = known
      ? {
          label: codeLabel(t, QUICK_CHECK_READINGS, reading.reading ?? ''),
          variant: codeVariant(QUICK_CHECK_READINGS, reading.reading ?? ''),
        }
      : quickCheckChip(t, reading)
    lines.push(
      <div key='reading' className='flex flex-wrap items-center gap-1.5'>
        <Button
          type='button'
          variant='link'
          size='sm'
          className='h-auto p-0'
          onClick={props.onOpen}
        >
          <StatusBadge
            label={chip.label}
            variant={chip.variant}
            copyable={false}
          />
        </Button>
        <span className='text-muted-foreground text-xs'>
          {formatTimestampToDate(reading.finished_at)}
        </span>
      </div>
    )
  }
  if (quick?.running) {
    lines.push(
      <StatusBadge
        key='running'
        label={t('Checking')}
        variant='info'
        copyable={false}
      />
    )
  } else if (target.quick_check && (quick?.next_at ?? 0) > 0) {
    lines.push(
      <span key='next' className='text-muted-foreground text-xs'>
        {t('Next check {{time}}', {
          time: new Intl.DateTimeFormat(locale, {
            dateStyle: 'short',
            timeStyle: 'short',
          }).format(new Date((quick?.next_at ?? 0) * 1000)),
        })}
      </span>
    )
  } else if (target.quick_check && quick?.alias) {
    lines.push(
      <span key='alias' className='text-muted-foreground text-xs'>
        {t('Name does not say which model')}
      </span>
    )
  } else if (target.quick_check && quick?.supported === false) {
    lines.push(
      <span key='unsupported' className='text-muted-foreground text-xs'>
        {t('Quick check not supported')}
      </span>
    )
  } else if (target.quick_check) {
    lines.push(
      <span key='waiting' className='text-muted-foreground text-xs'>
        {t('Waiting for its turn')}
      </span>
    )
  }
  if (!target.quick_check) {
    lines.push(
      <span key='off' className='text-muted-foreground text-xs'>
        {t('Off')}
      </span>
    )
  }
  return <div className='flex flex-col items-start gap-0.5'>{lines}</div>
}

/** Deep comparison: off, waiting for its baseline, or on with its state. */
function DeepCell(props: { target: AuditTarget }) {
  const { t } = useTranslation()
  const target = props.target
  if (target.pending_enable && !target.enabled) {
    return (
      <StatusBadge
        label={t('Waiting for baseline')}
        variant='warning'
        copyable={false}
      />
    )
  }
  if (!target.enabled) {
    return <span className='text-muted-foreground text-xs'>{t('Off')}</span>
  }
  const state = target.deep_status?.state ?? ''
  const reason = target.deep_status?.reason ?? ''
  const lastRun = target.deep_status?.last_run_at ?? 0
  return (
    <div className='flex flex-col items-start gap-0.5'>
      <StatusBadge
        label={codeLabel(t, MODEL_STATES, state)}
        variant={codeVariant(MODEL_STATES, state)}
        copyable={false}
      />
      {reason && (
        <span className='text-muted-foreground text-xs'>
          {codeLabel(t, STATE_REASONS, reason)}
        </span>
      )}
      {lastRun > 0 && (
        <span className='text-muted-foreground text-xs'>
          {formatTimestampToDate(lastRun)}
        </span>
      )}
      <DeepSkip target={target} />
    </div>
  )
}

/**
 * Why the deep audits of a name are skipped; a low bank waiting for its
 * batches to activate says so. The list read computes the anchoring wait.
 */
function DeepSkip(props: { target: AuditTarget }) {
  const { t } = useTranslation()
  const skip = props.target.skip ?? ''
  if (!skip) return null
  return (
    <span className='text-muted-foreground text-xs'>
      {skip === 'bank_low' && props.target.bank_waiting_anchor
        ? t('Waiting for log anchoring (up to a day)')
        : codeLabel(t, AUDIT_GATES, skip)}
    </span>
  )
}

/**
 * Every site name in the audit, problem first, with what users see, the
 * quick checks and the deep comparison. Filters, search, paging and the
 * selection run in the browser over the one list read.
 */
export function SiteNamesTable(props: SiteNamesTableProps) {
  const { t } = useTranslation()
  const onAction = props.onAction
  const freshDays = props.freshDays
  const data = useMemo(
    () => [...props.targets].sort(compareTargetsByPublicRank),
    [props.targets]
  )

  const columns = useMemo<ColumnDef<AuditTarget>[]>(
    () => [
      {
        id: 'select',
        header: ({ table }) => (
          <Checkbox
            checked={table.getIsAllPageRowsSelected()}
            indeterminate={table.getIsSomePageRowsSelected()}
            onCheckedChange={(value) =>
              table.toggleAllPageRowsSelected(!!value)
            }
            aria-label={t('Select all')}
          />
        ),
        cell: ({ row }) => (
          <Checkbox
            checked={row.getIsSelected()}
            onCheckedChange={(value) => row.toggleSelected(!!value)}
            aria-label={t('Select {{name}}', {
              name: row.original.public_name,
            })}
          />
        ),
        enableSorting: false,
        enableHiding: false,
        size: 40,
      },
      {
        id: 'name',
        accessorFn: (target) => target.public_name,
        header: t('Site name'),
        meta: { mobileTitle: true, label: t('Site name') },
        cell: ({ row }) => {
          const target = row.original
          const vendor = (target.vendor ?? '') as Vendor
          return (
            <div className='flex flex-col items-start gap-0.5'>
              <span className='inline-flex items-center gap-1 font-mono'>
                {target.public_name}
                <CopyButton value={target.public_name} className='size-6' />
              </span>
              <span className='text-muted-foreground flex flex-wrap gap-1.5 text-xs'>
                {VENDOR_LABEL_KEYS[vendor] && (
                  <span>{t(VENDOR_LABEL_KEYS[vendor])}</span>
                )}
                {target.relay && <span>{t('Relay')}</span>}
              </span>
            </div>
          )
        },
      },
      {
        id: 'public',
        accessorFn: publicFacetOf,
        header: t('Public status'),
        filterFn: inPicked,
        meta: { mobileBadge: true, label: t('Public status') },
        cell: ({ row }) => (
          <PublicCell target={row.original} freshDays={freshDays} />
        ),
      },
      {
        id: 'quick',
        accessorFn: (target) => (target.quick_check ? 'on' : 'off'),
        header: t('Quick check'),
        filterFn: inPicked,
        meta: { label: t('Quick check') },
        cell: ({ row }) => (
          <QuickCell
            target={row.original}
            onOpen={() => onAction('reading', row.original)}
          />
        ),
      },
      {
        id: 'deep',
        accessorFn: deepFacetOf,
        header: t('Deep comparison'),
        filterFn: inPicked,
        meta: { label: t('Deep comparison') },
        cell: ({ row }) => <DeepCell target={row.original} />,
      },
      {
        id: 'vendor',
        accessorFn: (target) => target.vendor ?? 'other',
        header: t('Vendor'),
        filterFn: inPicked,
        enableHiding: true,
        meta: { mobileHidden: true },
      },
      {
        id: 'actions',
        header: () => <span className='sr-only'>{t('Actions')}</span>,
        meta: { mobileHidden: false },
        cell: ({ row }) => {
          const target = row.original
          return (
            <DataTableRowActionMenu
              ariaLabel={t('Actions for {{name}}', {
                name: target.public_name,
              })}
            >
              <DropdownMenuItem onClick={() => onAction('quick_check', target)}>
                {t('Quick check now')}
              </DropdownMenuItem>
              <DropdownMenuItem
                onClick={() => onAction('quick_check_channels', target)}
              >
                {t('Check each channel')}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => onAction('edit', target)}>
                {t('Edit')}
              </DropdownMenuItem>
              {target.enabled || target.pending_enable ? (
                <DropdownMenuItem onClick={() => onAction('deep_off', target)}>
                  {t('Turn off deep comparison')}
                </DropdownMenuItem>
              ) : (
                <DropdownMenuItem onClick={() => onAction('deep_on', target)}>
                  {t('Turn on deep comparison')}
                </DropdownMenuItem>
              )}
              {target.enabled && (
                <DropdownMenuItem onClick={() => onAction('audit', target)}>
                  {t('Audit now')}
                </DropdownMenuItem>
              )}
              {target.enabled && (
                <DropdownMenuItem onClick={() => onAction('channels', target)}>
                  {t('Check channels')}
                </DropdownMenuItem>
              )}
              {target.pending_enable && (
                <DropdownMenuItem onClick={() => onAction('prepare', target)}>
                  {t('Prepare baseline')}
                </DropdownMenuItem>
              )}
              {isLegacyTarget(target) && (
                <DropdownMenuItem onClick={() => onAction('convert', target)}>
                  {t('Switch to per-name keying')}
                </DropdownMenuItem>
              )}
              <DropdownMenuItem
                className='text-destructive focus:text-destructive'
                onClick={() => onAction('delete', target)}
              >
                {t('Delete site name')}
              </DropdownMenuItem>
            </DataTableRowActionMenu>
          )
        },
      },
    ],
    [t, onAction, freshDays]
  )

  const { table } = useDataTable({
    data,
    columns,
    enableRowSelection: true,
    getRowId: (target) => String(target.id),
    enableSorting: false,
    columnFilters: props.columnFilters,
    onColumnFiltersChange: props.onColumnFiltersChange,
    initialColumnVisibility: { vendor: false },
    columnVisibilityStorageKey: false,
    withFilteredRowModel: true,
    withPaginationRowModel: true,
    withFacetedRowModel: true,
  })

  const vendors = VENDOR_ORDER.filter((vendor) =>
    props.targets.some((target) => (target.vendor ?? 'other') === vendor)
  )

  return (
    <DataTablePage
      table={table}
      columns={columns}
      isLoading={props.isLoading}
      isFetching={props.isFetching}
      fixedHeight={false}
      emptyTitle={t('No site name is audited yet')}
      toolbarProps={{
        searchKey: 'name',
        searchPlaceholder: t('Search names or models'),
        hideViewOptions: true,
        filters: [
          {
            columnId: 'public',
            title: t('Public status'),
            options: [
              ...STATUS_FILTERS.map((filter) => ({
                label: t(filter.labelKey),
                value: filter.value,
              })),
              { label: t('Not public: no check is on'), value: 'unlisted' },
            ],
          },
          {
            columnId: 'quick',
            title: t('Quick check'),
            options: [
              { label: t('On'), value: 'on' },
              { label: t('Off'), value: 'off' },
            ],
          },
          {
            columnId: 'deep',
            title: t('Deep comparison'),
            options: [
              { label: t('On'), value: 'on' },
              { label: t('Waiting for baseline'), value: 'waiting' },
              { label: t('Off'), value: 'off' },
            ],
          },
          ...(vendors.length > 1
            ? [
                {
                  columnId: 'vendor',
                  title: t('Vendor'),
                  options: vendors.map((vendor) => ({
                    label: t(VENDOR_LABEL_KEYS[vendor]),
                    value: vendor,
                  })),
                },
              ]
            : []),
        ],
      }}
      bulkActions={props.renderBulkActions(table)}
    />
  )
}
