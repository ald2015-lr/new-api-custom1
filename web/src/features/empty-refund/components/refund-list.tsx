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
import { useQuery } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTablePage,
  useDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Skeleton } from '@/components/ui/skeleton'

import type { RefundPage } from '../types'

type RefundListProps<T, P extends RefundPage<T>> = {
  queryKey: readonly unknown[]
  load: (page: number, pageSize: number) => Promise<P>
  pageSize: number
  /** Memoized: a new list mounts every cell again. */
  columns: StaticDataTableColumn<T>[]
  getRowId?: (row: T) => string
  /** Above the table, when it has rows. */
  summary?: (page: P) => ReactNode
  emptyTitle?: string
}

const NO_ROWS: never[] = []

/**
 * A table of refunds, or of their requests, paged by the server. Give it
 * another `key` to list something else from its first page.
 */
export function RefundList<T, P extends RefundPage<T> = RefundPage<T>>(
  props: RefundListProps<T, P>
) {
  const { t } = useTranslation()
  const [pagination, setPagination] = useState({
    pageIndex: 0,
    pageSize: props.pageSize,
  })
  const query = useQuery({
    queryKey: [...props.queryKey, pagination],
    queryFn: () => props.load(pagination.pageIndex + 1, pagination.pageSize),
    placeholderData: (previous) => previous,
    // The list shows its failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const columns = useMemo(
    () =>
      props.columns.map((column): ColumnDef<T, unknown> => ({
        id: column.id,
        header: () => column.header,
        cell: ({ row }) => column.cell?.(row.original, row.index),
        meta: {
          label: typeof column.header === 'string' ? column.header : undefined,
          mobileTitle: column.id === 'time',
          mobileBadge: column.id === 'amount',
        },
      })),
    [props.columns]
  )
  const { table } = useDataTable({
    data: query.data?.items ?? NO_ROWS,
    columns,
    getRowId: props.getRowId,
    totalCount: query.data?.total ?? 0,
    manualFiltering: true,
    manualPagination: true,
    pagination,
    onPaginationChange: setPagination,
    ensurePageInRange: (pageCount) => {
      if (
        query.isSuccess &&
        !query.isFetching &&
        pagination.pageIndex >= Math.max(1, pageCount)
      ) {
        setPagination((previous) => ({
          ...previous,
          pageIndex: Math.max(0, pageCount - 1),
        }))
      }
    },
  })

  if (query.isLoading) return <Skeleton className='h-32 w-full' />
  if (query.isError) {
    return (
      <ErrorState
        title={t('Failed to load refunds')}
        description={query.error.message}
        onRetry={() => void query.refetch()}
        className='min-h-32'
      />
    )
  }

  if (!query.data?.items.length && !query.data?.total) {
    return (
      <EmptyState
        title={props.emptyTitle ?? t('No refunds yet')}
        className='min-h-32'
      />
    )
  }

  return (
    <div aria-busy={query.isFetching}>
      {props.summary && <div className='mb-3'>{props.summary(query.data)}</div>}
      <DataTablePage
        table={table}
        columns={columns}
        isFetching={query.isFetching}
        toolbarProps={null}
        fixedHeight={false}
        paginationInFooter={false}
        compactPagination
        getColumnClassName={(id, kind) => {
          const column = props.columns.find((item) => item.id === id)
          if (kind === 'header') return column?.className
          return typeof column?.cellClassName === 'string'
            ? column.cellClassName
            : undefined
        }}
      />
    </div>
  )
}
