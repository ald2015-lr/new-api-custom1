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
import { formatPercent } from '@/lib/format'

import type { IpUsage, UserIp, UserIpsReport } from '../types'

/** The periods to choose from, in days. */
export const CALL_IP_DAYS = [7, 30, 90] as const

export const DEFAULT_CALL_IP_DAYS = 30

const NEW_IP_SECONDS = 72 * 3600

/**
 * Whether an address stands out as new: it was first used within the last 72
 * hours, and the account has older records. Without those every address is
 * recent, which says nothing.
 */
export function isNewIp(
  ip: Pick<UserIp, 'first_at'>,
  report: Pick<UserIpsReport, 'first_at'>,
  now: number
): boolean {
  const since = now - NEW_IP_SECONDS
  return ip.first_at > since && report.first_at < since
}

/** What part of the spending an address has. */
export function spentShare(quota: number, total: number): string {
  const percent = (quota / total) * 100
  if (percent < 1) return `<${formatPercent(1)}`
  return formatPercent(quota < total ? Math.min(Math.round(percent), 99) : 100)
}

const HOUR_MS = 3600 * 1000

/**
 * The filters of the usage logs for what a user called from an address. A long
 * request can be logged well before it ends, which is when the use is counted.
 */
export function callLogsSearch(call: {
  ip: string
  username: string
  usage: Pick<IpUsage, 'first_at' | 'last_at'>
  /** The period of the report */
  days: number
  /** Unix seconds */
  now: number
}) {
  const periodStart = (call.now - call.days * 24 * 3600) * 1000
  return {
    ip: call.ip,
    username: call.username || undefined,
    startTime: Math.max(call.usage.first_at * 1000 - HOUR_MS, periodStart),
    endTime: call.usage.last_at * 1000 + HOUR_MS,
  }
}
