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
import { NOTICE_POPUP_ACK_STORAGE_KEY } from '../constants'
import type { NoticePopupAckRecord } from '../types'

// Accounts remembered per browser; the oldest is dropped first.
const MAX_REMEMBERED_USERS = 20

function emptyAckRecord(): NoticePopupAckRecord {
  return { v: 1, browser: 0, pending: 0, users: [] }
}

function isRevision(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}

/**
 * This browser's record of closed popups. A missing, unreadable or foreign
 * value, or storage that throws, reads as an empty record.
 */
export function readAckRecord(): NoticePopupAckRecord {
  try {
    const raw = window.localStorage.getItem(NOTICE_POPUP_ACK_STORAGE_KEY)
    if (!raw) return emptyAckRecord()
    const parsed: unknown = JSON.parse(raw)
    if (typeof parsed !== 'object' || parsed === null) return emptyAckRecord()
    const record = parsed as Record<string, unknown>
    const users = record.users
    if (
      record.v !== 1 ||
      !isRevision(record.browser) ||
      !isRevision(record.pending) ||
      !Array.isArray(users) ||
      !users.every(
        (pair) =>
          Array.isArray(pair) &&
          pair.length === 2 &&
          isRevision(pair[0]) &&
          isRevision(pair[1])
      )
    ) {
      return emptyAckRecord()
    }
    return {
      v: 1,
      browser: record.browser,
      pending: record.pending,
      users: (users as Array<[number, number]>).slice(-MAX_REMEMBERED_USERS),
    }
  } catch {
    return emptyAckRecord()
  }
}

/** Save the record; storage errors are ignored. */
export function writeAckRecord(record: NoticePopupAckRecord): void {
  try {
    window.localStorage.setItem(
      NOTICE_POPUP_ACK_STORAGE_KEY,
      JSON.stringify(record)
    )
  } catch {
    /* Storage can be unavailable or full; signed-in users rely on the server. */
  }
}

/** The revision this browser recorded for `userId`, 0 when none. */
export function ackRecordUserRevision(
  record: NoticePopupAckRecord,
  userId: number
): number {
  return record.users.find(([id]) => id === userId)?.[1] ?? 0
}

/** The record with `userId` moved to the end holding `revision`. */
export function withUserRevision(
  record: NoticePopupAckRecord,
  userId: number,
  revision: number
): NoticePopupAckRecord {
  const users: Array<[number, number]> = [
    ...record.users.filter(([id]) => id !== userId),
    [userId, revision],
  ]
  return { ...record, users: users.slice(-MAX_REMEMBERED_USERS) }
}

/** Whether two records hold the same values (writing one over the other changes nothing). */
export function isSameAckRecord(
  a: NoticePopupAckRecord,
  b: NoticePopupAckRecord
): boolean {
  return (
    a.browser === b.browser &&
    a.pending === b.pending &&
    a.users.length === b.users.length &&
    a.users.every(
      ([id, revision], index) =>
        b.users[index][0] === id && b.users[index][1] === revision
    )
  )
}
