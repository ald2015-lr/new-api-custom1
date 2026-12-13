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
import type { PublicModelStatus, PublicModelSummary } from '../types'

/**
 * A name a quick check found consistent; tests change what matters. Every
 * member of the contract is present, like the server always sends it.
 */
export function summary(
  overrides: Partial<PublicModelSummary> = {}
): PublicModelSummary {
  return {
    name: 'gpt-5.5',
    vendor: 'gpt',
    relay: false,
    deep: false,
    paused: false,
    state: 'consistent',
    reason: 'quick_consistent',
    basis: 'quick',
    last_checked_day: '2026-12-10',
    event_day: '',
    clear_passes: 0,
    audits_in_window: 3,
    passes_in_window: 3,
    window_days: 14,
    record_index: -1,
    reference_source: '',
    indistinguishable_from: [],
    live_alerts_7d: 0,
    channel_checks_7d: 'none',
    ...overrides,
  }
}

/** A response of GET /api/fingerprints/models around `items`. */
export function modelStatus(
  items: PublicModelSummary[],
  overrides: Partial<PublicModelStatus> = {}
): PublicModelStatus {
  return {
    generated_at: 1765600000,
    fresh_days: 14,
    public_log: false,
    log_anchored: false,
    items,
    ...overrides,
  }
}

/** `count` names, each unique, all consistent. */
export function manySummaries(count: number): PublicModelSummary[] {
  return Array.from({ length: count }, (_, index) =>
    summary({ name: `model-${String(index).padStart(4, '0')}` })
  )
}
