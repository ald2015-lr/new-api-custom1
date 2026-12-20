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
import { memo, useContext, useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { useElementWidth } from '@/features/model-status/hooks/use-container-columns'
import {
  formatLatency,
  formatThroughput,
  getSuccessRateDotClass,
} from '@/features/performance-metrics/lib/format'
import type { SuccessRatePoint } from '@/features/performance-metrics/types'
import { toIntlLocale } from '@/i18n/languages'
import { cn } from '@/lib/utils'

import {
  bucketDurationLabel,
  createStatusBarTitle,
  normalizeBucketSeconds,
  statusBarCount,
  StatusWindowContext,
} from '../lib/status-bars'

export type ModelPerfBadgeData = {
  window_start?: number
  window_end?: number
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
  recent_success_series?: SuccessRatePoint[]
  /** Requests in the window, when the summary reports it. */
  request_count?: number
  /** Seconds one status bar covers, as the summary reports it. */
  bucket_seconds?: number
  /** Hours the status bars cover, as the summary reports it. */
  status_window_hours?: number
}

/** The status window older servers use, which do not report it. */
const DEFAULT_STATUS_WINDOW_HOURS = 6

export interface ModelPerfBadgeProps extends React.HTMLAttributes<HTMLDivElement> {
  perf: ModelPerfBadgeData | undefined
  /**
   * One-line layout for dense lists: labels stay available to assistive
   * technology and tooltips but are not shown above each value.
   */
  compact?: boolean
}

/** Bar widths in px; bars are 1 px apart (`gap-px`). */
const STATUS_BAR_WIDTH = 3
const COMPACT_STATUS_BAR_WIDTH = 2
const STATUS_BAR_GAP = 1

export const ModelPerfBadge = memo(function ModelPerfBadge(
  props: ModelPerfBadgeProps
) {
  const { t, i18n } = useTranslation()
  const statusWindow = useContext(StatusWindowContext)
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [stripRef, stripWidth] = useElementWidth<HTMLElement>()
  const latencyText = formatLatency(props.perf?.avg_latency_ms ?? 0)
  const throughputText = formatThroughput(props.perf?.avg_tps ?? 0).replace(
    ' t/s',
    't/s'
  )
  const successRate = props.perf?.success_rate
  const hasSuccessRate =
    successRate != null &&
    Number.isFinite(successRate) &&
    successRate >= 0 &&
    successRate <= 100
  const statusSamples = useMemo(
    () =>
      (props.perf?.recent_success_series ?? [])
        .filter(
          (point) =>
            Number.isFinite(point.ts) &&
            Number.isFinite(point.success_rate) &&
            point.success_rate >= 0 &&
            point.success_rate <= 100
        )
        .sort((a, b) => a.ts - b.ts),
    [props.perf?.recent_success_series]
  )
  const barWidth = props.compact ? COMPACT_STATUS_BAR_WIDTH : STATUS_BAR_WIDTH
  const barCount = statusBarCount(stripWidth, barWidth, STATUS_BAR_GAP)
  const shownSamples = statusSamples.slice(-barCount)
  const placeholderCount = barCount - shownSamples.length
  const bucketSeconds = normalizeBucketSeconds(
    props.perf?.bucket_seconds ?? statusWindow.bucketSeconds
  )
  const barTitle = useMemo(() => createStatusBarTitle(t, locale), [t, locale])
  const statusLabel =
    shownSamples.length > 0
      ? t('Success rate')
      : t('No performance data available')
  const statusHelp = t(
    'Success rate over the last {{hours}} h, counting at most the newest 72 periods with traffic. Upstream rejections (such as 400 errors) count as successful calls; slowness alone is not a failure. Each bar covers {{duration}} with traffic; the newest includes the current period.',
    {
      hours:
        props.perf?.status_window_hours ??
        statusWindow.hours ??
        DEFAULT_STATUS_WINDOW_HOURS,
      duration: bucketDurationLabel(t, bucketSeconds),
    }
  )

  const successRateText = hasSuccessRate ? `${successRate.toFixed(2)}%` : '—'
  const latencyValue = latencyText === '—' ? '—s' : latencyText
  const throughputValue = throughputText === '—' ? '—t/s' : throughputText
  const barClass = cn(
    'h-full shrink-0 rounded-xs',
    props.compact ? 'w-[2px]' : 'w-[3px]'
  )
  // The strip takes the width of its column and shows the newest bars that
  // fit; inline-size containment keeps the bars from widening the column.
  // Should rounding leave a bar too many, the oldest one is clipped.
  const statusStrip = (
    <dd
      ref={stripRef}
      role='img'
      aria-label={statusLabel}
      title={statusLabel}
      className={cn(
        'flex h-3 items-center gap-px overflow-hidden [contain:inline-size]',
        shownSamples.length > 0 && 'justify-end',
        props.compact ? 'w-[71px] shrink-0' : 'mt-1 w-full'
      )}
    >
      {shownSamples.length > 0 ? (
        <>
          {Array.from({ length: placeholderCount }, (_, index) => (
            <span
              key={`placeholder-${index}`}
              aria-hidden
              className={cn(barClass, 'bg-muted')}
            />
          ))}
          {shownSamples.map((sample) => (
            <span
              key={sample.ts}
              aria-hidden
              title={barTitle(sample.ts, bucketSeconds, sample.success_rate)}
              className={cn(
                barClass,
                getSuccessRateDotClass(sample.success_rate)
              )}
            />
          ))}
        </>
      ) : (
        <span className='text-muted-foreground'>—</span>
      )}
    </dd>
  )

  if (props.compact) {
    return (
      <div
        aria-label={t('Recent performance metrics')}
        className={cn('flex min-w-0 items-center gap-2', props.className)}
      >
        <dl className='flex min-w-0 items-center gap-2 text-xs tabular-nums'>
          <div
            className='flex shrink-0 items-center gap-1.5'
            title={statusHelp}
          >
            <dt className='sr-only'>{t('Status')}</dt>
            {statusStrip}
            <dd className='min-w-[2.75rem] font-mono'>{successRateText}</dd>
          </div>
          <div title={t('Average latency')} className='shrink-0'>
            <dt className='sr-only'>{t('Latency short')}</dt>
            <dd className='min-w-10 font-mono whitespace-nowrap'>
              {latencyValue}
            </dd>
          </div>
          <div title={t('Throughput')} className='shrink-0'>
            <dt className='sr-only'>{t('Throughput short')}</dt>
            <dd className='min-w-[3.25rem] font-mono whitespace-nowrap'>
              {throughputValue}
            </dd>
          </div>
        </dl>
        {props.children}
      </div>
    )
  }

  return (
    <div
      aria-label={t('Recent performance metrics')}
      className={cn(
        // A narrow card moves the trailing action below instead of over the values.
        'flex w-full min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1',
        props.className
      )}
    >
      {/* The status column grows into the free width of the row. */}
      <dl className='flex min-w-0 grow items-start gap-5 text-xs tabular-nums'>
        <div className='min-w-24 flex-1'>
          <dt
            title={statusHelp}
            className='text-muted-foreground flex items-center justify-between gap-1 text-[11px] leading-4'
          >
            <span>{t('Status')}</span>
            <span className='font-mono'>{successRateText}</span>
          </dt>
          {statusStrip}
        </div>
        <div title={t('Average latency')} className='shrink-0'>
          <dt className='text-muted-foreground text-[11px] leading-4'>
            {t('Latency short')}
          </dt>
          <dd className='mt-1 font-mono whitespace-nowrap'>{latencyValue}</dd>
        </div>
        <div title={t('Throughput')} className='shrink-0'>
          <dt className='text-muted-foreground text-[11px] leading-4'>
            {t('Throughput short')}
          </dt>
          <dd className='mt-1 font-mono whitespace-nowrap'>
            {throughputValue}
          </dd>
        </div>
      </dl>
      {props.children}
    </div>
  )
})
