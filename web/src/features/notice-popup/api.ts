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
import { api, getSelf } from '@/lib/api'
import { readBannerNotice } from '@/lib/banner-notice'
import { requireServerSuccess } from '@/lib/server-error-message'
import type { AuthUser } from '@/stores/auth-store'

import { readNoticePopupDescriptor } from './lib/decision'
import type { NoticePopupContent, NoticePopupDescriptor } from './types'

type ApiEnvelope<T> = { success: boolean; message?: string; data: T }

/**
 * The live popup's text. `r` and `v` are ignored by the server; they give
 * each revision and text version a URL of its own, so a cache that ignores
 * `no-cache` cannot answer with an older text.
 */
export async function getNoticePopupContent(
  revision: number,
  version: string
): Promise<NoticePopupContent | null> {
  // Public, identical for everyone: drop the global no-store request header
  // so the browser can keep the response and revalidate it with its ETag.
  const res = await api.get<ApiEnvelope<NoticePopupContent | null>>(
    '/api/notice/popup',
    {
      params: { r: revision, v: version },
      headers: { 'Cache-Control': null },
    }
  )
  return requireServerSuccess(res.data).data ?? null
}

/**
 * The live popup as this node describes it now (the same descriptor as
 * `/api/status` → `notice_popup`), or null when none is live, and the banner
 * notice it shows now ('' for none). A tiny background check of open pages:
 * no error toast, and it keeps the global no-store request header (the URL
 * never changes, so nothing may keep it).
 */
export async function getLiveNotices(): Promise<{
  popup: NoticePopupDescriptor | null
  banner: string
}> {
  const res = await api.get<ApiEnvelope<unknown> & { banner?: string }>(
    '/api/notice/popup/state',
    { skipErrorHandler: true }
  )
  const { data, banner } = requireServerSuccess(res.data)
  return {
    popup: readNoticePopupDescriptor({ notice_popup: data }),
    banner: readBannerNotice({ banner }),
  }
}

/**
 * Record on the signed-in account that it closed `revision`. A background
 * request: an expired session shows no "Session expired" toast for it.
 */
export async function acknowledgeNoticePopup(
  revision: number
): Promise<{ recorded: boolean }> {
  const res = await api.post<ApiEnvelope<{ recorded: boolean }>>(
    '/api/user/notice_popup/ack',
    { revision },
    { skipErrorHandler: true }
  )
  return requireServerSuccess(res.data).data
}

/**
 * The signed-in account as the server has it now. A tab keeps the seen
 * revision it signed in with, while another device may have closed the
 * popup since.
 */
export async function getAccountSeenRevision(): Promise<{
  userId: number
  seenRevision: number | undefined
}> {
  const response = (await getSelf()) as ApiEnvelope<AuthUser>
  const user = requireServerSuccess(response).data
  return { userId: user.id, seenRevision: user.notice_popup_seen_revision }
}
