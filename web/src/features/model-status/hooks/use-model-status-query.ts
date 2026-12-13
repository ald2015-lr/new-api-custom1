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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'

import { getServerErrorStatus } from '@/lib/server-error-message'
import { STATUS_QUERY_KEY, STATUS_STORAGE_KEY } from '@/lib/status-query'

import { getModelStatus } from '../api'
import {
  MODEL_STATUS_ERROR_BACKOFF_MS,
  MODEL_STATUS_QUERY_KEY,
  MODEL_STATUS_REFRESH_MS,
} from '../constants'

/**
 * The model status list, read every minute while the page is visible.
 * Failed refreshes back off (1, 2, 4, then 5 minutes) and keep the last
 * data; a 403 means the page was turned off since the status was read: the
 * cached status is dropped so that the sidebar and the route guard read it
 * again, and polling stops.
 */
export function useModelStatusQuery() {
  const queryClient = useQueryClient()
  const failuresInRow = useRef(0)
  const query = useQuery({
    queryKey: MODEL_STATUS_QUERY_KEY,
    queryFn: async () => {
      try {
        const data = await getModelStatus()
        failuresInRow.current = 0
        return data
      } catch (error) {
        failuresInRow.current += 1
        throw error
      }
    },
    staleTime: MODEL_STATUS_REFRESH_MS,
    refetchInterval: (current) => {
      if (
        current.state.status === 'error' &&
        getServerErrorStatus(current.state.error) === 403
      ) {
        return false
      }
      const failures = failuresInRow.current
      if (failures === 0) return MODEL_STATUS_REFRESH_MS
      const backoff = MODEL_STATUS_ERROR_BACKOFF_MS
      return backoff[Math.min(failures, backoff.length) - 1]
    },
    // The page shows every failure itself, in place.
    meta: { errorToast: false, errorPage: false },
  })
  const forbidden = query.isError && getServerErrorStatus(query.error) === 403

  useEffect(() => {
    if (!forbidden) return
    try {
      window.localStorage.removeItem(STATUS_STORAGE_KEY)
    } catch {
      /* Storage may be disabled. */
    }
    void queryClient.invalidateQueries({ queryKey: STATUS_QUERY_KEY })
  }, [forbidden, queryClient])

  return { query, forbidden }
}
