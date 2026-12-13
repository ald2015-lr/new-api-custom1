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

function objectOf(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {}
}

/**
 * The parts of a state_change record the page shows. The canonical JSON is
 * the log's envelope `{schema, type, time, body}`; the change is in its
 * body. Everything else in the record (model key, audit and baseline
 * indexes, purity flags, incident ids) is never read.
 */
export function stateChangeOf(entry: LogEntry): StateChangeRecord {
  let envelope: Record<string, unknown> = {}
  try {
    envelope = objectOf(JSON.parse(entry.canonical_json))
  } catch {
    /* A record that is not JSON shows only its hash and address. */
  }
  const body = objectOf(envelope.body)
  const text = (key: string) =>
    typeof body[key] === 'string' ? (body[key] as string) : ''
  let at = entry.created_at
  if (typeof body.at === 'number') at = body.at
  else if (typeof envelope.time === 'number') at = envelope.time
  return { from: text('from'), to: text('to'), reason: text('reason'), at }
}
