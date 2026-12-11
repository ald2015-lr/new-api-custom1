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
import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  DataTableRowActionMenu,
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import {
  AUDIT_GATES,
  MODEL_STATES,
  STATE_REASONS,
  codeLabel,
  codeVariant,
} from '../constants'
import { useBatches } from '../hooks/use-model-audit'
import {
  type StatusRow,
  isLegacyTarget,
  waitsForAnchoring,
} from '../lib/status-rows'
import type { AuditTarget } from '../types'

export type TargetRowAction =
  | 'audit'
  | 'channels'
  | 'edit'
  | 'toggle'
  | 'convert'
  | 'delete'

type SiteNamesTableProps = {
  rows: StatusRow[]
  onAction: (action: TargetRowAction, target: AuditTarget) => void
}

/** "Reference only" with its explanation, reachable by keyboard. */
function RelayBadge() {
  const { t } = useTranslation()
  const descriptionId = useId()
  const explanation = t(
    'This name goes through relays that add their own prompts. Its result compares the relay with the official model; users see facts only.'
  )
  return (
    <>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              type='button'
              variant='outline'
              size='sm'
              aria-describedby={descriptionId}
            />
          }
        >
          {t('Reference only')}
        </TooltipTrigger>
        <TooltipContent>{explanation}</TooltipContent>
      </Tooltip>
      <span id={descriptionId} className='sr-only'>
        {explanation}
      </span>
    </>
  )
}

/** The skip code; a low bank waiting for its batches to activate says so. */
function SkipCell(props: { target: AuditTarget }) {
  const { t } = useTranslation()
  const skip = props.target.skip ?? ''
  const batchesQuery = useBatches(
    skip === 'bank_low' ? props.target.baseline_id : null
  )
  if (!skip) return <span className='text-muted-foreground'>-</span>
  if (
    skip === 'bank_low' &&
    waitsForAnchoring(batchesQuery.data?.items ?? [])
  ) {
    return <span>{t('Waiting for log anchoring (up to a day)')}</span>
  }
  return <span>{codeLabel(t, AUDIT_GATES, skip)}</span>
}

/** One row per audit target with its state, bank and skip. */
export function SiteNamesTable(props: SiteNamesTableProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)

  const columns: StaticDataTableColumn<StatusRow>[] = [
    {
      id: 'name',
      header: t('Site name'),
      cell: (row) => (
        <span className='inline-flex items-center gap-1 font-mono'>
          {row.target.public_name}
          <CopyButton value={row.target.public_name} className='size-6' />
        </span>
      ),
    },
    {
      id: 'baseline',
      header: t('Baseline model'),
      cell: (row) => (
        <div className='flex flex-col'>
          <span className='font-mono'>{row.baselineKey}</span>
          {row.sharingNames.length > 1 && (
            <span className='text-muted-foreground text-xs'>
              {t('Site names sharing it: {{names}}', {
                names: formatNumber(row.sharingNames.length, locale),
              })}
            </span>
          )}
        </div>
      ),
    },
    {
      id: 'relay',
      header: t('Relay'),
      cell: (row) => (row.target.relay ? <RelayBadge /> : null),
    },
    {
      id: 'state',
      header: t('Status'),
      cell: (row) => {
        const state = row.status?.state ?? ''
        const reason = row.status?.reason ?? ''
        return (
          <div className='flex flex-col gap-0.5'>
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
          </div>
        )
      },
    },
    {
      id: 'last',
      header: t('Last audit'),
      cell: (row) => formatTimestampToDate(row.status?.last_run_at),
    },
    {
      id: 'recent',
      header: t('Recent audits'),
      cell: (row) =>
        row.status
          ? `${formatNumber(row.status.pass_7d, locale)}/${formatNumber(row.status.runs_7d, locale)}`
          : '-',
    },
    {
      id: 'bank',
      header: t('Bank'),
      cell: (row) => {
        const levels = [
          { layer: 'KBF', level: row.bank?.kbf },
          { layer: 'FC', level: row.bank?.fc },
        ].filter((entry) => entry.level)
        if (levels.length === 0) return '-'
        return (
          <div className='flex flex-col text-xs'>
            {levels.map((entry) => (
              <span key={entry.layer}>
                {t('{{layer}}: {{eligible}} eligible, {{days}} days', {
                  layer: entry.layer,
                  eligible: formatNumber(entry.level?.eligible, locale),
                  days: formatNumber(entry.level?.days, locale),
                })}
              </span>
            ))}
          </div>
        )
      },
    },
    {
      id: 'skip',
      header: t('Skipped'),
      cell: (row) => <SkipCell target={row.target} />,
    },
    {
      id: 'enabled',
      header: t('Enabled'),
      cell: (row) => (
        <StatusBadge
          label={row.target.enabled ? t('Enabled') : t('Disabled')}
          variant={row.target.enabled ? 'success' : 'neutral'}
          copyable={false}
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
          <DropdownMenuItem onClick={() => props.onAction('audit', row.target)}>
            {t('Audit now')}
          </DropdownMenuItem>
          <DropdownMenuItem
            onClick={() => props.onAction('channels', row.target)}
          >
            {t('Check channels')}
          </DropdownMenuItem>
          <DropdownMenuItem onClick={() => props.onAction('edit', row.target)}>
            {t('Edit')}
          </DropdownMenuItem>
          <DropdownMenuItem
            onClick={() => props.onAction('toggle', row.target)}
          >
            {row.target.enabled ? t('Disable') : t('Enable')}
          </DropdownMenuItem>
          {isLegacyTarget(row.target) && (
            <DropdownMenuItem
              onClick={() => props.onAction('convert', row.target)}
            >
              {t('Switch to per-name keying')}
            </DropdownMenuItem>
          )}
          <DropdownMenuItem
            className='text-destructive focus:text-destructive'
            onClick={() => props.onAction('delete', row.target)}
          >
            {t('Delete site name')}
          </DropdownMenuItem>
        </DataTableRowActionMenu>
      ),
    },
  ]

  return (
    <StaticDataTable
      columns={columns}
      data={props.rows}
      getRowKey={(row) => row.target.id}
      className='overflow-x-auto'
    />
  )
}
