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
import { useId, useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  DataTableRowActionMenu,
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
  QUICK_CHECK_STRENGTHS,
  STATE_REASONS,
  codeLabel,
  codeVariant,
} from '../constants'
import { quickCheckChip } from '../lib/quick-check'
import { type StatusRow, isLegacyTarget } from '../lib/status-rows'
import type { AuditTarget } from '../types'
import { PagedNameTable } from './paged-name-table'

export type TargetRowAction =
  | 'audit'
  | 'channels'
  | 'edit'
  | 'toggle'
  | 'convert'
  | 'delete'
  | 'prepare'
  | 'quick_check'

type SiteNamesTableProps = {
  rows: StatusRow[]
  onAction: (action: TargetRowAction, target: AuditTarget) => void
}

/** A badge whose explanation is reachable by keyboard. */
function ExplainedBadge(props: { label: string; explanation: string }) {
  const descriptionId = useId()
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
          {props.label}
        </TooltipTrigger>
        <TooltipContent>{props.explanation}</TooltipContent>
      </Tooltip>
      <span id={descriptionId} className='sr-only'>
        {props.explanation}
      </span>
    </>
  )
}

/**
 * The skip code; a low bank waiting for its batches to activate says so.
 * The list read computes the anchoring wait (no request per row).
 */
function SkipCell(props: { target: AuditTarget }) {
  const { t } = useTranslation()
  const skip = props.target.skip ?? ''
  if (!skip) return <span className='text-muted-foreground'>-</span>
  if (skip === 'bank_low' && props.target.bank_waiting_anchor) {
    return <span>{t('Waiting for log anchoring (up to a day)')}</span>
  }
  return <span>{codeLabel(t, AUDIT_GATES, skip)}</span>
}

/** The newest site-path quick check: its chip opens the reading. */
function QuickCheckCell(props: { target: AuditTarget; onOpen: () => void }) {
  const { t } = useTranslation()
  const check = props.target.latest_quick_check
  if (!check) return <span className='text-muted-foreground'>-</span>
  const chip = quickCheckChip(t, check)
  const strength = Object.hasOwn(QUICK_CHECK_STRENGTHS, check.strength)
    ? codeLabel(t, QUICK_CHECK_STRENGTHS, check.strength)
    : ''
  return (
    <div className='flex flex-col items-start gap-0.5'>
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
      {strength && (
        <span className='text-muted-foreground text-xs'>{strength}</span>
      )}
    </div>
  )
}

/** One row per audit target with its state, bank and skip. */
export function SiteNamesTable(props: SiteNamesTableProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const onAction = props.onAction

  const columns = useMemo<StaticDataTableColumn<StatusRow>[]>(
    () => [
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
        cell: (row) =>
          row.target.relay ? (
            <ExplainedBadge
              label={t('Reference only')}
              explanation={t(
                'This name goes through relays that add their own prompts. Its result compares the relay with the official model; users see facts only.'
              )}
            />
          ) : null,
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
        id: 'quick',
        header: t('Quick check'),
        cell: (row) => (
          <QuickCheckCell
            target={row.target}
            onOpen={() => onAction('quick_check', row.target)}
          />
        ),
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
        cell: (row) => {
          if (!row.target.enabled && row.target.pending_enable) {
            return (
              <ExplainedBadge
                label={t('Waiting for baseline')}
                explanation={t(
                  'This name was saved before its baseline was ready, so it is off for now. When the baseline is ready, click "Enable all" on the overview.'
                )}
              />
            )
          }
          return (
            <StatusBadge
              label={row.target.enabled ? t('Enabled') : t('Disabled')}
              variant={row.target.enabled ? 'success' : 'neutral'}
              copyable={false}
            />
          )
        },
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
            <DropdownMenuItem onClick={() => onAction('audit', row.target)}>
              {t('Audit now')}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => onAction('channels', row.target)}>
              {t('Check channels')}
            </DropdownMenuItem>
            {row.target.pending_enable && (
              <DropdownMenuItem onClick={() => onAction('prepare', row.target)}>
                {t('Prepare baseline')}
              </DropdownMenuItem>
            )}
            <DropdownMenuItem onClick={() => onAction('edit', row.target)}>
              {t('Edit')}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => onAction('toggle', row.target)}>
              {row.target.enabled ? t('Disable') : t('Enable')}
            </DropdownMenuItem>
            {isLegacyTarget(row.target) && (
              <DropdownMenuItem onClick={() => onAction('convert', row.target)}>
                {t('Switch to per-name keying')}
              </DropdownMenuItem>
            )}
            <DropdownMenuItem
              className='text-destructive focus:text-destructive'
              onClick={() => onAction('delete', row.target)}
            >
              {t('Delete site name')}
            </DropdownMenuItem>
          </DataTableRowActionMenu>
        ),
      },
    ],
    [t, locale, onAction]
  )

  return (
    <PagedNameTable
      columns={columns}
      rows={props.rows}
      getRowKey={(row) => row.target.id}
      searchText={siteNameSearchText}
    />
  )
}

/** A site name row matches by its name or the model whose baseline it uses. */
function siteNameSearchText(row: StatusRow) {
  return `${row.target.public_name} ${row.baselineKey}`
}
