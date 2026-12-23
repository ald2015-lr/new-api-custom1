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
import { Activity, AlertCircle, CheckCircle2 } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { useElementWidth } from '@/features/model-status/hooks/use-container-columns'
import {
  formatUptimePct,
  getSuccessRateTextClass,
} from '@/features/performance-metrics/lib/format'
import type { IdleStatusColor } from '@/features/performance-metrics/types'
import { toIntlLocale } from '@/i18n/languages'
import { cn } from '@/lib/utils'

import { aggregateUptime, type UptimeDayPoint } from '../lib/mock-stats'
import {
  buildStatusSlots,
  createStatusBarTitle,
  maxStatusSlots,
  statusSlotLayout,
} from '../lib/status-bars'
import { StatusBars } from './status-strip'

// ---------------------------------------------------------------------------
// Uptime sparkline
// ---------------------------------------------------------------------------
//
// The drawer's 24 hours as a row of bars like the card status strip: 24 bars
// of an hour, or 12 of two hours in a narrow cell, each the average success
// rate of the points in it, green or grey without any (as the site chose);
// hovering a bar shows its time range and rate. The overall rate follows the
// bars.

/** The drawer reads 24 hours: points merge into hours, 24 of them. */
const DRAWER_HOURS = 24
const DRAWER_POINT_SECONDS = 3600
/** Bars at least 3.5 px wide, 2 px apart, as on the cards. */
const DRAWER_BAR_GAP = 2
const DRAWER_BAR_MIN_PITCH = 5.5

type UptimeSparklineProps = {
  series: UptimeDayPoint[]
  overallSuccessRate?: number
  showOverall?: boolean
  emptyLabel?: string
  className?: string
  /**
   * When the metrics were read (Unix seconds): the newest bar holds it.
   * Defaults to the newest point.
   */
  windowEnd?: number
  /** The colour of hours without requests, as the metrics report it. */
  idleColor?: IdleStatusColor
}

export function UptimeSparkline(props: UptimeSparklineProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const barTitle = useMemo(
    () => createStatusBarTitle(t, locale, props.idleColor),
    [t, locale, props.idleColor]
  )
  const [barsRef, barsWidth] = useElementWidth<HTMLDivElement>()
  const showOverall = props.showOverall ?? true
  const points = useMemo(
    () =>
      props.series.map((point) => ({
        ts: Date.parse(point.date) / 1000,
        success_rate: point.uptime_pct,
      })),
    [props.series]
  )
  const maxSlots = maxStatusSlots(
    barsWidth,
    DRAWER_BAR_GAP,
    DRAWER_BAR_MIN_PITCH
  )
  const slots = useMemo(() => {
    const layout = statusSlotLayout(
      DRAWER_HOURS,
      DRAWER_POINT_SECONDS,
      maxSlots
    )
    const windowEnd =
      props.windowEnd ??
      points.reduce((newest, point) => Math.max(newest, point.ts), 0)
    return buildStatusSlots(points, layout, windowEnd)
  }, [points, maxSlots, props.windowEnd])

  // Hours without requests are green where the site chose so; a series without
  // any is then a full green strip, which has no rate to show.
  const noIssues =
    props.series.length === 0 &&
    props.idleColor === 'green' &&
    props.windowEnd != null
  if (props.series.length === 0 && !noIssues) {
    return (
      <span className={cn('text-muted-foreground text-xs', props.className)}>
        {props.emptyLabel ?? '—'}
      </span>
    )
  }

  const overall =
    props.overallSuccessRate ??
    props.series.reduce((s, p) => s + p.uptime_pct, 0) / props.series.length

  return (
    <div className={cn('flex items-center gap-2', props.className)}>
      {/* Inline-size containment keeps the bars from widening the cell. */}
      <div
        ref={barsRef}
        className='flex h-[18px] min-w-0 flex-1 gap-0.5 overflow-hidden [contain:inline-size]'
        role='img'
        aria-label={
          noIssues
            ? t('No issues')
            : t('Success rate over the last {{hours}} h: {{rate}}', {
                hours: DRAWER_HOURS,
                rate: formatUptimePct(overall),
              })
        }
      >
        <StatusBars
          slots={slots}
          title={barTitle}
          idleColor={props.idleColor}
        />
      </div>
      {showOverall && !noIssues && (
        <span
          className={cn(
            'shrink-0 font-mono text-sm font-semibold tabular-nums',
            getSuccessRateTextClass(overall)
          )}
        >
          {formatUptimePct(overall)}
        </span>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Uptime status row — sparkline + summary text + status icon
// ---------------------------------------------------------------------------

export function UptimeStatusRow(props: {
  series: UptimeDayPoint[]
  className?: string
}) {
  const { t } = useTranslation()
  const summary = useMemo(() => aggregateUptime(props.series), [props.series])
  const status = useMemo(() => {
    if (summary.uptime_pct >= 99.9) return 'operational'
    if (summary.uptime_pct >= 99.0) return 'minor'
    if (summary.uptime_pct >= 95.0) return 'degraded'
    return 'major'
  }, [summary.uptime_pct])

  let StatusIcon = AlertCircle
  let statusColour = 'text-rose-600 dark:text-rose-400'
  let statusLabel = t('Significant outages detected')
  if (status === 'operational') {
    StatusIcon = CheckCircle2
    statusColour = 'text-emerald-600 dark:text-emerald-400'
    statusLabel = t('All systems operational')
  } else if (status === 'minor') {
    StatusIcon = Activity
    statusColour = 'text-emerald-600 dark:text-emerald-400'
    statusLabel = t('Minor blips in the last 30 days')
  } else if (status === 'degraded') {
    statusColour = 'text-amber-600 dark:text-amber-400'
    statusLabel = t('Degraded performance recently')
  }

  return (
    <div
      className={cn(
        'border-border/60 bg-muted/30 flex flex-wrap items-center gap-3 rounded-lg border px-3 py-2 sm:gap-4 sm:px-4',
        props.className
      )}
    >
      <div className='flex items-center gap-2'>
        <StatusIcon className={cn('size-4 shrink-0', statusColour)} />
        <span className='text-sm font-medium'>{t('Last 30 days uptime')}</span>
      </div>

      <UptimeSparkline
        series={props.series}
        className='ml-auto min-w-40 flex-1'
      />

      <div className='flex items-center gap-3 text-xs'>
        <span className={cn('font-medium', statusColour)}>{statusLabel}</span>
        {summary.incidents > 0 && (
          <span className='text-muted-foreground'>
            {summary.incidents}{' '}
            {summary.incidents === 1 ? t('incident') : t('incidents')}
          </span>
        )}
        {summary.outage_minutes > 0 && (
          <span className='text-muted-foreground'>
            {summary.outage_minutes} {t('min downtime')}
          </span>
        )}
        <span className='text-muted-foreground hidden sm:inline'>
          {formatUptimePct(summary.uptime_pct)} {t('overall')}
        </span>
      </div>
    </div>
  )
}
