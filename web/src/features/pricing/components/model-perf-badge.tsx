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

import { Skeleton } from '@/components/ui/skeleton'
import { useElementWidth } from '@/features/model-status/hooks/use-container-columns'
import {
  formatLatency,
  formatThroughput,
} from '@/features/performance-metrics/lib/format'
import type { SuccessRatePoint } from '@/features/performance-metrics/types'
import { toIntlLocale } from '@/i18n/languages'
import { cn } from '@/lib/utils'

import {
  buildStatusSlots,
  createStatusBarTitle,
  formatStatusDuration,
  isValidStatusPoint,
  maxStatusSlots,
  resolveStatusGrid,
  statusSlotLayout,
  StatusWindowContext,
} from '../lib/status-bars'
import { StatusBars } from './status-strip'

export type ModelPerfBadgeData = {
  window_start?: number
  window_end?: number
  avg_latency_ms: number
  success_rate: number
  avg_tps: number
  recent_success_series?: SuccessRatePoint[]
  /** Requests in the window, when the summary reports it. */
  request_count?: number
  /** The configured bucket size, as the summary reports it. */
  bucket_seconds?: number
  /** Hours the status bars cover, as the summary reports it. */
  status_window_hours?: number
  /** Seconds one status point covers, as the summary reports it. */
  status_point_seconds?: number
  /** Status points the window holds, as the summary reports it. */
  status_point_count?: number
}

export interface ModelPerfBadgeProps extends React.HTMLAttributes<HTMLDivElement> {
  perf: ModelPerfBadgeData | undefined
  /**
   * One-line layout for dense lists: labels stay available to assistive
   * technology and tooltips but are not shown above each value.
   */
  compact?: boolean
}

/**
 * Bars at least 3.5 px wide with 2 px between them (5.5 px a bar), 18 px
 * tall: a card strip of about 313 px draws 36 bars, one of 394 px or more 72.
 */
