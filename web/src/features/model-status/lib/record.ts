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
import type { LogEntry, StateChangeRecord } from '../types'

/**
 * The parts of a state_change record the page shows. Everything else in the
 * record (model key, audit and baseline indexes, purity flags, incident
 * ids) is never read.
 */
export function stateChangeOf(entry: LogEntry): StateChangeRecord {
  let parsed: Record<string, unknown> = {}
  try {
    const value: unknown = JSON.parse(entry.canonical_json)
    if (value && typeof value === 'object') {
      parsed = value as Record<string, unknown>
    }
  } catch {
    /* A record that is not JSON shows only its hash and address. */
  }
  const text = (key: string) =>
    typeof parsed[key] === 'string' ? (parsed[key] as string) : ''
  return {
    from: text('from'),
    to: text('to'),
    reason: text('reason'),
    at: typeof parsed.at === 'number' ? parsed.at : entry.created_at,
  }
}
