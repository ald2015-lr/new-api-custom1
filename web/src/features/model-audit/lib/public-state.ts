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
import {
  statusBucket,
  statusRank,
} from '@/features/model-status/lib/view-model'
import type {
  PublicModelReason,
  PublicModelState,
  PublicModelSummary,
  Vendor,
} from '@/features/model-status/types'

import type { AuditTarget } from '../types'

/**
 * A target's public state in the shape of the user page's item, so the
 * console shows exactly the badge and sentence users see. null when users
 * do not see the name (no check is on). Counts the console does not have
 * stay 0; the deep counts come from the e2e state.
 */
export function publicSummaryOf(
  target: AuditTarget,
  freshDays: number
): PublicModelSummary | null {
  const pub = target.public
  if (!pub?.listed) return null
  const deep = pub.basis === 'deep'
  return {
    name: target.public_name,
    vendor: (target.vendor ?? 'other') as Vendor,
    relay: target.relay,
    deep: target.enabled,
    paused: pub.paused,
    state: pub.state as PublicModelState,
    reason: pub.reason as PublicModelReason,
    basis: pub.basis,
    last_checked_day: pub.last_checked_day,
    event_day: pub.event_day,
    clear_passes: pub.clear_passes,
    audits_in_window: deep ? (target.deep_status?.runs_7d ?? 0) : 0,
    passes_in_window: deep ? (target.deep_status?.pass_7d ?? 0) : 0,
    window_days: deep ? 7 : freshDays,
    record_index: -1,
    reference_source: '',
    indistinguishable_from: [],
    live_alerts_7d: 0,
    channel_checks_7d: 'none',
  }
}

/** Facet value of the public column: the user page's status bucket. */
export function publicFacetOf(target: AuditTarget): string {
  const summary = publicSummaryOf(target, 0)
  if (!summary) return 'unlisted'
  return statusBucket(summary) ?? 'unlisted'
}

/** Deep comparison of a name: on, waiting for a baseline, or off. */
export function deepFacetOf(target: AuditTarget): string {
  if (target.enabled) return 'on'
  if (target.pending_enable) return 'waiting'
  return 'off'
}

/** Rank of an unlisted name: after every name users see. */
const UNLISTED_RANK = 9

/** Problem-first order of the console table: the user page's, then name. */
export function compareTargetsByPublicRank(
  a: AuditTarget,
  b: AuditTarget
): number {
  const rank = (target: AuditTarget) => {
    const summary = publicSummaryOf(target, 0)
    return summary ? statusRank(summary) : UNLISTED_RANK
  }
  const byRank = rank(a) - rank(b)
  if (byRank !== 0) return byRank
  const left = a.public_name.toLowerCase()
  const right = b.public_name.toLowerCase()
  if (left === right) return 0
  return left < right ? -1 : 1
}

/** The name shows a mismatch or a pending review to users right now. */
export function hasPublicAccusation(target: AuditTarget): boolean {
  const state = target.public?.listed ? target.public.state : ''
  return state === 'inconsistent' || state === 'pending_review'
}

/**
 * No check runs: quick checks are off and deep comparison is off or only
 * waiting for its baseline, so users do not see the name. A paused name
 * (listed only through a live accusation) is left out: users see it.
 */
export function hasNoCheck(target: AuditTarget): boolean {
  return (
    target.quick_check !== true && !target.enabled && !target.public?.listed
  )
}
