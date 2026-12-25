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
import { useState, type Key } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTablePagination,
  StaticDataTable,
  useDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { Skeleton } from '@/components/ui/skeleton'

import type { RefundPage } from '../types'

type RefundListProps<T> = {
  queryKey: readonly unknown[]
  load: (page: number, pageSize: number) => Promise<RefundPage<T>>
  pageSize: number
  columns: StaticDataTableColumn<T>[]
  getRowKey: (row: T, index: number) => Key
}

/**
 * A table of refunds, or of their requests, paged by the server. Give it
 * another `key` to list something else from its first page.
 */
export function RefundList<T>(props: RefundListProps<T>) {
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
  // The table instance only drives the pager.
  const { table } = useDataTable({
    data: [],
    columns: [],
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

  const rows = query.data?.items ?? []
  if (rows.length === 0 && !query.data?.total) {
    return <EmptyState title={t('No refunds yet')} className='min-h-32' />
  }

  return (
    <div className='flex flex-col gap-3' aria-busy={query.isFetching}>
      <StaticDataTable
        columns={props.columns}
        data={rows}
        getRowKey={props.getRowKey}
        tableClassName='min-w-[640px]'
      />
      <DataTablePagination table={table} compact />
    </div>
  )
}
