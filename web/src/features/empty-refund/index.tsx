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
import { CalendarCheck, Gauge, Undo2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { IconBadge, type IconBadgeTone } from '@/components/ui/icon-badge'
import { Skeleton } from '@/components/ui/skeleton'
import { formatQuota, formatTimestampToDate } from '@/lib/format'

import { getRefundSummary } from './api'
import { HistoryCard } from './components/history-card'
import { ScanCard } from './components/scan-card'
import { OWN_REFUNDS_QUERY_KEY } from './constants'
import type { RefundSummary } from './types'

/** Users get back the cost of requests that returned no output. */
export function EmptyRefund() {
  const { t } = useTranslation()
  const summaryQuery = useQuery({
    queryKey: [...OWN_REFUNDS_QUERY_KEY, 'summary'],
    queryFn: getRefundSummary,
    // The page shows a first failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const summary = summaryQuery.data
  // Older start times change nothing for the user: no search reaches them.
  const showStartTime =
    summary !== undefined &&
    summary.start_time >
      summaryQuery.dataUpdatedAt / 1000 - summary.max_days * 24 * 60 * 60

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>
        {t('Empty Response Refund')}
      </SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='mx-auto flex w-full max-w-7xl flex-col gap-4 sm:gap-5'>
          {summaryQuery.isError && !summary ? (
            <ErrorState
              title={t('Failed to load refunds')}
              description={summaryQuery.error.message}
              onRetry={() => void summaryQuery.refetch()}
            />
          ) : (
            <>
              <div className='text-muted-foreground flex flex-col gap-1 text-sm'>
                <p>
                  {t(
                    'If a request was charged but the model returned no output, you can get its cost back here. The refund goes straight to your balance.'
                  )}
                </p>
                {summary ? (
                  <p>
                    {t(
                      'Up to {{amount}} per day; the limit resets at 00:00 Beijing time. Older requests are refunded first.',
                      { amount: formatQuota(summary.daily_limit) }
                    )}
                  </p>
                ) : (
                  <Skeleton className='h-5 w-80 max-w-full' />
                )}
                {showStartTime && (
                  <p>
                    {t('Requests before {{time}} cannot be refunded.', {
                      time: formatTimestampToDate(summary.start_time),
                    })}
                  </p>
                )}
              </div>
              <RefundTotalsRow summary={summary} />
              {summary ? (
                <ScanCard maxDays={summary.max_days} />
              ) : (
                <Skeleton className='h-40 w-full' />
              )}
              <HistoryCard />
            </>
          )}
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}

/**
 * The three totals above the search, in the style of the wallet's. On a phone
 * the labels wrap: cut off, two of them would look the same.
 */
function RefundTotalsRow(props: { summary: RefundSummary | undefined }) {
  const { t } = useTranslation()
  const summary = props.summary
  const totals: {
    label: string
    quota: number | undefined
    icon: typeof Undo2
    tone: IconBadgeTone
  }[] = [
    {
      label: t('Refunded today'),
      quota: summary?.today.quota,
      icon: CalendarCheck,
      tone: 'info',
    },
    {
      label: t('Left today'),
      quota: summary && Math.max(0, summary.daily_limit - summary.today.quota),
      icon: Gauge,
      tone: 'chart-4',
    },
    {
      label: t('Refunded in total'),
      quota: summary?.total.quota,
      icon: Undo2,
      tone: 'success',
    },
  ]

  return (
    <dl className='grid grid-cols-3 divide-x rounded-lg border'>
      {totals.map((item) => (
        <div
          key={item.label}
          className='flex min-w-0 flex-col justify-between px-2.5 py-2.5 sm:px-5 sm:py-4'
        >
          <dt className='flex items-center gap-2.5'>
            <IconBadge tone={item.tone} size='stat' className='max-sm:hidden'>
              <item.icon />
            </IconBadge>
            <span className='text-muted-foreground min-w-0 text-[11px] font-medium tracking-wider wrap-break-word uppercase sm:truncate sm:text-xs'>
              {item.label}
            </span>
          </dt>
          <dd className='text-foreground mt-1.5 font-mono text-sm font-bold tracking-tight break-all tabular-nums sm:mt-2.5 sm:text-2xl'>
            {item.quota === undefined ? (
              <Skeleton className='h-6 w-full sm:h-7' />
            ) : (
              formatQuota(item.quota)
            )}
          </dd>
        </div>
      ))}
    </dl>
  )
}
