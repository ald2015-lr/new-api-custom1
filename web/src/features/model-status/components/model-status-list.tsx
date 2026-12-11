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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { EyeOff } from 'lucide-react'
import { useEffect, useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTablePage,
  useDataTable,
  type DataTableColumnClassName,
} from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { StatusBadge } from '@/components/status-badge'
import { toIntlLocale } from '@/i18n/languages'
import { getServerErrorStatus } from '@/lib/server-error-message'
import { STATUS_QUERY_KEY, STATUS_STORAGE_KEY } from '@/lib/status-query'

import { getModelStatus } from '../api'
import {
  MODEL_STATUS_QUERY_KEY,
  MODEL_STATUS_REFRESH_MS,
  QUICK_CHECK_FAMILY_LABEL_KEYS,
  QUICK_CHECK_LINE_KEYS,
} from '../constants'
import { modelStatusFacts, modelStatusLabel } from '../lib/facts'
import type { PublicModelSummary } from '../types'

const EMPTY_ITEMS: PublicModelSummary[] = []

// The Details column holds several lines; keep each row's cells aligned.
const alignCellsTop: DataTableColumnClassName = (_columnId, kind) =>
  kind === 'cell' ? 'align-top' : undefined

/**
 * The audited site names the user can call, refreshed every minute. A 403
 * means the page was turned off since the status was read: the cached status
 * is dropped so that the sidebar and the route guard read it again.
 */
export function ModelStatusList() {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: MODEL_STATUS_QUERY_KEY,
    queryFn: getModelStatus,
    staleTime: MODEL_STATUS_REFRESH_MS,
    refetchInterval: (current) =>
      current.state.status === 'error' ? false : MODEL_STATUS_REFRESH_MS,
    // The page shows every failure itself, in place.
    meta: { errorToast: false, errorPage: false },
  })
  const forbidden = query.isError && getServerErrorStatus(query.error) === 403

  useEffect(() => {
    if (!forbidden) return
    try {
      window.localStorage.removeItem(STATUS_STORAGE_KEY)
    } catch {
      /* Storage may be disabled. */
    }
    void queryClient.invalidateQueries({ queryKey: STATUS_QUERY_KEY })
  }, [forbidden, queryClient])

  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  // Phones get the shared label/value card rows (no mobileTitle/mobileBadge
  // meta): a status label runs to 60 characters and the details are
  // sentences, so each needs a full-width row that wraps instead of a
  // half-width card cell that clips it.
  const columns = useMemo<ColumnDef<PublicModelSummary>[]>(
    () => [
      {
        accessorKey: 'name',
        header: t('Model'),
        cell: ({ row }) => {
          const finding = row.original.quick_check
          const familyKey = finding
            ? QUICK_CHECK_FAMILY_LABEL_KEYS[finding.family]
            : undefined
          return (
            <div className='flex flex-col gap-0.5 whitespace-normal'>
              <span className='font-medium wrap-anywhere'>
                {row.original.name}
              </span>
              {finding && (
                <span className='text-muted-foreground text-xs'>
                  {t(QUICK_CHECK_LINE_KEYS[finding.kind], {
                    day: finding.day,
                    family: familyKey ? t(familyKey) : finding.family,
                    model: finding.model,
                  })}
                </span>
              )}
            </div>
          )
        },
        meta: { label: t('Model') },
      },
      {
        id: 'status',
        header: t('Status'),
        cell: ({ row }) => {
          const label = modelStatusLabel(row.original)
          return (
            <StatusBadge
              variant={label.variant}
              copyable={false}
              className='max-sm:whitespace-normal'
            >
              <span className='min-w-0 leading-normal'>
                {t(label.labelKey)}
              </span>
            </StatusBadge>
          )
        },
        meta: { label: t('Status') },
      },
      {
        accessorKey: 'last_checked_day',
        header: t('Last checked'),
        cell: ({ row }) =>
          row.original.last_checked_day ? (
            <time
              dateTime={row.original.last_checked_day}
              className='tabular-nums'
            >
              {row.original.last_checked_day}
            </time>
          ) : (
            <span className='text-muted-foreground'>
              {t('Not checked yet')}
            </span>
          ),
        meta: { label: t('Last checked') },
      },
      {
        id: 'details',
        header: t('Details'),
        cell: ({ row }) => (
          <ul className='space-y-0.5 whitespace-normal sm:min-w-64'>
            {modelStatusFacts(row.original, locale).map((fact) => (
              <li key={fact.key}>{t(fact.key, fact.params)}</li>
            ))}
          </ul>
        ),
        meta: { label: t('Details') },
      },
    ],
    [locale, t]
  )

  const items = query.data?.items ?? EMPTY_ITEMS
  const { table } = useDataTable({
    data: items,
    columns,
    totalCount: items.length,
    getRowId: (item) => item.name,
    // Rows keep the server's target order.
    enableSorting: false,
    withPaginationRowModel: true,
    columnVisibilityStorageKey: false,
    columnSizingStorageKey: false,
  })

  if (forbidden) {
    return (
      <EmptyState
        icon={EyeOff}
        title={t('The model status page is not available')}
        bordered
      />
    )
  }
  if (query.isError) {
    return (
      <ErrorState
        title={t('Model status could not be loaded')}
        onRetry={() => void query.refetch()}
      />
    )
  }
  if (query.isSuccess && items.length === 0) {
    return <EmptyState title={t('No model is being audited yet')} bordered />
  }
  return (
    <DataTablePage
      table={table}
      columns={columns}
      isLoading={query.isPending}
      fixedHeight={false}
      getColumnClassName={alignCellsTop}
    />
  )
}
