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
import { getRouteApi } from '@tanstack/react-router'
import type { ColumnDef } from '@tanstack/react-table'
import { useCallback, useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTablePage,
  DataTableRow,
  useDataTable,
} from '@/components/data-table'
import { Button } from '@/components/ui/button'
import {
  getAdminPlans,
  getPublicPlans,
  getSelfSubscriptionFull,
} from '@/features/subscriptions/api'
import { useMediaQuery } from '@/hooks'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import {
  getServerErrorMessage,
  getServerErrorStatus,
  getServerPayloadMessage,
} from '@/lib/server-error-message'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'

import { LOG_TYPE_ALL_VALUE, LOG_TYPE_ENUM } from '../constants'
import { useLogSearch } from '../hooks/use-log-search'
import { shouldShowBillingSource } from '../lib/billing-source'
import { useColumnsByCategory } from '../lib/columns'
import { getLogOther } from '../lib/format'
import type { LogCategory } from '../types'
import { CommonLogsFilterBar } from './common-logs-filter-bar'
import { LogSearchProgress } from './log-search-progress'
import { TaskLogsFilterBar } from './task-logs-filter-bar'
import { UsageLogsMobileList } from './usage-logs-mobile-card'
import { useLogsViewScope, type LogsViewAccess } from './usage-logs-provider'

const route = getRouteApi('/_authenticated/usage-logs/$section')

const logTypeRowTint: Record<number, string> = {
  [LOG_TYPE_ENUM.ERROR]: 'bg-rose-50/40 dark:bg-rose-950/20',
  [LOG_TYPE_ENUM.REFUND]: 'bg-blue-50/30 dark:bg-blue-950/15',
  [LOG_TYPE_ENUM.MODERATION]: 'bg-amber-50/40 dark:bg-amber-950/20',
}

// A no-output upstream failure is tinted apart from ordinary errors.
const emptyFailureRowTint = 'bg-amber-50 dark:bg-amber-950/30'

// Warning tint for logs where a quota conversion saturated (admin-only marker).
// Takes precedence over the per-type tint since it flags a billing anomaly.
const quotaSaturationRowTint = 'bg-amber-50/60 dark:bg-amber-950/25'

function getColumnVisibilityStorageKey(
  logCategory: LogCategory,
  viewAccess: LogsViewAccess
): string {
  return `usage-logs:${logCategory}:${viewAccess}:column-visibility`
}

function deserializeLogTypeFilter(value: unknown): unknown[] {
  let values: unknown[] = []
  if (Array.isArray(value)) {
    values = value
  } else if (value) {
    values = [value]
  }
  return values.filter((item) => String(item) !== LOG_TYPE_ALL_VALUE)
}

interface UsageLogsTableProps {
  logCategory: LogCategory
}

