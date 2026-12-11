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
import { getRouteApi } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { StatusBadge } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import {
  RUN_KINDS,
  RUN_REASONS,
  RUN_RESULTS,
  RUN_STATUSES,
  RUN_TRIGGERS,
  codeLabel,
  codeVariant,
} from '../constants'
import { useRuns, useTargets } from '../hooks/use-model-audit'
import { formatPValue } from '../lib/format'
import type { Run } from '../types'
import { RunDetailDialog } from './run-detail-dialog'

const route = getRouteApi('/_authenticated/model-audit/$section')

/** Every run, newest first, filtered by kind and site name. */
export function RunsSection() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const [detailId, setDetailId] = useState<number | null>(null)
  const targetsQuery = useTargets()
  const { pagination, onPaginationChange, ensurePageInRange } =
    useTableUrlState({
      search,
      navigate,
      pagination: {
        pageKey: 'rPage',
        pageSizeKey: 'rPageSize',
        defaultPageSize: 20,
      },
      globalFilter: { enabled: false },
    })
  const kind = search.rKind ?? ''
  const modelKey = search.rModel ?? ''
  const runsQuery = useRuns({
    kind,
    modelKey,
    page: pagination.pageIndex + 1,
    pageSize: pagination.pageSize,
  })

  const setFilter = (key: 'rKind' | 'rModel', value: string) => {
    void navigate({
      search: (previous) => ({
        ...previous,
        [key]: value || undefined,
        rPage: undefined,
      }),
    })
  }

  const columns: ColumnDef<Run>[] = [
    {
      id: 'id',
      header: t('ID'),
      cell: ({ row }) => <TableId value={row.original.id} />,
    },
    {
      id: 'kind',
      header: t('Kind'),
      cell: ({ row }) => codeLabel(t, RUN_KINDS, row.original.kind),
    },
    {
      id: 'trigger',
      header: t('Trigger'),
      cell: ({ row }) =>
        row.original.trigger_kind
          ? codeLabel(t, RUN_TRIGGERS, row.original.trigger_kind)
          : '-',
    },
    {
      id: 'model',
      header: t('Site name'),
      meta: { mobileTitle: true },
      cell: ({ row }) => (
        <span className='font-mono'>{row.original.model_key}</span>
      ),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: ({ row }) => (
        <StatusBadge
          label={codeLabel(t, RUN_STATUSES, row.original.status)}
          variant={codeVariant(RUN_STATUSES, row.original.status)}
          copyable={false}
        />
      ),
    },
    {
      id: 'result',
      header: t('Result'),
      cell: ({ row }) =>
        row.original.result ? (
          <StatusBadge
            label={codeLabel(t, RUN_RESULTS, row.original.result)}
            variant={codeVariant(RUN_RESULTS, row.original.result)}
            copyable={false}
          />
        ) : (
          '-'
        ),
    },
    {
      id: 'decision',
      header: t('Decision'),
      cell: ({ row }) =>
        row.original.decision_reason
          ? codeLabel(t, RUN_REASONS, row.original.decision_reason)
          : '-',
    },
    {
      id: 'p',
      header: 'p_audit',
      cell: ({ row }) =>
        row.original.result ? formatPValue(row.original.p_audit, locale) : '-',
    },
    {
      id: 'started',
      header: t('Started'),
      cell: ({ row }) => formatTimestampToDate(row.original.started_at),
    },
    {
      id: 'finished',
      header: t('Finished'),
      cell: ({ row }) => formatTimestampToDate(row.original.finished_at),
    },
    {
      id: 'actions',
      header: () => <span className='sr-only'>{t('Actions')}</span>,
      cell: ({ row }) => (
        <Button
          size='sm'
          variant='ghost'
          aria-label={t('Run detail {{id}}', { id: row.original.id })}
          onClick={() => setDetailId(row.original.id)}
        >
          {t('Run detail')}
        </Button>
      ),
    },
  ]

  const { table } = useDataTable({
    data: runsQuery.data?.items ?? [],
    columns,
    totalCount: runsQuery.data?.total ?? 0,
    pagination,
    onPaginationChange,
    manualPagination: true,
    manualFiltering: true,
    withSortedRowModel: false,
    ensurePageInRange,
    isPlaceholderData: runsQuery.isPlaceholderData,
  })

  const toolbar = (
    <div className='flex flex-wrap items-end gap-3'>
      <div className='grid gap-1'>
        <Label htmlFor='fp-runs-kind'>{t('Kind')}</Label>
        <NativeSelect
          id='fp-runs-kind'
          value={kind}
          onChange={(event) => setFilter('rKind', event.target.value)}
        >
          <NativeSelectOption value=''>{t('All')}</NativeSelectOption>
          {Object.keys(RUN_KINDS).map((code) => (
            <NativeSelectOption key={code} value={code}>
              {codeLabel(t, RUN_KINDS, code)}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      <div className='grid gap-1'>
        <Label htmlFor='fp-runs-model'>{t('Site name')}</Label>
        <NativeSelect
          id='fp-runs-model'
          value={modelKey}
          onChange={(event) => setFilter('rModel', event.target.value)}
        >
          <NativeSelectOption value=''>{t('All')}</NativeSelectOption>
          {(targetsQuery.data ?? []).map((target) => (
            <NativeSelectOption key={target.id} value={target.model_key}>
              {target.public_name}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      <p className='text-muted-foreground text-xs'>
        {t('Times are in your local time zone.')}
      </p>
    </div>
  )

  return (
    <>
      {runsQuery.isError && !runsQuery.data ? (
        <ErrorState onRetry={() => void runsQuery.refetch()} />
      ) : (
        <DataTablePage
          table={table}
          columns={columns}
          isLoading={runsQuery.isLoading}
          isFetching={runsQuery.isFetching}
          emptyTitle={t('No run yet')}
          toolbar={toolbar}
          fixedHeight={false}
          paginationInFooter={false}
          skeletonKeyPrefix='fp-runs'
        />
      )}
      <RunDetailDialog
        runId={detailId}
        onOpenChange={(open) => {
          if (!open) setDetailId(null)
        }}
      />
    </>
  )
}
