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
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { Button } from '@/components/ui/button'
import { formatTimestampToDate } from '@/lib/format'

import {
  REGISTRATION_STEPS,
  RUN_STATUSES,
  codeLabel,
  codeVariant,
} from '../constants'
import { useRegistrations } from '../hooks/use-model-audit'
import type { Run } from '../types'

/**
 * The newest registrations, so a long one can be followed (and a failed one
 * resumed from its detail) after its dialog was closed.
 */
export function RegistrationsList(props: { onOpenRun: (id: number) => void }) {
  const { t } = useTranslation()
  const query = useRegistrations()

  const columns: StaticDataTableColumn<Run>[] = [
    { id: 'id', header: t('ID'), cell: (run) => <TableId value={run.id} /> },
    {
      id: 'model',
      header: t('Model key'),
      cell: (run) => <span className='font-mono'>{run.model_key}</span>,
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (run) => (
        <StatusBadge
          label={codeLabel(t, RUN_STATUSES, run.status)}
          variant={codeVariant(RUN_STATUSES, run.status)}
          copyable={false}
        />
      ),
    },
    {
      id: 'step',
      header: t('Current step'),
      cell: (run) =>
        run.progress?.current
          ? codeLabel(t, REGISTRATION_STEPS, run.progress.current)
          : '-',
    },
    {
      id: 'started',
      header: t('Started'),
      cell: (run) => formatTimestampToDate(run.started_at || run.created_at),
    },
    {
      id: 'open',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (run) => (
        <Button
          size='sm'
          variant='ghost'
          aria-label={t('Run detail {{id}}', { id: run.id })}
          onClick={() => props.onOpenRun(run.id)}
        >
          {t('Run detail')}
        </Button>
      ),
    },
  ]

  let content = <LoadingState size='sm' />
  if (query.isError) {
    content = <ErrorState onRetry={() => void query.refetch()} />
  } else if (query.data) {
    content = (
      <StaticDataTable
        columns={columns}
        data={query.data.items ?? []}
        getRowKey={(run) => run.id}
        emptyContent={t('No registration yet')}
        className='overflow-x-auto'
      />
    )
  }

  return (
    <section className='space-y-3'>
      <h2 className='text-base font-semibold'>{t('Baseline registrations')}</h2>
      {content}
    </section>
  )
}