export function UsageLogsTable({ logCategory }: UsageLogsTableProps) {
  const { t } = useTranslation()
  const getColumnClassName = useCallback(
    () => (logCategory === 'common' ? 'py-2' : 'py-3.5'),
    [logCategory]
  )
  const {
    isAdminView: isAdmin,
    isRootView: isRoot,
    viewAccess,
    hideRechargeTypes,
    canSeeUserIps,
  } = useLogsViewScope()
  const isMobile = useMediaQuery('(max-width: 640px)')
  const searchParams = route.useSearch()
  const user = useAuthStore((state) => state.auth.user)
  const userId = user?.id
  // The admin plan list is recharge information (billing:read). Without it,
  // e.g. as a deputy admin, the enabled public plans answer the same question
  // and no request ends in a 403 toast.
  const canReadAdminPlans = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.READ
  )
  const { data: plansShowBillingSource = false } = useQuery({
    queryKey: ['usage-log-billing-source', isAdmin, canReadAdminPlans, userId],
    enabled: logCategory === 'common' && userId != null,
    // Only decides whether the billing column shows; never worth /500.
    meta: { errorPage: false },
    queryFn: async () => {
      if (isAdmin) {
        const plansResult = canReadAdminPlans
          ? await getAdminPlans()
          : await getPublicPlans()
        return shouldShowBillingSource({
          isAdmin,
          plans: plansResult.success ? plansResult.data : undefined,
          subscriptions: undefined,
        })
      }

      const selfResult = await getSelfSubscriptionFull()
      return shouldShowBillingSource({
        isAdmin,
        plans: undefined,
        subscriptions: selfResult.success
          ? selfResult.data?.subscriptions
          : undefined,
      })
    },
  })

  const {
    columnFilters,
    onColumnFiltersChange,
    pagination,
    onPaginationChange,
    ensurePageInRange,
  } = useTableUrlState({
    search: route.useSearch(),
    navigate: route.useNavigate(),
    pagination: { defaultPage: 1, defaultPageSize: isMobile ? 20 : 100 },
    globalFilter: { enabled: false },
    columnFilters: [
      {
        columnId: 'created_at',
        searchKey: 'type',
        type: 'array' as const,
        deserialize: deserializeLogTypeFilter,
      },
      { columnId: 'model_name', searchKey: 'model', type: 'string' as const },
      { columnId: 'token_name', searchKey: 'token', type: 'string' as const },
      { columnId: 'group', searchKey: 'group', type: 'string' as const },
      ...(isAdmin
        ? [
            {
              columnId: 'channel',
              searchKey: 'channel',
              type: 'string' as const,
            },
            {
              columnId: 'username',
              searchKey: 'username',
              type: 'string' as const,
            },
          ]
        : []),
    ],
  })

  const search = useLogSearch({
    logCategory,
    viewAccess,
    hideRechargeTypes,
    canSeeUserIps,
    pageIndex: pagination.pageIndex,
    pageSize: pagination.pageSize,
    searchParams,
  })
  const logs = search.logs
  // The public plan list stays empty until root confirms payment compliance,
  // while plans bound by an admin still bill consume logs; without the admin
  // list, a listed subscription-billed log shows that the system has plans.
  const listsSubscriptionBilling = useMemo(
    () =>
      isAdmin &&
      !canReadAdminPlans &&
      (logs as Array<{ other?: string }>).some(
        (log) => getLogOther(log)?.billing_source === 'subscription'
      ),
    [isAdmin, canReadAdminPlans, logs]
  )
  const showBillingSource = plansShowBillingSource || listsSubscriptionBilling
  const columns = useColumnsByCategory(
    logCategory,
    isAdmin,
    isRoot,
    showBillingSource,
    search.rejectTexts
  )

  const { table } = useDataTable({
    data: logs as Record<string, unknown>[],
    columns: columns as ColumnDef<Record<string, unknown>>[],
    columnFilters,
    columnVisibilityStorageKey: getColumnVisibilityStorageKey(
      logCategory,
      viewAccess
    ),
    pagination,
    enableRowSelection: false,
    onPaginationChange,
    onColumnFiltersChange,
    manualPagination: true,
    manualFiltering: true,
    totalCount: search.total.count,
    totalCountCapped: search.total.capped,
    totalCountPending: search.total.pending,
    hasNextPage: search.hasNextPage,
    isPlaceholderData: search.isProvisional,
    ensurePageInRange,
  })

  const isCommon = logCategory === 'common'

  let emptyTitle = t('No Logs Found')
  let emptyDescription = t(
    'No usage logs available. Logs will appear here once API calls are made.'
  )
  let emptyAction: React.ReactNode
  if (search.error) {
    // A failed load is not an empty log: say so and offer a retry.
    emptyTitle = t('Failed to load logs')
    // What the server said: its message, or the wait a 429 asks for. A network
    // error or a proxy's error page only has the HTTP client's English text.
    const reason =
      getServerErrorStatus(search.error) === 429
        ? getServerErrorMessage(search.error, '')
        : getServerPayloadMessage(search.error)
    emptyDescription =
      reason && reason !== emptyTitle ? reason : t('Please try again later.')
    emptyAction = (
      <Button variant='outline' onClick={search.refetch}>
        {t('Retry')}
      </Button>
    )
  } else if (search.progress) {
    // Neither is a search that was stopped.
    emptyTitle = t('Nothing found yet')
    emptyDescription = t('Only a part of the period was searched.')
  }

  return (
    <DataTablePage
      table={table}
      compactPagination={isMobile && isCommon}
      columns={columns as ColumnDef<Record<string, unknown>>[]}
      isLoading={search.isLoading}
      isFetching={search.isRefreshing}
      emptyTitle={emptyTitle}
      emptyDescription={emptyDescription}
      emptyAction={emptyAction}
      skeletonKeyPrefix='usage-log-skeleton'
      applyHeaderSize
      tableClassName={cn(
        '[&_[data-slot=table]]:text-[13px] [&_[data-slot=table]_td]:text-[13px] [&_[data-slot=table]_td_*]:text-[13px] [&_[data-slot=table]_th]:text-[13px] [&_[data-slot=table]_th_*]:text-[13px]'
      )}
      beforeTable={
        search.progress && (
          <LogSearchProgress
            searchParams={searchParams}
            searchedTo={search.progress.searchedTo}
            searching={search.progress.searching}
            found={logs.length > 0}
            onContinue={search.goOn}
            onStop={search.stop}
          />
        )
      }
      mobile={
        <UsageLogsMobileList
          table={table}
          isLoading={search.isLoading}
          emptyTitle={emptyTitle}
          emptyDescription={emptyDescription}
          emptyAction={emptyAction}
          logCategory={logCategory}
        />
      }
      toolbar={
        isCommon ? (
          <CommonLogsFilterBar table={table} />
        ) : (
          <TaskLogsFilterBar table={table} logCategory={logCategory} />
        )
      }
      renderRow={(row) => {
        const logType = (row.original as Record<string, unknown>).type as
          | number
          | undefined
        let tintClass =
          isCommon && logType != null ? (logTypeRowTint[logType] ?? '') : ''
        if (isCommon) {
          const other = getLogOther(row.original as { other?: string })
          if (other?.empty_failure) {
            tintClass = emptyFailureRowTint
          }
          if (isAdmin && other?.admin_info?.quota_saturation) {
            tintClass = quotaSaturationRowTint
          }
        }

        return (
          <DataTableRow
            key={row.id}
            row={row}
            className={cn('transition-colors', tintClass)}
            getColumnClassName={getColumnClassName}
            cellRenderColumns={table.options.columns}
          />
        )
      }}
    />
  )
}
