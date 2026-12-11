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
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import {
  FAILURE_CLASSES,
  FC_NOTES,
  INVALID_REASONS,
  L1_OUTCOMES,
  LAYER_REASONS,
  LAYER_SKIPS,
  PURITY_FLAGS,
  type CodeTable,
  codeLabel,
} from '../constants'
import { formatPValue } from '../lib/format'
import type { AuditRecord, Run } from '../types'
import { ChannelRunsTable } from './channel-runs-table'

type LayerRow = {
  layer: string
  mode: string
  outcome: string
  p: number | null
  detail: string
}

/** The layer rows of an audit record, each with what it measured. */
function layerRows(
  t: TFunction,
  audit: AuditRecord,
  locale: string | undefined
): LayerRow[] {
  const n = (value: number | undefined) => formatNumber(value ?? 0, locale)
  const reason = (code: string | undefined) =>
    code ? codeLabel(t, LAYER_REASONS, code) : ''
  const rows: LayerRow[] = []
  if (audit.l1) {
    const result = audit.l1.result
    rows.push({
      layer: 'L1',
      mode: audit.l1.mode,
      outcome: codeLabel(t, L1_OUTCOMES, result.outcome),
      p: null,
      detail: [
        `Δ ${n(result.delta)}`,
        `${t('Compared')}: ${n(result.compared)}`,
        `${t('Invalid')}: ${n(result.invalid)}`,
        `${t('Compatible tokenizers')}: ${(result.compatible ?? []).join(', ') || '-'}`,
      ].join(' · '),
    })
  }
  if (audit.kbf) {
    const result = audit.kbf.result
    rows.push({
      layer: 'KBF',
      mode: '',
      outcome: reason(result.reason),
      p: result.p,
      detail: [
        `N ${n(result.n)}`,
        `K ${n(result.k)}`,
        `${t('Invalid')}: ${n(result.invalid)}`,
        `${t('Invalid rate')}: ${formatPValue(result.invalid_rate, locale)}`,
      ].join(' · '),
    })
  }
  if (audit.fc) {
    const result = audit.fc.result
    const notes = Object.entries(result.notes ?? {}).map(
      ([question, note]) => `${question}: ${codeLabel(t, FC_NOTES, note)}`
    )
    rows.push({
      layer: 'FC',
      mode: '',
      outcome: reason(result.reason),
      p: result.p,
      detail: [
        `${t('Questions')}: ${n(result.questions)}`,
        `${t('Untested')}: ${(result.untested ?? []).join(', ') || '-'}`,
        ...notes,
      ].join(' · '),
    })
  }
  if (audit.lineup) {
    const result = audit.lineup.result
    rows.push({
      layer: 'LINEUP',
      mode: audit.lineup.evidence,
      outcome: reason(result.reason),
      p: result.p,
      detail: `K ${n(result.k)} · ${t('Invalid')}: ${n(result.invalid)}`,
    })
  }
  if (audit.l0) {
    rows.push({
      layer: 'L0',
      mode: audit.l0.mode,
      outcome: audit.l0.verdict,
      p: null,
      detail: audit.l0.reason,
    })
  }
  return rows
}

/** "label: count" pairs of a code → count map. */
function countList(
  t: TFunction,
  table: CodeTable,
  counts: Record<string, number> | undefined,
  locale: string | undefined
) {
  return Object.entries(counts ?? {})
    .map(
      ([code, count]) =>
        `${codeLabel(t, table, code)}: ${formatNumber(count, locale)}`
    )
    .join(', ')
}

