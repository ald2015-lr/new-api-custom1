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
import { ErrorState } from '@/components/error-state'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useTableUrlState } from '@/hooks/use-table-url-state'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import {
  PASSIVE_ACTIONS,
  PASSIVE_DETECTORS,
  PURITY_FLAGS,
  codeLabel,
  detectorLabel,
} from '../constants'
import { useAlarms, useTargets } from '../hooks/use-model-audit'
import { formatPValue } from '../lib/format'
import type { PassiveAlarm } from '../types'

const route = getRouteApi('/_authenticated/model-audit/$section')

/** Passive alarms from live traffic, newest first. */
export function PassiveAlarmsTable() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const targetsQuery = useTargets()
  const { pagination, onPaginationChange, ensurePageInRange } =
    useTableUrlState({
      search,
      navigate,
      pagination: {
        pageKey: 'aPage',
        pageSizeKey: 'aPageSize',
        defaultPageSize: 20,
      },
      globalFilter: { enabled: false },
    })
  const modelKey = search.aModel ?? ''
  const detector = search.aDetector ?? ''
  const query = useAlarms({
    modelKey,
    detector,
    page: pagination.pageIndex + 1,
    pageSize: pagination.pageSize,
  })

  const setFilter = (key: 'aModel' | 'aDetector', value: string) => {
    void navigate({
      search: (previous) => ({
        ...previous,
        [key]: value || undefined,
        aPage: undefined,
      }),
    })
  }

  const columns: ColumnDef<PassiveAlarm>[] = [
    {
      id: 'model',
      header: t('Site name'),
      meta: { mobileTitle: true },
      cell: ({ row }) => (
        <span className='font-mono'>{row.original.model_key}</span>
      ),
    },
    {
      id: 'detector',
      header: t('Detector'),
      cell: ({ row }) => detectorLabel(t, row.original.detector),
    },
    {
      id: 'flag',
      header: t('Flag'),
      cell: ({ row }) =>
        row.original.flag ? codeLabel(t, PURITY_FLAGS, row.original.flag) : '-',
    },
    {
      id: 'action',
      header: t('Alarm action'),
      cell: ({ row }) =>
        row.original.action
          ? codeLabel(t, PASSIVE_ACTIONS, row.original.action)
          : '-',
    },
    {
      id: 'p',
      header: 'p',
      cell: ({ row }) => formatPValue(row.original.p_value, locale),
    },
    {
      id: 'created',
      header: t('Created'),
      cell: ({ row }) => formatTimestampToDate(row.original.created_at),
    },
  ]

  const { table } = useDataTable({
    data: query.data?.items ?? [],
    columns,
    totalCount: query.data?.total ?? 0,
    pagination,
    onPaginationChange,
    manualPagination: true,
    manualFiltering: true,
    withSortedRowModel: false,
    ensurePageInRange,
    isPlaceholderData: query.isPlaceholderData,
  })

  const toolbar = (
    <div className='flex flex-wrap items-end gap-3'>
      <div className='grid gap-1'>
        <Label htmlFor='fp-alarms-model'>{t('Site name')}</Label>
        <NativeSelect
          id='fp-alarms-model'
          value={modelKey}
          onChange={(event) => setFilter('aModel', event.target.value)}
        >
          <NativeSelectOption value=''>{t('All')}</NativeSelectOption>
          {(targetsQuery.data ?? []).map((target) => (
            <NativeSelectOption key={target.id} value={target.model_key}>
              {target.public_name}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      <div className='grid gap-1'>
        <Label htmlFor='fp-alarms-detector'>{t('Detector')}</Label>
        <NativeSelect
          id='fp-alarms-detector'
          value={detector}
          onChange={(event) => setFilter('aDetector', event.target.value)}
        >
          <NativeSelectOption value=''>{t('All')}</NativeSelectOption>
          {Object.keys(PASSIVE_DETECTORS).map((code) => (
            <NativeSelectOption key={code} value={code}>
              {codeLabel(t, PASSIVE_DETECTORS, code)}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
    </div>
  )

  return (
    <section className='space-y-3'>
      <h2 className='text-base font-semibold'>{t('Passive alarms')}</h2>
      {query.isError && !query.data ? (
        <ErrorState onRetry={() => void query.refetch()} />
      ) : (
        <DataTablePage
          table={table}
          columns={columns}
          isLoading={query.isLoading}
          isFetching={query.isFetching}
          emptyTitle={t('No alarm')}
          toolbar={toolbar}
          fixedHeight={false}
          paginationInFooter={false}
          skeletonKeyPrefix='fp-alarms'
        />
      )}
    </section>
  )
}
