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
/** A user whose requests are recorded, or who still has records. */
export interface RequestDetailUser {
  user_id: number
  username: string
  enabled: boolean
  /** 0 while it is off */
  enabled_at: number
  records: number
  /** 0 without records */
  latest_at: number
}

export interface RequestDetailSummary {
  id: number
  user_id: number
  username: string
  request_id: string
  created_at: number
  method: string
  path: string
  user_agent: string
  token_id: number
  token_name: string
  /** What the client asked for; empty when unknown */
  model_name: string
  /** The last channel used; 0 when the request was refused before one */
  channel_id: number
  channel_type: number
  channel_name: string
  status_code: number
  is_stream: boolean
  duration_ms: number
  quota: number
  prompt_tokens: number
  completion_tokens: number
  /** False: the request wrote no consume log, the three numbers are 0 */
  billed: boolean
  request_type: string
  response_type: string
  /** Bytes that really passed, also when less was kept */
  request_size: number
  response_size: number
  request_truncated: boolean
  response_truncated: boolean
}

/** A record with what was sent and answered. */
export interface RequestDetail extends RequestDetailSummary {
  request: string
  response: string
}

export interface RequestDetailPage {
  items: RequestDetailSummary[]
  /** The `before` of the next page; 0 at the end */
  next: number
}

/** Names one record: its own id, or that of the request in a usage log. */
export type RequestDetailSource = { id: number } | { requestId: string }

export type JsonValue =
  | string
  | number
  | boolean
  | null
  | JsonValue[]
  | JsonObject
export type JsonObject = { [key: string]: JsonValue }