/** What an audit run measured, from its audit record. */
export function RunAuditDetail(props: { run: Run }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const run = props.run
  const audit = run.audit

  const columns: StaticDataTableColumn<LayerRow>[] = [
    { id: 'layer', header: t('Layers'), cell: (row) => row.layer },
    { id: 'mode', header: t('Mode'), cell: (row) => row.mode || '-' },
    { id: 'outcome', header: t('Result'), cell: (row) => row.outcome || '-' },
    { id: 'p', header: 'p', cell: (row) => formatPValue(row.p, locale) },
    { id: 'detail', header: t('Details'), cell: (row) => row.detail },
  ]
  const n = (value: number) => formatNumber(value, locale)
  const requests = audit?.requests
  const facts: { label: string; value: string }[] = []
  if (requests) {
    facts.push({
      label: t('Requests'),
      value: [
        `${t('Planned')}: ${n(requests.planned)}`,
        `${t('Sent')}: ${n(requests.sent)}`,
        `${t('Answered')}: ${n(requests.answered)}`,
        `${t('Invalid')}: ${n(requests.invalid)}`,
        `${t('Failed')}: ${n(requests.failed)}`,
      ].join(' · '),
    })
    facts.push({
      label: t('Failure classes'),
      value:
        countList(t, FAILURE_CLASSES, requests.failure_classes, locale) || '-',
    })
    facts.push({
      label: t('Invalid reasons'),
      value:
        countList(t, INVALID_REASONS, requests.invalid_reasons, locale) || '-',
    })
  }
  facts.push({
    label: t('Skipped layers'),
    value:
      Object.entries(audit?.skipped ?? {})
        .map(
          ([layer, code]) =>
            `${layer.toUpperCase()}: ${codeLabel(t, LAYER_SKIPS, code)}`
        )
        .join(', ') || '-',
  })
  facts.push({
    label: t('Notes'),
    value: (audit?.notes ?? []).join(', ') || '-',
  })
  facts.push({
    label: t('Purity flags'),
    value:
      (run.purity_flags ?? [])
        .map((flag) =>
          flag.value == null
            ? codeLabel(t, PURITY_FLAGS, flag.name)
            : `${codeLabel(t, PURITY_FLAGS, flag.name)} (${formatNumber(flag.value, locale)})`
        )
        .join(', ') || '-',
  })
  if (run.mix_estimate) {
    const mix = run.mix_estimate
    const eps =
      mix.eps == null
        ? `${n(mix.eps_min ?? 0)}–${n(mix.eps_max ?? 0)}`
        : n(mix.eps)
    facts.push({
      label: t('Mix estimate'),
      value: [`${eps} (${n(mix.lo)}–${n(mix.hi)})`, mix.model]
        .filter(Boolean)
        .join(' · '),
    })
  }
  if (run.attribution) {
    const posterior = Object.entries(run.attribution.posterior ?? {})
      .map(([model, value]) => `${model}: ${formatNumber(value, locale)}`)
      .join(', ')
    facts.push({
      label: t('Attribution'),
      value: [run.attribution.top || '-', posterior]
        .filter(Boolean)
        .join(' · '),
    })
  }
  if (audit?.drift) {
    const kbf = audit.drift.kbf
    const l1 = audit.drift.l1
    const parts = []
    if (kbf) {
      parts.push(
        `KBF p0 ${formatPValue(kbf.p0_registered, locale)} → ${formatPValue(kbf.p0_remeasured, locale)} (K ${n(kbf.k)}, N ${n(kbf.n)})`
      )
    }
    if (l1) {
      parts.push(
        `L1 ${n(l1.valid)}/${n(l1.planned)}: ${(l1.changed ?? []).join(', ') || '-'}`
      )
    }
    facts.push({ label: t('Drift check'), value: parts.join(' · ') || '-' })
  }
  if (run.kind === 'channel' && run.channel_id) {
    facts.unshift({
      label: t('Channel'),
      value: `${run.channel_name ?? ''} #${run.channel_id}`,
    })
  }

  return (
    <div className='space-y-4'>
      {audit && (
        <StaticDataTable
          columns={columns}
          data={layerRows(t, audit, locale)}
          getRowKey={(row) => row.layer}
          className='overflow-x-auto'
        />
      )}
      <dl className='grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]'>
        {facts.map((fact) => (
          <div key={fact.label} className='contents'>
            <dt className='text-muted-foreground'>{fact.label}</dt>
            <dd className='break-words'>{fact.value}</dd>
          </div>
        ))}
      </dl>
      {(run.kind === 'e2e' || run.kind === 'confirm') && (
        <section className='space-y-2'>
          <h3 className='text-sm font-semibold'>{t('Channel runs')}</h3>
          <ChannelRunsTable
            runs={run.channel_runs ?? []}
            emptyText={t('No channel check yet')}
          />
        </section>
      )}
    </div>
  )
}
