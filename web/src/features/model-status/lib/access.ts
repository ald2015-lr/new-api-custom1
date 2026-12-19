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

import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { statusQueryOptions } from '@/lib/status-query'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

/**
 * Whether `user` reads model audits (root, or an admin holding model_audit
 * read): such a viewer sees every site name on the model status page, while
 * the page is off for users too, and may open the model audit console.
 */
export function canReadModelAudit(user: AuthUser | null | undefined): boolean {
  return holdsAdminPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.MODEL_AUDIT,
    ADMIN_PERMISSION_ACTIONS.READ
  )
}

/**
 * Whether `user` may open the model status page: model audit readers always,
 * other users while /api/status says audits and the user page are on. The
 * server enforces the same rule on GET /api/fingerprints/models.
 */
export function canViewModelStatus(
  user: AuthUser | null | undefined,
  status: Record<string, unknown> | null | undefined
): boolean {
  if (canReadModelAudit(user)) return true
  return status?.fingerprint_public_status_enabled === true
}

/**
 * The route guard's decision for the signed-in user. A stale or invalidated
 * status is refreshed first; a failed read denies access (fails closed).
 */
export async function resolveModelStatusAccess(
  queryClient: QueryClient
): Promise<boolean> {
  const user = useAuthStore.getState().auth.user
  if (canViewModelStatus(user, null)) return true
  try {
    const status = await queryClient.fetchQuery(statusQueryOptions)
    return canViewModelStatus(user, status)
  } catch {
    return false
  }
}
