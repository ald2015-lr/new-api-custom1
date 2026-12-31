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
import type { OnChangeFn, SortingState } from '@tanstack/react-table'
import { useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DISABLED_ROW_DESKTOP,
  DISABLED_ROW_MOBILE,
  DataTablePage,
  useDataTable,
  useDebouncedColumnFilter,
} from '@/components/data-table'
import { Input } from '@/components/ui/input'
import { useMediaQuery } from '@/hooks'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { getGroups, getUsers, searchUsers } from '../api'
import {
  INVITER_FILTER_ID,
  USER_STATUS,
  getUserStatusOptions,
  getUserRoleOptions,
  isUserDeleted,
} from '../constants'
import { canManageInBatch } from '../lib'
import type { User, UserSortBy } from '../types'
import { DataTableBulkActions } from './data-table-bulk-actions'
import { useUsersColumns } from './users-columns'
import { useUsers } from './users-provider'

const route = getRouteApi('/_authenticated/users/')

const USER_SORTABLE_COLUMNS = new Set<UserSortBy>([
  'id',
  'username',
  'quota',
  'group',
  'created_at',
  'last_login_at',
  'invite_count',
])

function isDisabledUserRow(user: User) {
  return isUserDeleted(user) || user.status === USER_STATUS.DISABLED
}

// The backend reads the inviter ID as an int; stay within a 32-bit one.
const MAX_INVITER_ID = 2147483647

/** The user ID an inviter filter value names, or null when it names none. */
function parseInviterId(value: string): number | null {
  if (!/^\d+$/.test(value)) return null
  const id = Number(value)
  return id >= 1 && id <= MAX_INVITER_ID ? id : null
}

