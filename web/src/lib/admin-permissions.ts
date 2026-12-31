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
import { redirect } from '@tanstack/react-router'

import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import { ROLE } from './roles'

export type AdminPermissionMatrix = Record<string, Record<string, boolean>>
export type AdminCapabilities = AdminPermissionMatrix

export const ADMIN_PERMISSION_RESOURCES = {
  AUDIT: 'audit',
  CHANNEL: 'channel',
  BILLING: 'billing',
  REDEMPTION: 'redemption',
  TASK_PLUGIN: 'task_plugin',
  // System settings other than the payment gateway.
  OPTION: 'option',
  // Task plugins and request processing.
  PLUGIN: 'plugin',
  // System info, system tasks, performance and log maintenance.
  OPS: 'ops',
  MODEL_AUDIT: 'model_audit',
  // The saved requests and answers of users whose detailed logs are on.
  REQUEST_DETAIL: 'request_detail',
  // What all users used together, in the usage logs and the dashboard; no
  // default role.
  LOG_TOTALS: 'log_totals',
  // A recharge resource: root only unless root grants it to one admin.
  PAYMENT_GATEWAY: 'payment_gateway',
} as const

export const ADMIN_PERMISSION_ACTIONS = {
  READ: 'read',
  OPERATE: 'operate',
  WRITE: 'write',
  SENSITIVE_WRITE: 'sensitive_write',
  SECRET_VIEW: 'secret_view',
  BIND: 'bind',
} as const

// The role whose baseline grants are used as defaults in the permission editor.
export const ADMIN_ROLE_KEY = 'admin'
// The deputy admin role: the admin baseline without recharge permissions. Its
// baseline is used when editing a deputy; never use it to gate UI (gate on
// hasPermission, which also covers admins whose recharge cells root unticked).
export const DEPUTY_ROLE_KEY = 'deputy'

// The permission catalog (resources, actions, labels and role baselines) is owned
// by the backend authz package and fetched from GET /api/authz/catalog. It is
// intentionally NOT duplicated here so the schema stays defined in one place.
// These types mirror the backend JSON shape.
export interface PermissionActionDef {
  action: string
  label_key: string
  description_key: string
}

export interface PermissionResourceDef {
  resource: string
  label_key: string
  actions: PermissionActionDef[]
  /** Holds recharge information or actions; a deputy admin never holds it. */
  recharge?: boolean
}

export interface PermissionRoleDef {
  key: string
  name: string
  built_in: boolean
  superuser: boolean
  grants: AdminPermissionMatrix
}

export interface PermissionCatalog {
  resources: PermissionResourceDef[]
  roles: PermissionRoleDef[]
}

export const EMPTY_PERMISSION_CATALOG: PermissionCatalog = {
  resources: [],
  roles: [],
}

export function hasPermission(
  user: AuthUser | null | undefined,
  resource: string,
  action: string
): boolean {
  if (!user) return false
  if (user.role === ROLE.SUPER_ADMIN) return true
  return user.permissions?.admin_permissions?.[resource]?.[action] === true
}

/** One cell of the permission matrix that a page, section or entry needs. */
export type AdminPermissionRequirement = { resource: string; action: string }

/**
 * Whether `user` is an administrator holding `resource:action` (root holds
 * every cell). Unlike hasPermission it also refuses a common user whose
 * stored matrix still holds a cell, as the server does.
 */
export function holdsAdminPermission(
  user: AuthUser | null | undefined,
  resource: string,
  action: string
): boolean {
  return (
    (user?.role ?? ROLE.GUEST) >= ROLE.ADMIN &&
    hasPermission(user, resource, action)
  )
}

/** Whether `user` may see what all users of the site used together. */
export function canSeeSiteTotals(user: AuthUser | null | undefined): boolean {
  return holdsAdminPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.LOG_TOTALS,
    ADMIN_PERMISSION_ACTIONS.READ
  )
}

/**
 * Route guard of a console page gated by one admin permission: anyone who is
 * not an administrator holding `resource:action` is sent to 403 (root always
 * passes). It only spares a page that would fail; the server checks the same
 * permission on every request the page makes.
 */
export function requireAdminPermission(resource: string, action: string) {
  const user = useAuthStore.getState().auth.user
  if (holdsAdminPermission(user, resource, action)) return
  throw redirect({ to: '/403' })
}

// roleGrants returns the baseline grant matrix for the given role key.
export function roleGrants(
  catalog: PermissionCatalog,
  roleKey: string
): AdminPermissionMatrix {
  return catalog.roles.find((role) => role.key === roleKey)?.grants ?? {}
}

// normalizeAdminPermissions produces a full matrix for the catalog, filling any
// value missing from `value` with the baseline grant of `roleKey`.
export function normalizeAdminPermissions(
  value: AdminPermissionMatrix | null | undefined,
  catalog: PermissionCatalog,
  roleKey: string = ADMIN_ROLE_KEY
): AdminPermissionMatrix {
  const baseline = roleGrants(catalog, roleKey)
  const normalized: AdminPermissionMatrix = {}
  for (const resource of catalog.resources) {
    const actions: Record<string, boolean> = {}
    for (const action of resource.actions) {
      actions[action.action] =
        value?.[resource.resource]?.[action.action] ??
        baseline[resource.resource]?.[action.action] ??
        false
    }
    normalized[resource.resource] = actions
  }
  return normalized
}

// withoutRechargeResources drops the resources a deputy admin can never hold.
export function withoutRechargeResources(
  catalog: PermissionCatalog
): PermissionCatalog {
  return {
    ...catalog,
    resources: catalog.resources.filter((resource) => !resource.recharge),
  }
}

// permissionMatrixToScopes lists the granted cells of a matrix as sorted
// `resource:action` scope keys.
export function permissionMatrixToScopes(
  matrix: AdminPermissionMatrix
): string[] {
  const scopes: string[] = []
  for (const [resource, actions] of Object.entries(matrix)) {
    for (const [action, granted] of Object.entries(actions)) {
      if (granted) scopes.push(`${resource}:${action}`)
    }
  }
  return scopes.sort()
}

// scopesToPermissionMatrix is the inverse of permissionMatrixToScopes; keys
// without a separator are ignored.
export function scopesToPermissionMatrix(
  scopes: readonly string[]
): AdminPermissionMatrix {
  const matrix: AdminPermissionMatrix = {}
  for (const scope of scopes) {
    const separator = scope.indexOf(':')
    if (separator <= 0) continue
    const resource = scope.slice(0, separator)
    const action = scope.slice(separator + 1)
    matrix[resource] = { ...matrix[resource], [action]: true }
  }
  return matrix
}
