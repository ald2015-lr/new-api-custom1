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
/* eslint-disable react-refresh/only-export-components */
import { createContext, useContext, useState, type ReactNode } from 'react'

import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  canSeeSiteTotals,
  hasPermission,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import type { ChannelAffinityInfo } from '../types'

export type LogsViewScope = 'all' | 'self'
export type LogsViewAccess = 'self' | 'admin' | 'root'

/**
 * The tier of the logs `user` reads in `viewScope`. The 'root' tier adds the
 * upstream diagnostics (root_info) the server sends to root and to admins
 * holding ops:read.
 */
export function resolveLogsViewAccess(
  user: AuthUser | null | undefined,
  viewScope: LogsViewScope
): LogsViewAccess {
  if (viewScope !== 'all' || (user?.role ?? ROLE.GUEST) < ROLE.ADMIN) {
    return 'self'
  }
  return holdsAdminPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.OPS,
    ADMIN_PERMISSION_ACTIONS.READ
  )
    ? 'root'
    : 'admin'
}

type LogUser = { id: number; username: string }

interface UsageLogsContextValue {
  selectedUserId: number | null
  setSelectedUserId: (userId: number | null) => void
  userInfoDialogOpen: boolean
  setUserInfoDialogOpen: (open: boolean) => void
  /** Root only: the user whose addresses the dialog shows */
  ipsUser: LogUser | null
  setIpsUser: (user: LogUser | null) => void
  affinityTarget: ChannelAffinityInfo | null
  setAffinityTarget: (target: ChannelAffinityInfo | null) => void
  affinityDialogOpen: boolean
  setAffinityDialogOpen: (open: boolean) => void
  sensitiveVisible: boolean
  setSensitiveVisible: (visible: boolean) => void
  viewScope: LogsViewScope
  setViewScope: (scope: LogsViewScope) => void
}

const UsageLogsContext = createContext<UsageLogsContextValue | undefined>(
  undefined
)

export function UsageLogsProvider({ children }: { children: ReactNode }) {
  const [selectedUserId, setSelectedUserId] = useState<number | null>(null)
  const [userInfoDialogOpen, setUserInfoDialogOpen] = useState(false)
  const [ipsUser, setIpsUser] = useState<LogUser | null>(null)
  const [affinityTarget, setAffinityTarget] =
    useState<ChannelAffinityInfo | null>(null)
  const [affinityDialogOpen, setAffinityDialogOpen] = useState(false)
  const [sensitiveVisible, setSensitiveVisible] = useState(true)
  const [viewScope, setViewScope] = useState<LogsViewScope>('all')

  return (
    <UsageLogsContext.Provider
      value={{
        selectedUserId,
        setSelectedUserId,
        userInfoDialogOpen,
        setUserInfoDialogOpen,
        ipsUser,
        setIpsUser,
        affinityTarget,
        setAffinityTarget,
        affinityDialogOpen,
        setAffinityDialogOpen,
        sensitiveVisible,
        setSensitiveVisible,
        viewScope,
        setViewScope,
      }}
    >
      {children}
    </UsageLogsContext.Provider>
  )
}

export function useUsageLogsContext() {
  const context = useContext(UsageLogsContext)
  if (!context) {
    throw new Error('useUsageLogsContext must be used within UsageLogsProvider')
  }
  return context
}

/**
 * Resolves the effective admin scope for usage logs: whether the current
 * user is allowed to view all users' logs (`canManageScope`), and whether
 * their current view preference (`viewScope`) has that scope active
 * (`isAdminView`). Data fetching and admin-only UI should key off
 * `isAdminView` rather than raw role, so an admin who switches to "only
 * mine" is treated exactly like a regular user for that view.
 */
export function useLogsViewScope() {
  const user = useAuthStore((state) => state.auth.user)
  const role = user?.role ?? ROLE.GUEST
  const { viewScope, setViewScope } = useUsageLogsContext()
  const canManageScope = role >= ROLE.ADMIN
  const viewAccess = resolveLogsViewAccess(user, viewScope)
  const isAdminView = viewAccess !== 'self'
  const isRootView = viewAccess === 'root'
  // Every user's recharge logs (Top-up, Manage) need billing:read, which a
  // deputy admin never holds; the viewer's own logs keep every type.
  const hideRechargeTypes =
    isAdminView &&
    !hasPermission(
      user,
      ADMIN_PERMISSION_RESOURCES.BILLING,
      ADMIN_PERMISSION_ACTIONS.READ
    )
  // Addresses of other users' calls are for root alone, not for administrators
  // who read the diagnostics of the root tier.
  const canSeeUserIps = isAdminView && role === ROLE.SUPER_ADMIN
  // The viewer's own logs always have their totals.
  const canSeeTotals = !isAdminView || canSeeSiteTotals(user)

  return {
    canManageScope,
    viewScope,
    setViewScope,
    isAdminView,
    isRootView,
    viewAccess,
    hideRechargeTypes,
    canSeeUserIps,
    canSeeTotals,
  }
}
