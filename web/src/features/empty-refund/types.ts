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
/** Refunds that were not taken back, summed. */
export type RefundTotals = {
  user_count: number
  refund_count: number
  /** The refunded requests. */
  log_count: number
  quota: number
}

export type RefundSummary = {
  /** How many days back a user can search. */
  max_days: number
  /** Unix time; earlier requests are never refunded. */
  start_time: number
  /** Quota per user and Beijing day. */
  daily_limit: number
  refund_refused: boolean
  refund_aborted: boolean
  today: RefundTotals
  total: RefundTotals
}

/** One request without output. */
export type RefundLog = {
  /** '' in logs of old versions. */
  request_id: string
  log_time: number
  model_name: string
  prompt_tokens: number
  quota: number
}

/**
 * ok: part of the refund; deferred: does not fit into the rest of today's
 * limit; too_large: costs more than a whole day's limit.
 */
export type RefundState = 'ok' | 'deferred' | 'too_large'

export type RefundScanItem = RefundLog & { state: RefundState }

/** What a user can have refunded now. */
export type RefundScan = {
  /** The times of the requests looked at; the refund sends both back. */
  since: number
  until: number
  daily_limit: number
  /** What is left of today's limit before this refund. */
  remaining: number
  /** What the refund pays, for `count` requests. */
  quota: number
  count: number
  deferred_count: number
  too_large_count: number
  /** Charged requests without output that are not refunded, by reason. */
  skipped: Record<string, number>
  /** More requests exist than one search covers. */
  truncated: boolean
  /** Newest first, at most 500. */
  items: RefundScanItem[]
}

export type RefundRequest = {
  since: number
  until: number
  /** The sum the user confirmed. */
  expected_quota: number
}

export type RefundRecord = {
  id: number
  user_id: number
  status: 'granted' | 'revoked'
  quota: number
  log_count: number
  created_at: number
  revoked_at: number
  /** In the administrator's list only, and not for a user who is gone. */
  username?: string
  /** Paid by the old refund site with a redemption code. */
  imported: boolean
  /** That code, for its owner only. */
  code?: string
  /** Nobody redeemed the code yet and it is still valid. */
  code_usable?: boolean
}

/** Either the refund, or the new scan when it is another sum by now. */
export type RefundResult = {
  refund: Omit<RefundRecord, 'imported'> | null
  scan: RefundScan | null
}

export type RefundTopUser = {
  user_id: number
  username: string
  refund_count: number
  log_count: number
  quota: number
}

export type RefundOverview = {
  today: RefundTotals
  total: RefundTotals
  top_users: RefundTopUser[]
}

export type RefundPage<T> = {
  page: number
  page_size: number
  total: number
  items: T[]
}
