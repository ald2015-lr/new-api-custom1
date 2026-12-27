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
import type { UserIp, UserIpsReport } from '../types'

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
