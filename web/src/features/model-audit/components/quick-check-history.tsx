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
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import { QUICK_CHECK_SET_LABELS, codeLabel } from '../constants'
import { useQuickCheckHistory } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import { detectedText, quickCheckChip } from '../lib/quick-check'
import type { QuickCheckView } from '../types'

const route = getRouteApi('/_authenticated/model-audit/$section')

/**
 * The quick checks of one site name in a dialog, newest first, paged on
 * the server with the shared table pager; the name and the page live in
 * the URL (qTarget, qPage, qPageSize), and closing clears them.
 */
export function QuickCheckHistory(props: {
  /** The name whose history is open; null keeps the dialog closed. */
  target: { id: number; name: string } | null
  onOpenCheck: (id: number) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const { pagination, onPaginationChange, ensurePageInRange } =
    useTableUrlState({
      search,
      navigate,
      pagination: {
        pageKey: 'qPage',
        pageSizeKey: 'qPageSize',
        defaultPageSize: 20,
      },
      globalFilter: { enabled: false },
    })
  const query = useQuickCheckHistory(
    {
      targetId: props.target?.id,
      page: pagination.pageIndex + 1,
      pageSize: pagination.pageSize,
    },
    props.target != null
  )
  const close = () =>
    void navigate({
      search: (previous) => ({
        ...previous,
        qTarget: undefined,
        qPage: undefined,
        qPageSize: undefined,
      }),
    })

  const columns: ColumnDef<QuickCheckView>[] = [
    {
      id: 'time',
      header: t('Time'),
      cell: ({ row }) =>
        formatTimestampToDate(
          row.original.finished_at || row.original.created_at
        ),
    },
    {
      id: 'path',
      header: t('Path'),
      cell: ({ row }) =>
        row.original.path === 'channel'
          ? row.original.channel_name || `#${row.original.channel_id}`
          : t('Through the site'),
    },
    {
      id: 'result',
      header: t('Result'),
      meta: { mobileTitle: true },
      cell: ({ row }) => {
        const chip = quickCheckChip(t, row.original)
        return (
          <Button
            type='button'
            variant='link'
            size='sm'
            className='h-auto p-0'
            onClick={() => props.onOpenCheck(row.original.id)}
          >
            <StatusBadge
              label={chip.label}
              variant={chip.variant}
              copyable={false}
            />
          </Button>
        )
      },
    },
    {
      id: 'detected',
      header: t('Detected'),
      cell: ({ row }) => detectedText(t, row.original) || '-',
    },
    {
      id: 'set',
      header: t('Check set'),
      cell: ({ row }) =>
        codeLabel(t, QUICK_CHECK_SET_LABELS, row.original.check_set),
    },
    {
      id: 'cost',
      header: t('Cost'),
      cell: ({ row }) => formatUsd(row.original.cost_usd, locale),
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
    <Dialog
      open={props.target != null}
      onOpenChange={(open) => {
        if (!open) close()
      }}
      title={t('History')}
      description={
        <span className='font-mono'>{props.target?.name ?? ''}</span>
      }
      contentClassName='sm:max-w-4xl'
    >
      {query.isError && !query.data ? (
        <ErrorState onRetry={() => void query.refetch()} />
      ) : (
        <DataTablePage
          table={table}
          columns={columns}
          isLoading={query.isLoading}
          isFetching={query.isFetching}
          emptyTitle={t('No quick check yet')}
          toolbarProps={null}
          fixedHeight={false}
          paginationInFooter={false}
          skeletonKeyPrefix='fp-quick-history'
        />
      )}
    </Dialog>
  )
}
