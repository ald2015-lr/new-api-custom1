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
import type { QueryClient } from '@tanstack/react-query'

import { ROLE } from '@/lib/roles'
import { statusQueryOptions } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

/**
 * Whether a user of `role` may open the model status page: root always,
 * other users while /api/status says audits and the user page are on. The
 * server enforces the same rule on GET /api/fingerprints/models.
 */
export function canViewModelStatus(
  role: number | undefined,
  status: Record<string, unknown> | null | undefined
): boolean {
  if ((role ?? ROLE.GUEST) >= ROLE.SUPER_ADMIN) return true
  return status?.fingerprint_public_status_enabled === true
}

/**
 * The route guard's decision for the signed-in user. A stale or invalidated
 * status is refreshed first; a failed read denies access (fails closed).
 */
export async function resolveModelStatusAccess(
  queryClient: QueryClient
): Promise<boolean> {
  const role = useAuthStore.getState().auth.user?.role
  if (canViewModelStatus(role, null)) return true
  try {
    const status = await queryClient.fetchQuery(statusQueryOptions)
    return canViewModelStatus(role, status)
  } catch {
    return false
  }
}