export function UsersTable() {
  const { t } = useTranslation()
  const inviterHintId = useId()
  const columns = useUsersColumns()
  const { refreshTrigger } = useUsers()
  const viewer = useAuthStore((state) => state.auth.user)
  const isMobile = useMediaQuery('(max-width: 640px)')
  const [sorting, setSorting] = useState<SortingState>([])

  const {
    globalFilter,
    onGlobalFilterChange,
    columnFilters,
    onColumnFiltersChange,
    pagination,
    onPaginationChange,
    ensurePageInRange,
  } = useTableUrlState({
    search: route.useSearch(),
    navigate: route.useNavigate(),
    pagination: { defaultPage: 1, defaultPageSize: isMobile ? 10 : 20 },
    globalFilter: { enabled: true, key: 'filter' },
    columnFilters: [
      { columnId: 'status', searchKey: 'status', type: 'array' },
      { columnId: 'role', searchKey: 'role', type: 'array' },
      { columnId: 'group', searchKey: 'group', type: 'array' },
      { columnId: INVITER_FILTER_ID, searchKey: 'inviter', type: 'string' },
    ],
  })
  const statusFilter =
    (columnFilters.find((filter) => filter.id === 'status')?.value as
      | string[]
      | undefined) ?? []
  const roleFilter =
    (columnFilters.find((filter) => filter.id === 'role')?.value as
      | string[]
      | undefined) ?? []
  const groupFilter =
    (columnFilters.find((filter) => filter.id === 'group')?.value as
      | string[]
      | undefined) ?? []
  const {
    value: inviterValue,
    inputValue: inviterInput,
    setInputValue: setInviterInput,
  } = useDebouncedColumnFilter({
    columnFilters,
    columnId: INVITER_FILTER_ID,
    onColumnFiltersChange,
  })
  // Only a valid user ID filters; anything else lists every user and the
  // field is marked invalid, so it never looks like an active filter.
  const inviterId = parseInviterId(inviterValue)
  const inviterFilter = inviterId === null ? '' : String(inviterId)
  const inviterInputId = parseInviterId(inviterInput)
  const inviterInputInvalid = inviterInput !== '' && inviterInputId === null

  const { data: groupsData } = useQuery({
    queryKey: ['groups'],
    queryFn: async () => requireServerSuccess(await getGroups()),
    staleTime: 5 * 60 * 1000,
  })

  const sortParams = useMemo(() => {
    const activeSort = sorting[0]
    if (
      !activeSort ||
      !USER_SORTABLE_COLUMNS.has(activeSort.id as UserSortBy)
    ) {
      return {}
    }

    return {
      sort_by: activeSort.id as UserSortBy,
      sort_order: activeSort.desc ? 'desc' : 'asc',
    } as const
  }, [sorting])

  const handleSortingChange: OnChangeFn<SortingState> = (updater) => {
    setSorting(updater)
    if (pagination.pageIndex > 0) {
      onPaginationChange({ ...pagination, pageIndex: 0 })
    }
  }

  // Fetch data with React Query
  const { data, isLoading, isFetching } = useQuery({
    queryKey: [
      'users',
      pagination.pageIndex + 1,
      pagination.pageSize,
      globalFilter,
      statusFilter,
      roleFilter,
      groupFilter,
      inviterFilter,
      sortParams,
      refreshTrigger,
    ],
    queryFn: async () => {
      const hasFilter = globalFilter?.trim()
      const hasColumnFilter =
        statusFilter.length > 0 ||
        roleFilter.length > 0 ||
        groupFilter.length > 0 ||
        inviterFilter !== ''
      const params = {
        p: pagination.pageIndex + 1,
        page_size: pagination.pageSize,
        ...sortParams,
      }

      const result =
        hasFilter || hasColumnFilter
          ? await searchUsers({
              ...params,
              keyword: globalFilter,
              status: statusFilter[0] ?? '',
              role: roleFilter[0] ?? '',
              group: groupFilter[0] ?? '',
              inviter_id: inviterFilter,
            })
          : await getUsers(params)

      if (!result.success) {
        throw createServerError(
          result,
          t(hasFilter ? 'Failed to search users' : 'Failed to load users')
        )
      }

      return {
        items: result.data?.items || [],
        total: result.data?.total || 0,
      }
    },
    placeholderData: (previousData) => previousData,
  })

  const users = data?.items || []

  const { table } = useDataTable({
    data: users,
    columns,
    // The selection follows the users, not their places in the list, and
    // leaves out accounts the viewer cannot manage.
    getRowId: (user) => String(user.id),
    enableRowSelection: (row) => canManageInBatch(viewer, row.original),
    columnFilters,
    globalFilter,
    pagination,
    sorting,
    globalFilterFn: (row, _columnId, filterValue) => {
      const searchValue = String(filterValue).toLowerCase()
      const fields = [
        row.getValue('username'),
        row.original.display_name,
        row.original.email,
      ]
      return fields.some((field) =>
        String(field || '')
          .toLowerCase()
          .includes(searchValue)
      )
    },
    onPaginationChange,
    onGlobalFilterChange,
    onColumnFiltersChange,
    onSortingChange: handleSortingChange,
    manualPagination: true,
    manualFiltering: true,
    manualSorting: true,
    totalCount: data?.total || 0,
    ensurePageInRange,
  })

  return (
    <DataTablePage
      table={table}
      columns={columns}
      isLoading={isLoading}
      isFetching={isFetching}
      emptyTitle={t('No Users Found')}
      emptyDescription={t(
        'No users available. Try adjusting your search or filters.'
      )}
      skeletonKeyPrefix='users-skeleton'
      applyHeaderSize
      toolbarProps={{
        searchPlaceholder: t('Filter by username, name or email...'),
        searchDebounceMs: 500,
        additionalSearch: (
          <div className='relative w-full sm:w-40'>
            <Input
              inputMode='numeric'
              placeholder={t('Filter by inviter ID...')}
              aria-label={t('Filter by inviter ID...')}
              aria-invalid={inviterInputInvalid}
              aria-describedby={inviterInputInvalid ? inviterHintId : undefined}
              value={inviterInput}
              // Digits only. Leading zeros stay while typing, so editing the
              // first digit keeps the others; the filter ignores them.
              onChange={(event) =>
                setInviterInput(event.target.value.replaceAll(/\D/g, ''))
              }
              onBlur={() => {
                // Once the field is left, show the ID the filter uses.
                const shownId = String(inviterInputId)
                if (inviterInputId !== null && shownId !== inviterInput) {
                  setInviterInput(shownId)
                }
              }}
            />
            {inviterInputInvalid ? (
              // On wider screens the hint hangs below the field instead of
              // making the toolbar row taller, which would lift the field
              // out of line with the other filters.
              <p
                id={inviterHintId}
                className='text-destructive sm:bg-popover mt-1 text-xs sm:absolute sm:top-full sm:left-0 sm:z-20 sm:rounded-md sm:border sm:px-2 sm:py-1 sm:whitespace-nowrap sm:shadow-md'
              >
                {t('Invalid user ID')}
              </p>
            ) : null}
          </div>
        ),
        filters: [
          {
            columnId: 'status',
            title: t('Status'),
            options: getUserStatusOptions(t),
            singleSelect: true,
          },
          {
            columnId: 'role',
            title: t('Role'),
            options: getUserRoleOptions(t),
            singleSelect: true,
          },
          {
            columnId: 'group',
            title: t('User Group'),
            options: (groupsData?.data ?? []).map((group) => ({
              label: group,
              value: group,
            })),
            singleSelect: true,
            translateOptionLabels: false,
          },
        ],
      }}
      getRowClassName={(row, { isMobile }) => {
        if (!isDisabledUserRow(row.original)) return undefined
        return isMobile ? DISABLED_ROW_MOBILE : DISABLED_ROW_DESKTOP
      }}
      bulkActions={<DataTableBulkActions table={table} />}
    />
  )
}
