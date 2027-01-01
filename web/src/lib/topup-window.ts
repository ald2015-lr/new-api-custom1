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

import { formatTimestampWithUtcOffset } from './time'

/**
 * The time whose top-ups count: the start is inclusive, the end exclusive, in
 * unix seconds. 0 or absent leaves that side open.
 */
export type TopupWindow = {
  starts_at?: number
  ends_at?: number
}

export type TopupWindowPhase = 'not_started' | 'active' | 'ended'

/** Where a window stands at `now` (unix seconds) by the browser clock. */
export function getTopupWindowPhase(
  window: TopupWindow,
  now: number = Date.now() / 1000
): TopupWindowPhase {
  if (window.starts_at && now < window.starts_at) return 'not_started'
  if (window.ends_at && now >= window.ends_at) return 'ended'
  return 'active'
}

/**
 * The window in words, with the browser's UTC offset: an administrator
 * enters the times in the browser's zone.
 */
export function formatTopupWindow(t: TFunction, window: TopupWindow): string {
  const start = formatTimestampWithUtcOffset(window.starts_at ?? 0)
  const end = formatTimestampWithUtcOffset(window.ends_at ?? 0)
  if (window.starts_at && window.ends_at) {
    return t('{{start}} to {{end}}', { start, end })
  }
  if (window.starts_at) return t('From {{time}}', { time: start })
  if (window.ends_at) return t('Until {{time}}', { time: end })
  return t('No time limit')
}
