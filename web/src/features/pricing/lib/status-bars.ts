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
import type { TFunction } from 'i18next'
import { createContext } from 'react'

import { formatUptimePct } from '@/features/performance-metrics/lib/format'
import type {
  IdleStatusColor,
  SuccessRatePoint,
} from '@/features/performance-metrics/types'

// ----------------------------------------------------------------------------
// Status bars: the status window drawn edge to edge as bars of whole status
// points, as many as fit the strip, newest on the right. Where a bar's periods
// had no requests it is green or grey, as the site chose.
// ----------------------------------------------------------------------------

/** Bucket sizes the server aggregates by: 1 minute, 5 minutes or 1 hour. */
export type StatusBucketSeconds = 60 | 300 | 3600

/** The server never returns more status points than this (statusPointLimit). */
const STATUS_POINT_LIMIT = 72

/** The status window older servers use, which do not report it. */
const DEFAULT_STATUS_WINDOW_HOURS = 6

/**
 * How many status points one bar may merge. Each divides 72, so the bars of
 * a 72-point window are 72, 36, 24, 18, 12, … long.
 */
export const SLOT_MERGE_LADDER = [1, 2, 3, 4, 6, 8, 12, 18, 24, 36, 72] as const

/** Bars allowed in a strip that has not been measured (no layout yet). */
const UNMEASURED_SLOTS = 36

export type StatusWindow = {
  /** Hours the status window covers, as the summary reports it. */
  hours?: number
  /** The configured bucket size, as the summary reports it. */
  bucketSeconds?: number
  /** Seconds one status point covers, as the summary reports it. */
  pointSeconds?: number
  /** Status points the window holds, as the summary reports it. */
  pointCount?: number
  /** When the summary was read (Unix seconds): the window ends there. */
  windowEnd?: number
  /** The colour of bars without requests, as the summary reports it. */
  idleColor?: IdleStatusColor
  /** No summary yet: the strips show a loading placeholder. */
  pending?: boolean
}

/**
 * The status window of the summary the card badges come from. A model
 * without data in the window has no perf object, yet its help text still
 * names the window the server judged it over.
 */
export const StatusWindowContext = createContext<StatusWindow>({})

/** A status window with every value known. */
export type StatusGrid = {
  hours: number
  bucketSeconds: StatusBucketSeconds
  pointSeconds: number
  pointCount: number
  windowEnd: number
}

/**
 * The bucket size of a status series. An older server sends none and always
 * merged points into hours; an unknown value is read the same way.
 */
export function normalizeBucketSeconds(value: unknown): StatusBucketSeconds {
  return value === 60 || value === 300 ? value : 3600
}

/**
 * The status point grid of a window (mirror of the server's statusPointGrid):
 * a point is the smallest whole number of buckets that fits the window into
 * at most 72 points.
 */
export function statusPointGrid(
  bucketSeconds: number,
  windowHours: number
): { pointSeconds: number; pointCount: number } {
  const window = Math.max(1, windowHours) * 3600
  const buckets = Math.max(
    1,
    Math.ceil(window / (STATUS_POINT_LIMIT * bucketSeconds))
  )
  const pointSeconds = buckets * bucketSeconds
  return { pointSeconds, pointCount: Math.ceil(window / pointSeconds) }
}

function isPositiveInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value > 0
}

/**
 * Every value of a status window: what the summary reports, else what an
 * older server implies (its point grid computed here, the window ending now).
 */
export function resolveStatusGrid(
  window: Omit<StatusWindow, 'pending' | 'idleColor'>,
  nowSeconds: number
): StatusGrid {
  const bucketSeconds = normalizeBucketSeconds(window.bucketSeconds)
  const hours = isPositiveInteger(window.hours)
    ? window.hours
    : DEFAULT_STATUS_WINDOW_HOURS
  const { pointSeconds, pointCount } = window
  const grid =
    isPositiveInteger(pointSeconds) &&
    isPositiveInteger(pointCount) &&
    pointCount <= STATUS_POINT_LIMIT
      ? { pointSeconds, pointCount }
      : statusPointGrid(bucketSeconds, hours)
  const windowEnd =
    typeof window.windowEnd === 'number' && Number.isFinite(window.windowEnd)
      ? window.windowEnd
      : Math.floor(nowSeconds)
  return { hours, bucketSeconds, ...grid, windowEnd }
}

/**
 * The most bars a strip `width` px wide holds with `gap` px between them and
 * at least `minPitch` px per bar and gap. An unmeasured strip (width 0) gets
 * 36.
 */
