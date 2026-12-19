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
import { useLocation } from '@tanstack/react-router'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { resolveSidebarView } from '@/components/layout/lib/sidebar-view-registry'
import type {
  NavGroup,
  NavItem,
  ResolvedSidebarView,
  SidebarBadges,
} from '@/components/layout/types'
import { useModelPricingIssueBadge } from '@/features/system-settings/models/pricing-issues'
import { hasPermission } from '@/lib/admin-permissions'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import { useSidebarConfig } from './use-sidebar-config'
import { useSidebarData } from './use-sidebar-data'

/** Sentinel key used for the root navigation in animation `key=` props */
const ROOT_VIEW_KEY = '__root'

/** Whether `user` meets an entry's `requiredRole` and `requiredPermission`. */
function canSeeNavEntry(
  entry: Pick<NavItem, 'requiredRole' | 'requiredPermission'>,
  user: AuthUser | null
): boolean {
  const role = user?.role ?? ROLE.GUEST
  if (entry.requiredRole !== undefined && role < entry.requiredRole) {
    return false
  }
  return (
    entry.requiredPermission === undefined ||
    hasPermission(
      user,
      entry.requiredPermission.resource,
      entry.requiredPermission.action
    )
  )
}

/**
 * The entries of `groups` that `user` may see: sub-items are filtered too,
 * and a collapsible left without a sub-item is dropped with them.
 */
function visibleNavGroups(
  groups: NavGroup[],
  user: AuthUser | null
): NavGroup[] {
  return groups.map((group) => {
    const items = group.items.flatMap((item): NavItem[] => {
      if (!canSeeNavEntry(item, user)) return []
      if (!item.items) return [item]
      const subItems = item.items.filter((sub) => canSeeNavEntry(sub, user))
      if (subItems.length === 0) return []
      return subItems.length === item.items.length
        ? [item]
        : [{ ...item, items: subItems }]
    })
    const unchanged =
      items.length === group.items.length &&
      items.every((item, index) => item === group.items[index])
    return unchanged ? group : { ...group, items }
  })
}

/**
 * Resolve the active sidebar view for the current location.
 *
 * - Returns the matching nested {@link SidebarView} (with its nav
 *   groups) when the URL belongs to a registered drill-in workspace,
 *   narrowed by the per-item and per-sub-item `requiredRole` and
 *   `requiredPermission` (System Settings sections such as the payment
 *   gateway need a permission beyond the page's).
 * - Otherwise returns the root navigation, narrowed by:
 *     · admin-only group visibility (role-based);
 *     · per-item `requiredRole` and `requiredPermission`;
 *     · `useSidebarConfig` (admin × user `sidebar_modules` overlay).
 *
 * Nested views are intentionally NOT passed through `useSidebarConfig`
 * — those filters target known dashboard URLs only. The route guards
 * enforce the same permissions (`beforeLoad` redirects).
 */
export function useSidebarView(): ResolvedSidebarView {
  const { t } = useTranslation()
  const pathname = useLocation({ select: (l) => l.pathname })
  const user = useAuthStore((s) => s.auth.user)
  const modelPricingBadge = useModelPricingIssueBadge()
  const badges: SidebarBadges = { modelPricing: modelPricingBadge }
  const rootSidebarData = useSidebarData(badges)
  const configFilteredRoot = useSidebarConfig(rootSidebarData.navGroups)

  const rootNavGroups = useMemo<NavGroup[]>(() => {
    const isAdmin = (user?.role ?? ROLE.GUEST) >= ROLE.ADMIN
    return visibleNavGroups(
      configFilteredRoot.filter((group) =>
        group.id === 'admin' ? isAdmin : true
      ),
      user
    )
  }, [configFilteredRoot, user])

  const view = resolveSidebarView(pathname)

  if (view) {
    return {
      key: view.id,
      view,
      navGroups: visibleNavGroups(view.getNavGroups(t, badges), user),
    }
  }

  return {
    key: ROOT_VIEW_KEY,
    view: null,
    navGroups: rootNavGroups,
  }
}
