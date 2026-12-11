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
import { useTableUrlState } from '@/hooks/use-table-url-state'
import { formatTimestampToDate } from '@/lib/format'

import { INCIDENT_EVENTS, codeLabel } from '../constants'
import { useIncidents } from '../hooks/use-model-audit'
import type { Incident } from '../types'
import { IncidentDialog } from './incident-dialog'

const route = getRouteApi('/_authenticated/model-audit/$section')

/** Audit incidents, newest first. */
export function IncidentsTable() {
  const { t } = useTranslation()
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const [openId, setOpenId] = useState<number | null>(null)
  const { pagination, onPaginationChange, ensurePageInRange } =
    useTableUrlState({
      search,
      navigate,
      pagination: {
        pageKey: 'iPage',
        pageSizeKey: 'iPageSize',
        defaultPageSize: 20,
      },
      globalFilter: { enabled: false },
    })
  const query = useIncidents(pagination.pageIndex + 1, pagination.pageSize)

  const columns: ColumnDef<Incident>[] = [
    {
      id: 'id',
      header: 'ID',
      cell: ({ row }) => <TableId value={row.original.id} />,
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
      id: 'event',
      header: t('Incident event'),
      cell: ({ row }) => {
        const last = row.original.actions?.at(-1)
        return last ? codeLabel(t, INCIDENT_EVENTS, last.kind) : '-'
      },
    },
    {
      id: 'opened',
      header: t('Opened'),
      cell: ({ row }) => formatTimestampToDate(row.original.opened_at),
    },
    {
      id: 'resolved',
      header: t('Resolved'),
      cell: ({ row }) =>
        row.original.resolved_at ? (
          formatTimestampToDate(row.original.resolved_at)
        ) : (
          <StatusBadge
            label={t('Unresolved')}
            variant='warning'
            copyable={false}
          />
        ),
    },
    {
      id: 'actions',
      header: () => <span className='sr-only'>{t('Actions')}</span>,
      cell: ({ row }) => (
        <Button
          size='sm'
          variant='ghost'
          aria-label={t('Incident {{id}}', { id: row.original.id })}
          onClick={() => setOpenId(row.original.id)}
        >
          {t('Details')}
        </Button>
      ),
    },
  ]

  const { table } = useDataTable({
    data: query.data?.items ?? [],
    columns,
    totalCount: query.data?.total ?? 0,
    pagination,
    onPaginationChange,
    manualPagination: true,
    withSortedRowModel: false,
    ensurePageInRange,
    isPlaceholderData: query.isPlaceholderData,
  })

  return (
    <section className='space-y-3'>
      <h2 className='text-base font-semibold'>{t('Audit incidents')}</h2>
      {query.isError && !query.data ? (
        <ErrorState onRetry={() => void query.refetch()} />
      ) : (
        <DataTablePage
          table={table}
          columns={columns}
          isLoading={query.isLoading}
          isFetching={query.isFetching}
          emptyTitle={t('No incident')}
          toolbarProps={null}
          fixedHeight={false}
          paginationInFooter={false}
          skeletonKeyPrefix='fp-incidents'
        />
      )}
      <IncidentDialog
        incidentId={openId}
        onOpenChange={(open) => {
          if (!open) setOpenId(null)
        }}
      />
    </section>
  )
}
