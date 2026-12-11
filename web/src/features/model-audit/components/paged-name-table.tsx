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
import type { ColumnDef, PaginationState } from '@tanstack/react-table'
import { type ReactNode, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTablePagination,
  StaticDataTable,
  type StaticDataTableColumn,
  useDataTable,
} from '@/components/data-table'
import { Input } from '@/components/ui/input'

/** Rows per page; the pager also offers 10 to 100. */
const PAGE_SIZE = 20
/** The smallest page size the pager offers: below it no pager is shown. */
const SMALLEST_PAGE = 10

type PagedNameTableProps<TRow> = {
  rows: TRow[]
  columns: StaticDataTableColumn<TRow>[]
  getRowKey: (row: TRow) => number
  /** The text the search matches, case-insensitively. */
  searchText: (row: TRow) => string
  emptyContent?: ReactNode
}

/**
 * Site names a page at a time, with a name search once there are more than
 * fit on one page: a site with thousands of names would otherwise render
 * every row at once and stall the page (spec 7.3).
 */
export function PagedNameTable<TRow>(props: PagedNameTableProps<TRow>) {
  const { t } = useTranslation()
  const [query, setQuery] = useState('')
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: PAGE_SIZE,
  })
  const needle = query.trim().toLowerCase()
  const searchText = props.searchText
  const rows = useMemo(
    () =>
      needle === ''
        ? props.rows
        : props.rows.filter((row) =>
            searchText(row).toLowerCase().includes(needle)
          ),
    [props.rows, needle, searchText]
  )
  const noColumns = useMemo<ColumnDef<TRow, unknown>[]>(() => [], [])
  const { table } = useDataTable({
    data: rows,
    columns: noColumns,
    pagination,
    onPaginationChange: setPagination,
    // A refetch keeps the page; a page past the end moves to the last one.
    autoResetPageIndex: false,
    ensurePageInRange: (pageCount) => {
      const last = Math.max(0, pageCount - 1)
      if (pagination.pageIndex <= last) return false
      setPagination((previous) => ({ ...previous, pageIndex: last }))
      return true
    },
    withSortedRowModel: false,
    withFacetedRowModel: false,
    withFilteredRowModel: false,
  })
  const pageRows = table.getRowModel().rows.map((row) => row.original)

  return (
    <div className='space-y-3'>
      {props.rows.length > PAGE_SIZE && (
        <Input
          type='search'
          value={query}
          onChange={(event) => {
            setQuery(event.target.value)
            setPagination((previous) => ({ ...previous, pageIndex: 0 }))
          }}
          placeholder={t('Search names or models')}
          aria-label={t('Search names or models')}
          className='max-w-xs'
        />
      )}
      <StaticDataTable
        columns={props.columns}
        data={pageRows}
        getRowKey={props.getRowKey}
        emptyContent={
          needle === '' ? props.emptyContent : t('No matching names')
        }
        className='overflow-x-auto'
      />
      {rows.length > SMALLEST_PAGE && <DataTablePagination table={table} />}
    </div>
  )
}