export function maxStatusSlots(
  width: number,
  gap: number,
  minPitch: number
): number {
  if (!(width > 0)) return UNMEASURED_SLOTS
  return Math.max(1, Math.floor((width + gap) / minPitch))
}

export type StatusSlotLayout = {
  /** Status points per bar. */
  merge: number
  /** Bars drawn. */
  slots: number
  /** Seconds one bar covers. */
  slotSeconds: number
}

/**
 * The bars for a window of `pointCount` points of `pointSeconds`: the fewest
 * points per bar (from SLOT_MERGE_LADDER) that leave at most `maxSlots`
 * bars. Bars hold whole points only, so the oldest points of a window that
 * does not divide evenly are not drawn (less than one bar's worth).
 */
export function statusSlotLayout(
  pointCount: number,
  pointSeconds: number,
  maxSlots: number
): StatusSlotLayout {
  const merge =
    SLOT_MERGE_LADDER.find((m) => Math.floor(pointCount / m) <= maxSlots) ??
    STATUS_POINT_LIMIT
  return {
    merge,
    slots: Math.max(1, Math.floor(pointCount / merge)),
    slotSeconds: merge * pointSeconds,
  }
}

/** One bar: the period it covers and its success rate, null without requests. */
export type StatusSlot = {
  start: number
  seconds: number
  rate: number | null
}

/** Whether a point has a time and a success rate from 0 to 100. */
export function isValidStatusPoint(point: SuccessRatePoint): boolean {
  return (
    Number.isFinite(point.ts) &&
    Number.isFinite(point.success_rate) &&
    point.success_rate >= 0 &&
    point.success_rate <= 100
  )
}

/**
 * The bars of a strip, oldest first. Bars start at multiples of their length
 * (so a refresh moves the strip by whole bars) and the newest holds
 * `windowEnd`. A bar's rate is the plain mean of the success rates of its
 * points; a bar without points has none.
 */
export function buildStatusSlots(
  points: readonly SuccessRatePoint[],
  layout: StatusSlotLayout,
  windowEnd: number
): StatusSlot[] {
  const seconds = layout.slotSeconds
  const newest = windowEnd - (windowEnd % seconds)
  const first = newest - (layout.slots - 1) * seconds
  const sums = Array.from({ length: layout.slots }, () => 0)
  const counts = Array.from({ length: layout.slots }, () => 0)
  for (const point of points) {
    if (!isValidStatusPoint(point)) continue
    const index = Math.floor((point.ts - first) / seconds)
    if (index < 0 || index >= layout.slots) continue
    sums[index] += point.success_rate
    counts[index] += 1
  }
  return sums.map((sum, index) => ({
    start: first + index * seconds,
    seconds,
    rate: counts[index] > 0 ? sum / counts[index] : null,
  }))
}

/** The time one bucket covers, as the settings page names the bucket sizes. */
export function bucketDurationLabel(
  t: TFunction,
  bucketSeconds: StatusBucketSeconds
): string {
  if (bucketSeconds === 60) return t('1 minute')
  if (bucketSeconds === 300) return t('5 minutes')
  return t('1 hour')
}

/** A duration in whole hours, else in minutes, as the help text names it. */
export function formatStatusDuration(t: TFunction, seconds: number): string {
  if (seconds % 3600 === 0) return t('{{count}} h', { count: seconds / 3600 })
  return t('{{count}} min', { count: Math.round(seconds / 60) })
}

export type StatusBarTitle = (
  start: number,
  seconds: number,
  rate: number | null
) => string

/**
 * The native title of each bar: its time range (start with month, day and
 * time, end with the time only) and its success rate. A bar without requests
 * has no rate to give: a green one says that no issue was recorded, a grey one
 * that it had no requests. `locale` must be an Intl locale (see toIntlLocale);
 * build it once per render, not once per bar.
 */
export function createStatusBarTitle(
  t: TFunction,
  locale: string | undefined,
  idleColor: IdleStatusColor | undefined
): StatusBarTitle {
  const startFormat = new Intl.DateTimeFormat(locale, {
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
  const endFormat = new Intl.DateTimeFormat(locale, {
    hour: '2-digit',
    minute: '2-digit',
  })
  return (start, seconds, rate) => {
    const range = {
      start: startFormat.format(start * 1000),
      end: endFormat.format((start + seconds) * 1000),
      // Dates hold slashes; React escapes the attribute itself.
      interpolation: { escapeValue: false },
    }
    if (rate == null) {
      return idleColor === 'green'
        ? t('{{start}} – {{end}} · no issues', range)
        : t('{{start}} – {{end}} · no requests', range)
    }
    return t('{{start}} – {{end}} · success rate {{rate}}', {
      ...range,
      rate: formatUptimePct(rate),
    })
  }
}
