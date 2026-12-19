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
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { useAuthStore } from '@/stores/auth-store'

/**
 * Whether the viewer may change model audits (model_audit:write). Viewing
 * needs model_audit:read; without the write cell the settings stay read-only
 * and the server refuses every change anyway.
 */
export function useCanWriteModelAudit() {
  const user = useAuthStore((s) => s.auth.user)
  return holdsAdminPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.MODEL_AUDIT,
    ADMIN_PERMISSION_ACTIONS.WRITE
  )
}
