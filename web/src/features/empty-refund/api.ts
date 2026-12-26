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
  AllRefundsPage,
  RefundFilter,
  RefundLog,
  RefundOverview,
  RefundPage,
  RefundRecord,
  RefundRequest,
  RefundResult,
  RefundScan,
  RefundSummary,
} from './types'

type ApiResponse<T> = { success: boolean; message: string; data: T }

/** The user's limits and what they got back so far. */
export async function getRefundSummary(): Promise<RefundSummary> {
  const res = await api.get<ApiResponse<RefundSummary>>(
    '/api/user/empty_refund',
    { askAgainWhenSlow: true }
  )
  return requireServerSuccess(res.data).data
}

/** Search the last `days` days; every search counts against a rate limit. */
export async function scanEmptyRefund(days: number): Promise<RefundScan> {
  const res = await api.get<ApiResponse<RefundScan>>(
    '/api/user/empty_refund/scan',
    { params: { days } }
  )
  return requireServerSuccess(res.data).data
}

/**
 * Refund what a scan found. When it is not worth `expected_quota` any more,
 * nothing is refunded and the answer holds the new scan.
 */
export async function createEmptyRefund(
  request: RefundRequest
): Promise<RefundResult> {
  const res = await api.post<ApiResponse<RefundResult>>(
    '/api/user/empty_refund',
    request
  )
  return requireServerSuccess(res.data).data
}

/** The user's own refunds, newest first. */
export async function listOwnRefunds(
  page: number,
  pageSize: number
): Promise<RefundPage<RefundRecord>> {
  const res = await api.get<ApiResponse<RefundPage<RefundRecord>>>(
    '/api/user/empty_refund/history',
    { params: { p: page, page_size: pageSize }, askAgainWhenSlow: true }
  )
  return requireServerSuccess(res.data).data
}

/** The requests of one of the user's own refunds. */
export async function listOwnRefundLogs(
  refundId: number,
  page: number,
  pageSize: number
): Promise<RefundPage<RefundLog>> {
  const res = await api.get<ApiResponse<RefundPage<RefundLog>>>(
    `/api/user/empty_refund/history/${refundId}`,
    { params: { p: page, page_size: pageSize } }
  )
  return requireServerSuccess(res.data).data
}

/** Everyone's refunds that match the filter, newest first. */
export async function listAllRefunds(
  filter: RefundFilter,
  page: number,
  pageSize: number
): Promise<AllRefundsPage> {
  const user = filter.userId
    ? { user_id: filter.userId }
    : { keyword: filter.keyword }
  const res = await api.get<ApiResponse<AllRefundsPage>>('/api/empty_refund/', {
    params: {
      ...user,
      source: filter.source,
      days: filter.days,
      p: page,
      page_size: pageSize,
    },
  })
  return requireServerSuccess(res.data).data
}

/** The requests of any user's refund. */
export async function listAnyRefundLogs(
  refundId: number,
  page: number,
  pageSize: number
): Promise<RefundPage<RefundLog>> {
  const res = await api.get<ApiResponse<RefundPage<RefundLog>>>(
    `/api/empty_refund/${refundId}/logs`,
    { params: { p: page, page_size: pageSize } }
  )
  return requireServerSuccess(res.data).data
}

export async function getRefundOverview(): Promise<RefundOverview> {
  const res = await api.get<ApiResponse<RefundOverview>>(
    '/api/empty_refund/overview'
  )
  return requireServerSuccess(res.data).data
}

/** Take a refund back from the user's balance, or disable its unused code. */
export async function revokeRefund(refundId: number): Promise<void> {
  const res = await api.post<ApiResponse<null>>(
    `/api/empty_refund/${refundId}/revoke`
  )
  requireServerSuccess(res.data)
}
