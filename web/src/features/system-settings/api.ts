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
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import type {
  ClientIpDiagnostics,
  ConfirmPaymentComplianceResponse,
  FetchUpstreamRatiosRequest,
  InviteAbusePreviewParams,
  InviteAbusePreviewResponse,
  LogCleanupTask,
  MailTestConfirmation,
  PublishNoticePopupResponse,
  SystemOptionsResponse,
  SystemTaskListResponse,
  SystemTaskFilters,
  SystemTaskResponse,
  UpdateOptionRequest,
  UpdateOptionResponse,
  UpdatePasskeyDomainsRequest,
  UpdatePasskeyDomainsResponse,
  UploadNoticeImageResponse,
  UpstreamChannelsResponse,
  UpstreamRatiosResponse,
} from './types'

export async function getSystemOptions() {
  const res = await api.get<SystemOptionsResponse>('/api/option/')
  return res.data
}

/**
 * Several options are saved with one request, all of them or none. `mailTest`
 * is the code of the test email that the server answered the request with.
 */
export async function updateSystemOption(
  request: UpdateOptionRequest | UpdateOptionRequest[],
  mailTest?: MailTestConfirmation
) {
  const options = Array.isArray(request) ? request : [request]
  const res = await api.put<UpdateOptionResponse>('/api/option/', {
    ...(options.length === 1 ? options[0] : { options }),
    ...(mailTest ? { mail_test: mailTest } : {}),
  })
  return res.data
}

/**
 * Save the invite abuse rule's changed options in one request; the server
 * saves all of them or none.
 */
export async function updateInviteAbuseOptions(
  options: Record<string, UpdateOptionRequest['value']>
) {
  const res = await api.put<UpdateOptionResponse>('/api/option/invite_abuse', {
    options,
  })
  return res.data
}

/**
 * Save the invite commission's changed options in one request; the server
 * saves all of them or none.
 */
export async function updateInviteCommissionOptions(
  options: Record<string, UpdateOptionRequest['value']>
) {
  const res = await api.put<UpdateOptionResponse>(
    '/api/option/invite_commission',
    { options }
  )
  return res.data
}

/**
 * Save the empty response refund's changed options in one request; the server
 * saves all of them or none.
 */
export async function updateEmptyRefundOptions(
  options: Record<string, UpdateOptionRequest['value']>
) {
  const res = await api.put<UpdateOptionResponse>('/api/option/empty_refund', {
    options,
  })
  return res.data
}

/**
 * Save the Model Square display options the card changed in one request; the
 * server saves all of them or none.
 */
export async function updateModelSquareOptions(
  options: Record<string, UpdateOptionRequest['value']>
) {
  const res = await api.put<UpdateOptionResponse>('/api/option/model_square', {
    options,
  })
  return res.data
}

/**
 * Save the notice text and show it as a popup once more to everyone, even
 * people who closed an earlier one.
 */
export async function publishNoticePopup(notice: string) {
  const res = await api.post<PublishNoticePopupResponse>(
    '/api/option/notice/popup',
    { notice }
  )
  return res.data
}

/**
 * Show a saved announcement, as it is saved now, as the popup once more to
 * everyone. The System Notice text is left as it is. `expectedContent` is
 * the content the admin confirmed: the server refuses the publish when the
 * announcement saved under that id has other content (a page behind the
 * database).
 */
export async function publishAnnouncementPopup(
  announcementId: number,
  expectedContent: string
) {
  const res = await api.post<PublishNoticePopupResponse>(
    '/api/option/notice/popup',
    { announcement_id: announcementId, expected_content: expectedContent }
  )
  return res.data
}

/** Upload an image for the notice; the body is the raw image bytes. */
export async function uploadNoticeImage(blob: Blob) {
  const res = await api.post<UploadNoticeImageResponse>(
    '/api/option/notice/image',
    blob,
    { headers: { 'Content-Type': blob.type || 'application/octet-stream' } }
  )
  return res.data
}

export async function updatePasskeyDomains(
  request: UpdatePasskeyDomainsRequest
) {
  const res = await api.put<UpdatePasskeyDomainsResponse>(
    '/api/option/passkey/domains',
    request,
    {
      validateStatus: (status) =>
        (status >= 200 && status < 300) || status === 409,
    }
  )
  return res.data
}

/**
 * The address the server resolves for the current admin, used to check the
 * reverse proxy setup before turning on the registration IP limit.
 */
export async function getClientIpDiagnostics(): Promise<ClientIpDiagnostics> {
  const res = await api.get('/api/option/client_ip')
  const body = requireServerSuccess(res.data) as Record<string, unknown>
  // Read the usual { success, data } envelope and a bare object alike.
  const payload =
    body.data && typeof body.data === 'object'
      ? (body.data as Record<string, unknown>)
      : body
  return {
    ip: typeof payload.ip === 'string' ? payload.ip : '',
    trusted_proxies_configured: payload.trusted_proxies_configured === true,
    // Older servers leave it out.
    trusted_proxies_catch_all: payload.trusted_proxies_catch_all === true,
  }
}

/** Count who the invite abuse rule would disable with these unsaved values. */
export async function previewInviteAbuseBan(params: InviteAbusePreviewParams) {
  const res = await api.get<InviteAbusePreviewResponse>(
    '/api/user/invite_abuse/preview',
    { params, disableDuplicate: true }
  )
  return res.data
}

export async function confirmPaymentCompliance() {
  const res = await api.post<ConfirmPaymentComplianceResponse>(
    '/api/option/payment_compliance',
    { confirmed: true }
  )
  return res.data
}

export async function startLogCleanupTask(targetTimestamp: number) {
  const res = await api.post<SystemTaskResponse<LogCleanupTask>>(
    '/api/system-task/log-cleanup',
    null,
    {
      params: { target_timestamp: targetTimestamp },
    }
  )
  return res.data
}

export async function getCurrentLogCleanupTask() {
  const res = await api.get<SystemTaskResponse<LogCleanupTask | null>>(
    '/api/system-task/current',
    {
      params: { type: 'log_cleanup' },
    }
  )
  return res.data
}

export async function getSystemTask(taskId: string) {
  const res = await api.get<SystemTaskResponse<LogCleanupTask>>(
    `/api/system-task/${taskId}`
  )
  return res.data
}

export async function listSystemTasks(
  limit = 20,
  filters: SystemTaskFilters = {}
) {
  const res = await api.get<SystemTaskListResponse>('/api/system-task/list', {
    params: { limit, ...filters },
  })
  return res.data
}

export async function resetModelRatios() {
  const res = await api.post<UpdateOptionResponse>(
    '/api/option/rest_model_ratio'
  )
  return res.data
}

export async function getUpstreamChannels() {
  const res = await api.get<UpstreamChannelsResponse>(
    '/api/ratio_sync/channels'
  )
  return res.data
}

export async function fetchUpstreamRatios(request: FetchUpstreamRatiosRequest) {
  const res = await api.post<UpstreamRatiosResponse>(
    '/api/ratio_sync/fetch',
    request
  )
  return res.data
}
