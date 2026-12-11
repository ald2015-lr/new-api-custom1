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
/**
 * State of an audited site name: the five states of a verified name, or
 * `relay` for a name served through relays (whose state is never sent).
 */
export type PublicModelState =
  | 'consistent'
  | 'inconsistent'
  | 'pending_review'
  | 'insufficient'
  | 'not_audited'
  | 'relay'

/** Reason code of a verified name's state; '' for not_audited and relay. */
export type PublicModelReason =
  | 'passes_in_window'
  | 'too_few_passes'
  | 'baseline_stale'
  | 'review_pending'
  | 'review_unconfirmed'
  | 'confirmed_reject'
  | 'incident_open'
  | 'awaiting_clear_passes'
  | ''

/** Outcome of the channel spot checks that finished in the last 7 days. */
export type ChannelChecks7d =
  | 'none'
  | 'no_difference'
  | 'difference_found'
  | 'inconclusive'

/** What a signed-in user may read about one audited site name. */
export type PublicModelSummary = {
  name: string
  relay: boolean
  state: PublicModelState
  reason: PublicModelReason
  /** '' for relay names and names without an audit. */
  reference_source: 'official' | 'openrouter' | ''
  audits_in_window: number
  passes_in_window: number
  /** Reference models the checks cannot tell this name apart from. */
  indistinguishable_from: string[]
  /** UTC date (YYYY-MM-DD) of the newest decided audit; '' when none. */
  last_checked_day: string
  live_alerts_7d: number
  channel_checks_7d: ChannelChecks7d
  /**
   * A strong automatic quick-check finding of the last 7 days, sent only
   * while root shows them; absent on an older server.
   */
  quick_check?: PublicQuickCheck | null
}

/** A strong quick-check finding as users may see it (no channel or cost). */
export type PublicQuickCheck = {
  kind: 'other_family' | 'named_other'
  family: string
  /** Set for named_other only. */
  model: string
  /** UTC date (YYYY-MM-DD) of the finding. */
  day: string
}

/** `data` of GET /api/fingerprints/models. */
export type PublicModelStatus = {
  /** Unix seconds at which the server built the summaries. */
  generated_at: number
  items: PublicModelSummary[]
}

export type PublicModelStatusResponse = {
  success: boolean
  message?: string
  data?: PublicModelStatus
}
