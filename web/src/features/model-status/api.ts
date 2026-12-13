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
  LogEntry,
  LogEntryResponse,
  PublicModelStatus,
  PublicModelStatusResponse,
} from './types'

/**
 * The public states of the site names the signed-in user can call. Root
 * always gets an answer; other users get a 403 while the page is off.
 * Members an older server does not send get their neutral defaults.
 */
export async function getModelStatus(): Promise<PublicModelStatus> {
  const res = await api.get<PublicModelStatusResponse>(
    '/api/fingerprints/models'
  )
  const data = requireServerSuccess(res.data).data
  return {
    generated_at: data?.generated_at ?? 0,
    fresh_days: data?.fresh_days ?? 0,
    public_log: data?.public_log === true,
    log_anchored: data?.log_anchored === true,
    items: data?.items ?? [],
  }
}

/** The path of one transparency log record, as anyone may read it. */
export function logEntryPath(index: number): string {
  return `/api/fingerprints/log/entries/${index}`
}

/** One transparency log record. */
export async function getLogEntry(index: number): Promise<LogEntry> {
  const res = await api.get<LogEntryResponse>(logEntryPath(index))
  const data = requireServerSuccess(res.data).data
  if (!data) throw new Error('The record could not be loaded')
  return data
}
