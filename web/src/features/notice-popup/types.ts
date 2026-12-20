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
/** The live popup as `/api/status` describes it. */
export type NoticePopupDescriptor = {
  revision: number
  /** Unix seconds of the publish. */
  publishedAt: number
  /** Hash of the notice text the revision shows. */
  version: string
}

/** `GET /api/notice/popup` data. */
export type NoticePopupContent = {
  revision: number
  published_at: number
  version: string
  content: string
  /**
   * 'notice' for the System Notice, 'announcement' for a snapshot of a
   * console announcement; absent from servers older than announcement
   * popups, which only show the Notice.
   */
  source?: string
}

/**
 * What this browser remembers about closed popups. The decision compares
 * revisions for equality only; an open page also reads a larger `browser`
 * as a newer revision closed in another tab.
 */
export type NoticePopupAckRecord = {
  v: 1
  /** Revision closed in this browser, by anyone. */
  browser: number
  /** Revision closed here while signed out, waiting for the first sign-in. */
  pending: number
  /** [user id, revision] pairs, most recent last (an array keeps the order). */
  users: Array<[number, number]>
}

export type NoticePopupDecision =
  | { kind: 'none' }
  | { kind: 'show' }
  | { kind: 'record'; record: NoticePopupAckRecord }
  | { kind: 'sync'; record: NoticePopupAckRecord }
