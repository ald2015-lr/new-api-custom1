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
/** Public state of a site name in the audit. */
export type PublicModelState =
  | 'consistent'
  | 'inconsistent'
  | 'pending_review'
  | 'insufficient'
  | 'not_audited'
  | 'relay'

/** Reason codes of a state decided by deep comparison. */
export type DeepReason =
  | 'passes_in_window'
  | 'too_few_passes'
  | 'baseline_stale'
  | 'review_pending'
  | 'review_unconfirmed'
  | 'confirmed_reject'
  | 'incident_open'
  | 'awaiting_clear_passes'

/** Reason codes of a state decided by quick checks. */
export type QuickReason =
  | 'quick_consistent'
  | 'quick_unconfirmed'
  | 'quick_confirmed'
  | 'quick_inconclusive'
  | 'quick_no_reading'
  | 'quick_unsupported'
  | 'quick_alias'
  | 'quick_stale'

/** '' for not_audited and relay. */
export type PublicModelReason = DeepReason | QuickReason | ''

/** Which kind of check decided the state; '' for relay and not_audited. */
export type PublicBasis = 'deep' | 'quick' | ''

/** Vendor bucket of the name's own claim. */
export type Vendor =
  | 'claude'
  | 'gpt'
  | 'gemini'
  | 'deepseek'
  | 'qwen'
  | 'glm'
  | 'other'

/** Outcome of the channel spot checks that finished in the last 7 days. */
export type ChannelChecks7d =
  | 'none'
  | 'no_difference'
  | 'difference_found'
  | 'inconclusive'

/**
 * What a signed-in user may read about one site name. A newer server may
 * send codes this page does not know: they render as neutral raw codes.
 */
export type PublicModelSummary = {
  name: string
  vendor: Vendor
  relay: boolean
  /** Deep comparison is on for this name. */
  deep: boolean
  /** Listed only because of a live accusation: its regular checks are off. */
  paused: boolean
  state: PublicModelState
  reason: PublicModelReason
  basis: PublicBasis
  /** UTC day (YYYY-MM-DD) of the newest check of the shown basis; ''. */
  last_checked_day: string
  /** UTC day the current pending or mismatch episode started; ''. */
  event_day: string
  /** Passes needed to clear a mismatch; 0 otherwise. */
  clear_passes: number
  audits_in_window: number
  passes_in_window: number
  /** 7 for deep, the freshness window for quick, 0 otherwise. */
  window_days: number
  /** Log index of the current deep state; -1 when there is none to link. */
  record_index: number
  /** Basis deep only. */
  reference_source: 'official' | 'openrouter' | ''
  /** Reference models the deep audit cannot tell apart (basis deep only). */
  indistinguishable_from: string[]
  /** Deep-on names only. */
  live_alerts_7d: number
  /** Deep-on names only. */
  channel_checks_7d: ChannelChecks7d
}

/** `data` of GET /api/fingerprints/models. */
export type PublicModelStatus = {
  /** Unix seconds of the shared build. */
  generated_at: number
  /** Days a quick result stays valid. */
  fresh_days: number
  /** The public transparency log is open (record links work). */
  public_log: boolean
  /** The log has a confirmed Rekor and a confirmed OTS anchor. */
  log_anchored: boolean
  /** Listed names in problem-first order. */
  items: PublicModelSummary[]
}

export type PublicModelStatusResponse = {
  success: boolean
  message?: string
  data?: Partial<PublicModelStatus>
}

/** Status filter values held in the URL. */
export type StatusFilter =
  | 'inconsistent'
  | 'pending_review'
  | 'consistent'
  | 'no_result'
  | 'relay'

/** URL search of /model-status. */
export type ModelStatusSearch = {
  q?: string
  status?: StatusFilter
  vendor?: Vendor
}

/** `data` of GET /api/fingerprints/log/entries/{index}. */
export type LogEntry = {
  index: number
  type: string
  leaf_hash: string
  canonical_json: string
  created_at: number
}

export type LogEntryResponse = {
  success: boolean
  message?: string
  data?: LogEntry
}

/** The parts of a state_change record the page shows. */
export type StateChangeRecord = {
  from: string
  to: string
  reason: string
  /** Unix seconds; 0 when absent. */
  at: number
}
