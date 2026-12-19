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
import z from 'zod'

import { ModelAudit } from '@/features/model-audit'
import {
  MODEL_AUDIT_DEFAULT_SECTION,
  MODEL_AUDIT_SECTION_IDS,
} from '@/features/model-audit/section-meta'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  requireAdminPermission,
} from '@/lib/admin-permissions'

const modelAuditSearchSchema = z.object({
  rKind: z.string().optional().catch(''),
  rModel: z.string().optional().catch(''),
  rPage: z.number().optional().catch(1),
  rPageSize: z.number().optional().catch(20),
  aModel: z.string().optional().catch(''),
  aDetector: z.string().optional().catch(''),
  aPage: z.number().optional().catch(1),
  aPageSize: z.number().optional().catch(20),
  iPage: z.number().optional().catch(1),
  iPageSize: z.number().optional().catch(20),
  qTarget: z.number().optional().catch(undefined),
  qPage: z.number().optional().catch(1),
  qPageSize: z.number().optional().catch(20),
})

export const Route = createFileRoute('/_authenticated/model-audit/$section')({
  beforeLoad: ({ params }) => {
    requireAdminPermission(
      ADMIN_PERMISSION_RESOURCES.MODEL_AUDIT,
      ADMIN_PERMISSION_ACTIONS.READ
    )

    const validSections = MODEL_AUDIT_SECTION_IDS as readonly string[]
    if (!validSections.includes(params.section)) {
      throw redirect({
        to: '/model-audit/$section',
        params: { section: MODEL_AUDIT_DEFAULT_SECTION },
      })
    }
  },
  validateSearch: modelAuditSearchSchema,
  component: ModelAudit,
})
