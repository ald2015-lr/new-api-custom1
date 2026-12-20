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

// ----------------------------------------------------------------------------
// Status bars: one bar per non-empty bucket of the configured size, as many
// as fit the strip, newest on the right
// ----------------------------------------------------------------------------

/** Bucket sizes the server aggregates by: 1 minute, 5 minutes or 1 hour. */
export type StatusBucketSeconds = 60 | 300 | 3600

/** The server never returns more status points than this. */
const STATUS_BAR_MAX = 72
const STATUS_BAR_MIN = 12
/** Bars of a strip that has not been measured (no layout, first render). */
const STATUS_BAR_UNMEASURED = 24

export type StatusWindow = {
  /** Hours the status bars cover, as the summary reports it. */
  hours?: number
  /** Seconds one status bar covers, as the summary reports it. */
  bucketSeconds?: number
}

/**
 * The status window of the summary the card badges come from. A model
 * without data in the window has no perf object, yet its help text still
 * names the window the server judged it over.
 */
export const StatusWindowContext = createContext<StatusWindow>({})

/**
 * The bucket size of a status series. An older server sends none and always
 * merged points into hours; an unknown value is read the same way.
 */
export function normalizeBucketSeconds(value: unknown): StatusBucketSeconds {
  return value === 60 || value === 300 ? value : 3600
}

/**
 * How many bars of `barWidth` px with `gap` px between them fit a strip
 * `width` px wide, between 12 and 72. An unmeasured strip (width 0) gets 24.
 */
export function statusBarCount(
  width: number,
  barWidth: number,
  gap: number
): number {
  if (!(width > 0)) return STATUS_BAR_UNMEASURED
  const fitted = Math.floor((width + gap) / (barWidth + gap))
  return Math.min(STATUS_BAR_MAX, Math.max(STATUS_BAR_MIN, fitted))
}

/** The time one bar covers, as the settings page names the bucket sizes. */
export function bucketDurationLabel(
  t: TFunction,
  bucketSeconds: StatusBucketSeconds
): string {
  if (bucketSeconds === 60) return t('1 minute')
  if (bucketSeconds === 300) return t('5 minutes')
  return t('1 hour')
}

/**
 * The native title of each bar: its time range (start with month, day and
 * time, end with the time only) and its success rate. `locale` must be an Intl
 * locale (see toIntlLocale); build it once per render, not once per bar.
 */
export function createStatusBarTitle(
  t: TFunction,
  locale: string | undefined
): (
  ts: number,
  bucketSeconds: StatusBucketSeconds,
  successRate: number
) => string {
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
  return (ts, bucketSeconds, successRate) =>
    t('{{start}} – {{end}} · success rate {{rate}}', {
      start: startFormat.format(ts * 1000),
      end: endFormat.format((ts + bucketSeconds) * 1000),
      rate: formatUptimePct(successRate),
      // Dates hold slashes; React escapes the attribute itself.
      interpolation: { escapeValue: false },
    })
}
