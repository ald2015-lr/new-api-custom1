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
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

import type {
  RequestDetail,
  RequestDetailPage,
  RequestDetailSource,
  RequestDetailUser,
} from './types'

/** Every answer carries data; one without it is a failure. */
function answerData<T>(response: { data: { data?: T } }): T {
  const { data } = requireServerSuccess(response.data)
  if (data === undefined || data === null) throw createServerError(null)
  return data
}

/** The users whose requests are recorded or who still have records. */
export async function getRequestDetailUsers(
  signal?: AbortSignal
): Promise<RequestDetailUser[]> {
  return answerData(
    await api.get('/api/request_details/users', {
      signal,
      disableDuplicate: true,
    })
  )
}

/** Root only. */
export async function setRequestDetailEnabled(
  userId: number,
  enabled: boolean
): Promise<RequestDetailUser> {
  return answerData(
    await api.put(`/api/request_details/users/${userId}`, { enabled })
  )
}

/** Root only. Deletes what was recorded and leaves the switch as it is. */
export async function deleteRequestDetails(
  userId: number
): Promise<{ deleted: number }> {
  return answerData(
    await api.post(`/api/request_details/users/${userId}/records/delete`)
  )
}

export async function getRequestDetails(
  params: {
    user_id: number
    /** The id of the last record of the page before; 0 for the first page */
    before: number
    /** Part of a model name */
    model: string
    status: '' | 'error'
  },
  signal?: AbortSignal
): Promise<RequestDetailPage> {
  return answerData(
    await api.get('/api/request_details', {
      params: { ...params, limit: 50 },
      signal,
      disableDuplicate: true,
    })
  )
}

export async function getRequestDetail(
  source: RequestDetailSource,
  signal?: AbortSignal
): Promise<RequestDetail> {
  const name =
    'id' in source
      ? source.id
      : `by_request/${encodeURIComponent(source.requestId)}`
  return answerData(
    await api.get(`/api/request_details/${name}`, {
      signal,
      disableDuplicate: true,
    })
  )
}
