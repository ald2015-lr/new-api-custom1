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
import { createFileRoute, redirect } from '@tanstack/react-router'

import { MODEL_AUDIT_DEFAULT_SECTION } from '@/features/model-audit/section-meta'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  requireAdminPermission,
} from '@/lib/admin-permissions'

export const Route = createFileRoute('/_authenticated/model-audit/')({
  beforeLoad: () => {
    requireAdminPermission(
      ADMIN_PERMISSION_RESOURCES.MODEL_AUDIT,
      ADMIN_PERMISSION_ACTIONS.READ
    )

    throw redirect({
      to: '/model-audit/$section',
      params: { section: MODEL_AUDIT_DEFAULT_SECTION },
    })
  },
})
