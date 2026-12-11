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
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import { startDriftCheck } from '../api'
import {
  BASELINE_STATUSES,
  BATCH_STATUSES,
  REFERENCE_SOURCES,
  codeLabel,
  codeVariant,
} from '../constants'
import {
  modelAuditKeys,
  useAuditMutation,
  useBaselines,
  useBatches,
} from '../hooks/use-model-audit'
import { waitsForAnchoring } from '../lib/status-rows'
import type { Baseline, Reference } from '../types'

/** Batch counts of a baseline per layer and status. */
function BatchCounts(props: { baselineId: number }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useBatches(props.baselineId)
  const batches = query.data?.items ?? []
  if (query.isLoading) return <LoadingState size='sm' inline />
  if (batches.length === 0) return <span>-</span>

  const counts = new Map<string, number>()
  for (const batch of batches) {
    const key = `${batch.layer}|${batch.status}`
    counts.set(key, (counts.get(key) ?? 0) + 1)
  }
  return (
    <div className='flex flex-col text-xs'>
      {[...counts].map(([key, count]) => {
        const [layer, status] = key.split('|')
        return (
          <span key={key}>
            {layer.toUpperCase()} · {codeLabel(t, BATCH_STATUSES, status)}:{' '}
            {formatNumber(count, locale)}
          </span>
        )
      })}
      {waitsForAnchoring(batches) && (
        <span className='text-muted-foreground'>
          {t('Waiting for log anchoring (up to a day)')}
        </span>
      )}
    </div>
  )
}

type BaselinesDialogProps = {
  reference: Reference | null
  onOpenChange: (open: boolean) => void
}

/** The baselines of a reference's model key with their batches. */
export function BaselinesDialog(props: BaselinesDialogProps) {
  const { t } = useTranslation()
  const query = useBaselines(props.reference?.model_key ?? null)
  const [driftOf, setDriftOf] = useState<Baseline | null>(null)
  const drift = useAuditMutation({
    mutationFn: (baseline: Baseline) => startDriftCheck(baseline.id),
    invalidates: [modelAuditKeys.baselines, modelAuditKeys.runs],
    successMessage: 'Drift check queued',
    errorMessage: 'Failed to start the drift check',
  })

  const columns: StaticDataTableColumn<Baseline>[] = [
    { id: 'id', header: t('ID'), cell: (b) => <TableId value={b.id} /> },
    {
      id: 'source',
      header: t('Source'),
      cell: (b) => codeLabel(t, REFERENCE_SOURCES, b.source_type),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (b) => (
        <StatusBadge
          label={codeLabel(t, BASELINE_STATUSES, b.status)}
          variant={codeVariant(BASELINE_STATUSES, b.status)}
          copyable={false}
        />
      ),
    },
    {
      id: 'captured',
      header: t('Captured'),
      cell: (b) => formatTimestampToDate(b.captured_at),
    },
    {
      id: 'method',
      header: t('Method version'),
      cell: (b) => b.method_version,
    },
    {
      id: 'batches',
      header: t('Batches'),
      cell: (b) => <BatchCounts baselineId={b.id} />,
    },
    {
      id: 'drift',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (b) =>
        b.status === 'active' || b.status === 'stale' ? (
          <Button size='sm' variant='ghost' onClick={() => setDriftOf(b)}>
            {t('Check drift now')}
          </Button>
        ) : null,
    },
  ]

  let content = <LoadingState />
  if (query.isError) {
    content = <ErrorState onRetry={() => void query.refetch()} />
  } else if (query.data) {
    content = (
      <StaticDataTable
        columns={columns}
        data={query.data.items ?? []}
        getRowKey={(b) => b.id}
        emptyContent={t('No baseline yet')}
        className='overflow-x-auto'
      />
    )
  }

  return (
    <Dialog
      open={props.reference != null}
      onOpenChange={props.onOpenChange}
      title={t('Baselines')}
      description={props.reference?.model_key}
      contentClassName='sm:max-w-4xl'
    >
      {content}
      <ConfirmDialog
        open={driftOf != null}
        onOpenChange={(open) => {
          if (!open) setDriftOf(null)
        }}
        title={t('Check drift now')}
        desc={t(
          'Check this baseline for drift now? It spends reference budget.'
        )}
        isLoading={drift.isPending}
        handleConfirm={() => {
          if (!driftOf) return
          drift.mutate(driftOf, { onSuccess: () => setDriftOf(null) })
        }}
      />
    </Dialog>
  )
}
