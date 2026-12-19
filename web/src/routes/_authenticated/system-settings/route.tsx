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
import { createFileRoute } from '@tanstack/react-router'

import { SystemSettings } from '@/features/system-settings'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  requireAdminPermission,
} from '@/lib/admin-permissions'

// Every page of System Settings needs option:read; the section guards of the
// pages add the permissions of single sections (billing, payment gateway, ops).
export const Route = createFileRoute('/_authenticated/system-settings')({
  beforeLoad: () =>
    requireAdminPermission(
      ADMIN_PERMISSION_RESOURCES.OPTION,
      ADMIN_PERMISSION_ACTIONS.READ
    ),
  component: SystemSettings,
})
