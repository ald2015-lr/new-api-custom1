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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { Skeleton } from '@/components/ui/skeleton'
import { getRefundOverview } from '@/features/empty-refund/api'
import { ALL_REFUNDS_QUERY_KEY } from '@/features/empty-refund/constants'
import type {
  RefundFilter,
  RefundOverview,
  RefundTotals,
} from '@/features/empty-refund/types'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatQuota, formatTimestampToDate } from '@/lib/format'
import { cn } from '@/lib/utils'

import { EmptyRefundList } from './empty-refund-list'
import { EmptyRefundTopUsers } from './empty-refund-top-users'

/**
 * Who got how much back, and the list to look into or take back a refund. What
 * the old refund site paid is never summed up with the refunds of this site:
 * together they look like money that was just taken.
 */
export function EmptyRefundOverview() {
  const { t } = useTranslation()
  const overviewQuery = useQuery({
    queryKey: [...ALL_REFUNDS_QUERY_KEY, 'overview'],
    queryFn: getRefundOverview,
    // The section shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const overview = overviewQuery.data
  const hasImported =
    overview !== undefined && overview.imported.total.refund_count > 0
  // The user picked above fills the search below, so both are kept here.
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState<RefundFilter>({ keyword: '' })
  const [picks, setPicks] = useState(0)

  return (
    <div className='flex flex-col gap-6 border-t pt-6'>
      <div className='flex flex-col gap-3'>
        <h4 className='text-sm font-medium'>{t('Refund overview')}</h4>
        {overviewQuery.isLoading && <Skeleton className='h-20 w-full' />}
        {overviewQuery.isError && (
          <ErrorState
            title={t('Failed to load refunds')}
            description={overviewQuery.error.message}
            onRetry={() => void overviewQuery.refetch()}
            className='min-h-32'
          />
        )}
        {overview && !overviewQuery.isError && (
          <RefundTotalBoxes overview={overview} hasImported={hasImported} />
        )}
      </div>
      {overview && !overviewQuery.isError && (
        <EmptyRefundTopUsers
          overview={overview}
          hasImported={hasImported}
          onPick={(user, picked) => {
            setSearch(user.username || String(user.user_id))
            setFilter(picked)
            setPicks((count) => count + 1)
          }}
        />
      )}
      <EmptyRefundList
        hasImported={hasImported}
        search={search}
        onSearchChange={setSearch}
        // Without its switch, a chosen source could not be changed any more.
        filter={hasImported ? filter : { ...filter, source: undefined }}
        onFilterChange={setFilter}
        picks={picks}
      />
    </div>
  )
}

function RefundTotalBoxes(props: {
  overview: RefundOverview
  hasImported: boolean
}) {
  const { t } = useTranslation()
  const { site, imported } = props.overview
  return (
    <dl
      className={cn(
        'grid gap-3 sm:grid-cols-2',
        props.hasImported && 'lg:grid-cols-3'
      )}
    >
      <RefundTotalBox
        label={t('Refunded by this site today')}
        totals={site.today}
      />
      <RefundTotalBox
        label={t('Refunded by this site in total')}
        totals={site.total}
      />
      {props.hasImported && (
        <RefundTotalBox
          label={t(
            'Refunded by the old refund system (imported records, not paid again)'
          )}
          totals={imported.total}
          note={t('Last refund there: {{time}}', {
            time: formatTimestampToDate(imported.last_at),
          })}
          className='bg-muted/50 border-dashed sm:max-lg:col-span-2'
        />
      )}
    </dl>
  )
}

function RefundTotalBox(props: {
  label: string
  totals: RefundTotals
  note?: string
  className?: string
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return (
    <div className={cn('rounded-lg border px-3 py-2', props.className)}>
      <dt className='text-muted-foreground text-xs'>{props.label}</dt>
      <dd>
        <div className='text-lg font-semibold tabular-nums'>
          {formatQuota(props.totals.quota)}
        </div>
        <div className='text-muted-foreground text-xs'>
          {t('{{users}} users, {{requests}} requests', {
            users: formatNumber(props.totals.user_count, locale),
            requests: formatNumber(props.totals.log_count, locale),
          })}
        </div>
        {props.note && (
          <div className='text-muted-foreground text-xs'>{props.note}</div>
        )}
      </dd>
    </div>
  )
}
