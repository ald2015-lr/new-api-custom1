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
import type { StatusData } from '@/lib/status-query'

import type {
  NoticePopupAckRecord,
  NoticePopupDecision,
  NoticePopupDescriptor,
} from '../types'
import {
  ackRecordUserRevision,
  isSameAckRecord,
  withUserRevision,
} from './ack-storage'

// Routes where the popup never opens: sign-in and setup flows, OAuth
// callbacks, error pages, the full-screen chat link page, and System
// Settings, so the notice editor is never interrupted.
const SUPPRESSED_ROUTE_IDS = new Set([
  '/(auth)',
  '/setup/',
  '/oauth/$provider',
  '/_authenticated/oauth/plugin/$key/callback',
  '/_authenticated/system-settings',
  '/_authenticated/chat2link',
  '/_authenticated/errors/$error',
])

/** The live popup from a network-fetched `/api/status`, or null. */
export function readNoticePopupDescriptor(
  status: StatusData | null | undefined
): NoticePopupDescriptor | null {
  const raw = status?.notice_popup
  if (typeof raw !== 'object' || raw === null) return null
  const descriptor = raw as Record<string, unknown>
  const revision = descriptor.revision
  const publishedAt = descriptor.published_at
  const version = descriptor.version
  if (
    typeof revision !== 'number' ||
    !Number.isSafeInteger(revision) ||
    revision <= 0
  ) {
    return null
  }
  if (typeof publishedAt !== 'number' || !Number.isFinite(publishedAt)) {
    return null
  }
  if (typeof version !== 'string' || version === '') return null
  return { revision, publishedAt, version }
}

/** Whether any of the matched route ids is one where the popup never opens. */
export function isNoticePopupSuppressed(routeIds: readonly string[]): boolean {
  return routeIds.some(
    (routeId) =>
      SUPPRESSED_ROUTE_IDS.has(routeId) || routeId.startsWith('/(errors)/')
  )
}

type NoticePopupDecisionInput = {
  descriptor: NoticePopupDescriptor | null
  user: { id: number; seenRevision: number } | null
  record: NoticePopupAckRecord
  suppressed: boolean
}

/**
 * What to do about the live popup for this visitor (rows D0–D8; the first
 * match wins). Revisions are compared for equality only.
 */
export function decideNoticePopup(
  input: NoticePopupDecisionInput
): NoticePopupDecision {
  if (!input.descriptor) return { kind: 'none' }
  const revision = input.descriptor.revision
  const record = input.record

  if (!input.user) {
    if (record.browser === revision || input.suppressed) return { kind: 'none' }
    return { kind: 'show' }
  }

  const userId = input.user.id
  // A pending anonymous close of this revision is consumed by the first
  // account that signs in; an older pending one is left alone.
  const pending = record.pending === revision ? 0 : record.pending

  if (input.user.seenRevision === revision) {
    const next = withUserRevision(
      { ...record, browser: revision, pending },
      userId,
      revision
    )
    return isSameAckRecord(next, record)
      ? { kind: 'none' }
      : { kind: 'record', record: next }
  }
  if (ackRecordUserRevision(record, userId) === revision) {
    return { kind: 'sync', record: { ...record, browser: revision, pending } }
  }
  if (record.pending === revision) {
    return {
      kind: 'sync',
      record: withUserRevision(
        { ...record, browser: revision, pending: 0 },
        userId,
        revision
      ),
    }
  }
  if (input.suppressed) return { kind: 'none' }
  return { kind: 'show' }
}
