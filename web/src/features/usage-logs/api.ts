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
import { api, getFreshAuthHeaders, type ApiRequestConfig } from '@/lib/api'
import {
  isSameAuthUserId,
  readAuthUserId,
  reportResponseUserMismatch,
} from '@/lib/response-identity'
import { createServerError } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import type { UsageLog } from './data/schema'
import { buildQueryParams } from './lib/query-params'
import { parseTaskArtifactsResponse } from './lib/task-artifacts'
import type {
  GetLogsParams,
  GetLogsResponse,
  GetLogStatsParams,
  GetLogStatsResponse,
  GetMidjourneyLogsParams,
  GetTaskLogsParams,
  RejectTexts,
  TaskArtifactsResponse,
  UserInfo,
} from './types'

// ============================================================================
// Generic API Helpers
// ============================================================================

type LogCollection = 'log' | 'mj' | 'task'

/**
 * Admin list URL of each log collection. The server registers /api/log/ and
 * /api/mj/ with the trailing slash (the bare path costs a redirect round
 * trip); /api/task is registered without it and must stay so.
 */
const ADMIN_LIST_PATHS: Record<LogCollection, string> = {
  log: '/api/log/',
  mj: '/api/mj/',
  task: '/api/task',
}

/** Base of the collection's sub-resources (stat, export). */
function buildApiPath(collection: LogCollection, isAdmin: boolean): string {
  return isAdmin ? `/api/${collection}` : `/api/${collection}/self`
}

/** URL of a page of logs: the admin list, or the user's own logs. */
function buildLogsListPath(
  collection: LogCollection,
  isAdmin: boolean
): string {
  return isAdmin
    ? ADMIN_LIST_PATHS[collection]
    : buildApiPath(collection, isAdmin)
}

async function fetchLogs<T>(
  collection: LogCollection,
  params: T,
  isAdmin: boolean,
  signal?: AbortSignal
): Promise<GetLogsResponse> {
  const paramRecord = params as unknown as Record<string, unknown>
  const queryParams = buildQueryParams({
    p: paramRecord.p || 1,
    page_size: paramRecord.page_size || 20,
    ...params,
  })
  const path = buildLogsListPath(collection, isAdmin)
  const res = await api.get(`${path}?${queryParams}`, {
    // Counting takes its time.
    askAgainWhenSlow: !queryParams.has('count'),
    // Nobody else may wait for a read that this caller can give up.
    ...(signal ? { signal, disableDuplicate: true } : {}),
  })
  return res.data
}

async function fetchLogStats<T>(
  collection: LogCollection,
  params: T,
  isAdmin: boolean,
  signal?: AbortSignal
): Promise<GetLogStatsResponse> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const path = buildApiPath(collection, isAdmin)
  const res = await api.get(
    `${path}/stat?${queryParams}`,
    signal ? { signal, disableDuplicate: true } : undefined
  )
  return res.data
}

// ============================================================================
// Common Log APIs
// ============================================================================

export const getAllLogs = (params: GetLogsParams = {}, signal?: AbortSignal) =>
  fetchLogs('log', params, true, signal)

export const getUserLogs = (
  params: Omit<GetLogsParams, 'username' | 'channel'> = {},
  signal?: AbortSignal
) => fetchLogs('log', params, false, signal)

export const getLogStats = (
  params: GetLogStatsParams = {},
  signal?: AbortSignal
) => fetchLogStats('log', params, true, signal)

export const getUserLogStats = (
  params: Omit<GetLogStatsParams, 'username' | 'channel'> = {},
  signal?: AbortSignal
) => fetchLogStats('log', params, false, signal)

/**
 * Stream the logs matching params, newest first. The server sends one JSON
 * log per line and ends with an API response object; a stream that ends
 * without a successful one is a failed export. Resolves with the log count and
 * the administrator's texts for reject codes, if any.
 */
export async function exportLogs(
  params: GetLogsParams,
  isAdmin: boolean,
  options: { signal: AbortSignal; onLog: (log: UsageLog) => void }
): Promise<{ count: number; rejectTexts?: RejectTexts }> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const response = await fetch(
    `${buildApiPath('log', isAdmin)}/export?${queryParams}`,
    {
      credentials: 'include',
      headers: await getFreshAuthHeaders(),
      signal: options.signal,
    }
  )
  // fetch bypasses the axios interceptor: check the echoed user before
  // reading a body that a shared cache may have stored for someone else.
  const echoed = readAuthUserId(response.headers)
  const me = useAuthStore.getState().auth.user?.id
  if (
    echoed !== undefined &&
    me !== undefined &&
    !isSameAuthUserId(echoed, me)
  ) {
    throw reportResponseUserMismatch()
  }
  if (!response.ok || !response.body) {
    const body: unknown = await response.json().catch(() => null)
    throw createServerError(body ?? { status: response.status })
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let result: {
    success?: unknown
    data?: { count?: number; reject_texts?: RejectTexts }
  } | null = null
  for (;;) {
    const { done, value } = await reader.read()
    buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
    const lines = buffer.split('\n')
    buffer = done ? '' : (lines.pop() ?? '')
    for (const line of lines) {
      if (!line.trim()) continue
      let parsed
      try {
        parsed = JSON.parse(line)
      } catch {
        throw createServerError(null)
      }
      if (typeof parsed.success === 'boolean') result = parsed
      else options.onLog(parsed as UsageLog)
    }
    if (done) break
  }
  if (result?.success !== true) {
    throw createServerError(result)
  }
  return {
    count: result.data?.count ?? 0,
    rejectTexts: result.data?.reject_texts,
  }
}

export async function getUserInfo(
  userId: number
): Promise<{ success: boolean; message?: string; data?: UserInfo }> {
  const res = await api.get(`/api/user/${userId}`)
  return res.data
}

// ============================================================================
// MjProxy (Drawing) Logs API
// ============================================================================

export const getAllMidjourneyLogs = (
  params: GetMidjourneyLogsParams,
  signal?: AbortSignal
) => fetchLogs('mj', params, true, signal)

export const getUserMidjourneyLogs = (
  params: GetMidjourneyLogsParams,
  signal?: AbortSignal
) => fetchLogs('mj', params, false, signal)

// ============================================================================
// Task Logs API
// ============================================================================

export const getAllTaskLogs = (
  params: GetTaskLogsParams,
  signal?: AbortSignal
) => fetchLogs('task', params, true, signal)

export const getUserTaskLogs = (
  params: GetTaskLogsParams,
  signal?: AbortSignal
) => fetchLogs('task', params, false, signal)

const taskArtifactRequestConfig = {
  skipBusinessError: true,
  skipErrorHandler: true,
} satisfies ApiRequestConfig

export async function getTaskArtifacts(taskId: string) {
  const response = await api.get<TaskArtifactsResponse>(
    `/api/task/${encodeURIComponent(taskId)}/artifacts`,
    taskArtifactRequestConfig
  )
  return parseTaskArtifactsResponse(response.data)
}
