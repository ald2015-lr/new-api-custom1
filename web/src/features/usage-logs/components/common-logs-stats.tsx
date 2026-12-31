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
import { useInfiniteQuery } from '@tanstack/react-query'
import { getRouteApi } from '@tanstack/react-router'
import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'

import { Skeleton } from '@/components/ui/skeleton'
import { formatLogQuota, formatTimestampToDate } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'
import { cn } from '@/lib/utils'

import { getLogStats, getUserLogStats } from '../api'
import { DEFAULT_LOG_STATS } from '../constants'
import { buildApiParams } from '../lib/utils'
import type { GetLogStatsParams, GetLogStatsResponse } from '../types'
import { useLogsViewScope, useUsageLogsContext } from './usage-logs-provider'

const route = getRouteApi('/_authenticated/usage-logs/$section')

type LogStatsPart = NonNullable<GetLogStatsResponse['data']>

/** After this many requests of a few seconds the sum stays incomplete. */
const MAX_PARTS = 5

function StatBadge(props: {
  label: string
  value: string | number
  /** What to know about the value, e.g. that it is not complete. */
  note?: string
  accent: string
}) {
  return (
    <span className='border-border/60 bg-muted/25 inline-flex h-7 items-center gap-2 rounded-md border px-2.5 text-xs shadow-xs'>
      <span className={cn('h-3.5 w-0.5 rounded-full', props.accent)} />
      <span className='text-muted-foreground'>{props.label}</span>
      <span className='text-foreground/85 font-mono font-semibold tabular-nums'>
        {props.value}
      </span>
      {props.note && (
        <span className='text-muted-foreground'>{props.note}</span>
      )}
    </span>
  )
}

/** The totals of the logs that are searched, for those who may see them. */
export function CommonLogsStats() {
  const { t } = useTranslation()
  const {
    isAdminView: isAdmin,
    hideRechargeTypes,
    canSeeUserIps,
    canSeeTotals,
  } = useLogsViewScope()
  // The page shown does not matter.
  const { page: _page, pageSize: _size, ...filters } = route.useSearch()
  const { sensitiveVisible } = useUsageLogsContext()

  const query = useInfiniteQuery({
    queryKey: [
      'usage-logs-stats',
      isAdmin,
      hideRechargeTypes,
      canSeeUserIps,
      filters,
    ],
    initialPageParam: '',
    queryFn: async ({ pageParam, signal }): Promise<LogStatsPart> => {
      const params: GetLogStatsParams = {
        ...buildApiParams({
          page: 1,
          pageSize: 1,
          searchParams: filters,
          isAdmin,
          hideRechargeTypes,
          canSeeUserIps,
        }),
        fast: 1,
        cursor: pageParam,
      }
      const result = requireServerSuccess(
        isAdmin
          ? await getLogStats(params, signal)
          : await getUserLogStats(params, signal)
      )
      return result.data || DEFAULT_LOG_STATS
    },
    getNextPageParam: (last: LogStatsPart) => last.next || undefined,
    enabled: canSeeTotals,
    placeholderData: (previousData) => previousData,
  })
  const answers = query.data?.pages ?? []
  // An older server beside the new ones knows no parts: it answers with the
  // whole sum, also when it is asked for the rest.
  const last = answers.at(-1)
  const parts = last && last.next === undefined ? [last] : answers
  // The logs are added up from the newest back, a few seconds per request. The
  // list never waits for that, and it does not go on forever.
  const goesOn =
    query.hasNextPage &&
    !query.isPlaceholderData &&
    !query.isError &&
    parts.length < MAX_PARTS
  const { isFetching, fetchNextPage } = query
  useEffect(() => {
    if (goesOn && !isFetching) void fetchNextPage()
  }, [goesOn, isFetching, fetchNextPage])

  const quota = parts.reduce((sum, part) => sum + part.quota, 0)
  const searchedTo = query.hasNextPage ? last?.searched_to : undefined
  let quotaLabel = sensitiveVisible ? formatLogQuota(quota) : '••••'
  let quotaNote: string | undefined
  if (searchedTo) {
    if (sensitiveVisible) {
      const nothingYet = goesOn && quota === 0
      quotaLabel = nothingYet ? '—' : t('{{total}}+', { total: quotaLabel })
    }
    quotaNote = goesOn
      ? t('Adding up…')
      : t('since {{time}}', { time: formatTimestampToDate(searchedTo) })
  }

  if (!canSeeTotals) return null
  if (query.isLoading) {
    return (
      <div className='flex items-center gap-2'>
        <Skeleton className='h-7 w-[150px] rounded-md' />
        <Skeleton className='h-7 w-[100px] rounded-md' />
        <Skeleton className='h-7 w-[120px] rounded-md' />
      </div>
    )
  }

  return (
    <div
      // Those of the search before are not to be taken for the new ones.
      aria-busy={query.isPlaceholderData}
      className={cn(
        'flex flex-wrap items-center gap-2 transition-opacity',
        query.isPlaceholderData && 'opacity-40'
      )}
    >
      <StatBadge
        label={t('Usage')}
        value={quotaLabel}
        note={quotaNote}
        accent='bg-sky-500/70'
      />
      <StatBadge
        label={t('RPM')}
        value={parts[0]?.rpm || 0}
        accent='bg-rose-500/65'
      />
      <StatBadge
        label={t('TPM')}
        value={parts[0]?.tpm || 0}
        accent='bg-slate-400/70'
      />
    </div>
  )
}