const STATUS_BAR_GAP = 2
const STATUS_BAR_MIN_PITCH = 5.5
/** The compact strip of the variant rows: 71 px, bars 1 px apart, 4 px a bar. */
const COMPACT_STRIP_WIDTH = 71
const COMPACT_BAR_GAP = 1
const COMPACT_BAR_MIN_PITCH = 4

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
    () => (props.perf?.recent_success_series ?? []).filter(isValidStatusPoint),
    [props.perf?.recent_success_series]
  )
  const grid = useMemo(
    () =>
      resolveStatusGrid(
        {
          hours: props.perf?.status_window_hours ?? statusWindow.hours,
          bucketSeconds:
            props.perf?.bucket_seconds ?? statusWindow.bucketSeconds,
          pointSeconds:
            props.perf?.status_point_seconds ?? statusWindow.pointSeconds,
          pointCount: props.perf?.status_point_count ?? statusWindow.pointCount,
          windowEnd: props.perf?.window_end ?? statusWindow.windowEnd,
        },
        Date.now() / 1000
      ),
    [
      props.perf?.status_window_hours,
      props.perf?.bucket_seconds,
      props.perf?.status_point_seconds,
      props.perf?.status_point_count,
      props.perf?.window_end,
      statusWindow.hours,
      statusWindow.bucketSeconds,
      statusWindow.pointSeconds,
      statusWindow.pointCount,
      statusWindow.windowEnd,
    ]
  )
  const maxSlots = props.compact
    ? maxStatusSlots(
        COMPACT_STRIP_WIDTH,
        COMPACT_BAR_GAP,
        COMPACT_BAR_MIN_PITCH
      )
    : maxStatusSlots(stripWidth, STATUS_BAR_GAP, STATUS_BAR_MIN_PITCH)
  const layout = useMemo(
    () => statusSlotLayout(grid.pointCount, grid.pointSeconds, maxSlots),
    [grid.pointCount, grid.pointSeconds, maxSlots]
  )
  const slots = useMemo(
    () => buildStatusSlots(statusSamples, layout, grid.windowEnd),
    [statusSamples, layout, grid.windowEnd]
  )
  const barTitle = useMemo(
    () => createStatusBarTitle(t, locale, statusWindow.idleColor),
    [t, locale, statusWindow.idleColor]
  )
  // No summary yet: a placeholder, not the "no data" dash.
  const pending = statusWindow.pending === true && props.perf == null
  const hasStatus = statusSamples.length > 0
  // Where the site draws idle periods green, a model without requests reads
  // "No issues" (none was recorded). It has no rate, latency or throughput to
  // show, and a made-up 100% would pass for a measurement.
  const noIssues =
    !pending &&
    statusWindow.idleColor === 'green' &&
    !hasStatus &&
    !hasSuccessRate
  let statusLabel = t('No performance data available')
  if (pending) statusLabel = t('Loading')
  else if (hasStatus) statusLabel = t('Success rate')
  else if (noIssues) statusLabel = t('No issues')
  const helpValues = {
    hours: grid.hours,
    duration: formatStatusDuration(t, layout.slotSeconds),
    period: formatStatusDuration(t, grid.pointSeconds),
  }
  const statusHelp =
    statusWindow.idleColor === 'green'
      ? t(
          'Success rate over the last {{hours}} h. Upstream rejections (such as 400 errors) count as successful calls; slowness alone is not a failure. Each bar covers {{duration}} and shows the average success rate of its {{period}} periods with requests; bars without failures are green. The newest bar includes the current period.',
          helpValues
        )
      : t(
          'Success rate over the last {{hours}} h. Upstream rejections (such as 400 errors) count as successful calls; slowness alone is not a failure. Each bar covers {{duration}} and shows the average success rate of its {{period}} periods with requests; grey bars had no requests. The newest bar includes the current period.',
          helpValues
        )

  let successRateText = '—'
  if (hasSuccessRate) successRateText = `${successRate.toFixed(2)}%`
  else if (noIssues) successRateText = t('No issues')
  const latencyValue = latencyText === '—' ? '—s' : latencyText
  const throughputValue = throughputText === '—' ? '—t/s' : throughputText
  let statusContent = <span className='text-muted-foreground'>—</span>
  if (pending) {
    statusContent = (
      <Skeleton className='bg-muted-foreground/20 size-full rounded-xs' />
    )
  } else if (hasStatus || statusWindow.idleColor != null) {
    // A model without requests gets bars as well once the summary names their
    // colour; the dash is left for when nothing is known.
    statusContent = (
      <StatusBars
        slots={slots}
        title={barTitle}
        idleColor={statusWindow.idleColor}
      />
    )
  }
  // The strip spans the whole status window: its bars stretch to the width
  // of the column; inline-size containment keeps them from widening it.
  const statusStrip = (
    <dd
      ref={props.compact ? undefined : stripRef}
      role='img'
      aria-label={statusLabel}
      title={statusLabel}
      className={cn(
        'flex items-center overflow-hidden',
        props.compact
          ? 'h-3 w-[71px] shrink-0 gap-px'
          : 'mt-1 h-[18px] w-full gap-0.5 [contain:inline-size]'
      )}
    >
      {statusContent}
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
            {/* "No issues" takes the room of all three numbers, so the
                columns of the variant rows stay aligned. */}
            <dd
              className={
                noIssues ? 'min-w-[9.5rem]' : 'min-w-[2.75rem] font-mono'
              }
            >
              {successRateText}
            </dd>
          </div>
          {!noIssues && (
            <>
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
            </>
          )}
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
      {/* The status column grows into the free width of the row. Every number
          keeps the width of its usual values (100.00%, 21.32s, 123.4t/s), so
          the strip does not shrink nor the action wrap when they arrive. */}
      <dl className='flex min-w-0 grow items-start gap-5 text-xs tabular-nums'>
        <div className='min-w-24 flex-1'>
          <dt
            title={statusHelp}
            className='text-muted-foreground flex items-center justify-between gap-1 text-[11px] leading-4'
          >
            <span>{t('Status')}</span>
            <span
              className={cn('min-w-[7ch] text-right', !noIssues && 'font-mono')}
            >
              {successRateText}
            </span>
          </dt>
          {statusStrip}
        </div>
        {!noIssues && (
          <>
            <div title={t('Average latency')} className='shrink-0'>
              <dt className='text-muted-foreground text-[11px] leading-4'>
                {t('Latency short')}
              </dt>
              <dd className='mt-1 min-w-[6ch] font-mono leading-[18px] whitespace-nowrap'>
                {latencyValue}
              </dd>
            </div>
            <div title={t('Throughput')} className='shrink-0'>
              <dt className='text-muted-foreground text-[11px] leading-4'>
                {t('Throughput short')}
              </dt>
              <dd className='mt-1 min-w-[8ch] font-mono leading-[18px] whitespace-nowrap'>
                {throughputValue}
              </dd>
            </div>
          </>
        )}
      </dl>
      {props.children}
    </div>
  )
})
