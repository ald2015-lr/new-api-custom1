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

import { ContentSettings } from '@/features/system-settings/content'
import { resolveContentSection } from '@/features/system-settings/content/section-meta'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute(
  '/_authenticated/system-settings/content/$section'
)({
  beforeLoad: ({ params }) => {
    const section = resolveContentSection(
      params.section,
      useAuthStore.getState().auth.user
    )
    if (section === null) throw redirect({ to: '/system-settings/site' })
    if (section !== params.section) {
      throw redirect({
        to: '/system-settings/content/$section',
        params: { section },
      })
    }
  },
  component: ContentSettings,
})
