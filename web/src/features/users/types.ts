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
import { z } from 'zod'

import type { AdminUserBatchAction } from '@/features/auth/secure-verification'
import type { AdminPermissionMatrix } from '@/lib/admin-permissions'

// ============================================================================
// User Schema & Types
// ============================================================================

/** User status: 1 = enabled, 2 = disabled, 3+ = other states */
export const userStatusSchema = z.number()
export type UserStatus = z.infer<typeof userStatusSchema>

/** User role: 1 = common user, 10 = admin, 100 = root */
export const userRoleSchema = z.number()
export type UserRole = z.infer<typeof userRoleSchema>

/**
 * Per-user usage restrictions set by an administrator. A model rule is a
 * keyword (substring, A-Z case-insensitive) or a whole-name `*` wildcard.
 */
export type UserAccessRestrictions = {
  denied_groups: string[]
  denied_models: string[]
}

export const userSchema = z.object({
  id: z.number(),
  username: z.string(),
  display_name: z.string(),
  password: z.string().optional(),
  github_id: z.string().optional(),
  oidc_id: z.string().optional(),
  wechat_id: z.string().optional(),
  telegram_id: z.string().optional(),
  email: z.string().optional(),
  quota: z.number(),
  /** Left out, like request_count, for viewers without log_totals:read. */
  used_quota: z.number().optional(),
  request_count: z.number().optional(),
  group: z.string(),
  aff_code: z.string().optional(),
  aff_count: z.number().optional(),
  aff_quota: z.number().optional(),
  aff_history_quota: z.number().optional(),
  inviter_id: z.number().optional(),
  /** Users this user invited, deleted ones included (admin list only) */
  invite_count: z.number().optional(),
  /** Set while an automatic invite abuse ban is active */
  invite_abuse_ban: z.enum(['inviter', 'invitee']).optional(),
  /**
   * Accounts still disabled that the invite abuse rule disabled together with
   * this one (admin list only)
   */
  linked_ban_count: z.number().optional(),
  linux_do_id: z.string().optional(),
  status: userStatusSchema,
  role: userRoleSchema,
  /** Role-10 users only: a full admin or a deputy admin (no recharge access) */
  admin_role: z.enum(['admin', 'deputy']).optional(),
  created_at: z.number().optional(),
  updated_at: z.number().optional(),
  last_login_at: z.number().optional(),
  DeletedAt: z.any().nullable().optional(),
  remark: z.string().optional(),
  admin_permissions: z
    .record(z.string(), z.record(z.string(), z.boolean()))
    .optional(),
  /** Admin views only; the stored lists (the user's own group may appear) */
  access_restrictions: z
    .object({
      denied_groups: z.array(z.string()),
      denied_models: z.array(z.string()),
    })
    .optional(),
})
export type User = z.infer<typeof userSchema>

export const userListSchema = z.array(userSchema)

// ============================================================================
// API Request/Response Types
// ============================================================================

/** Generic API response */
export interface ApiResponse<T = unknown> {
  success: boolean
  message?: string
  data?: T
}

export type UserSortBy =
  | 'id'
  | 'username'
  | 'quota'
  | 'group'
  | 'created_at'
  | 'last_login_at'
  | 'invite_count'

export type UserSortOrder = 'asc' | 'desc'

export interface GetUsersParams {
  p?: number
  page_size?: number
  sort_by?: UserSortBy
  sort_order?: UserSortOrder
}

export interface GetUsersResponse {
  success: boolean
  message?: string
  data?: {
    items: User[]
    total: number
    page: number
    page_size: number
  }
}

export interface SearchUsersParams {
  keyword?: string
  group?: string
  /** A numeric role, or `deputy` for deputy admins */
  role?: string
  status?: string
  /** Only users invited by this user ID */
  inviter_id?: string
  p?: number
  page_size?: number
  sort_by?: UserSortBy
  sort_order?: UserSortOrder
}

export interface UserFormData {
  username: string
  display_name: string
  password?: string
  role?: number // Only used when creating user
  admin_role?: 'deputy' // Only used when creating a deputy admin (role 10)
  quota?: number // Only used when updating user
  group?: string // Only used when updating user
  remark?: string // Only used when updating user
  admin_permissions?: AdminPermissionMatrix
  access_restrictions?: UserAccessRestrictions // Only used when updating user
}

export type ManageUserAction =
  | 'promote'
  | 'demote'
  | 'set_deputy'
  | 'set_admin'
  | 'enable'
  | 'disable'
  | 'delete'
  | 'add_quota'
  | 'unlock_login'

/** POST /api/user/manage/batch */
export interface ManageUsersBatchPayload {
  ids: number[]
  action: AdminUserBatchAction
  /** Enable only: also the accounts disabled together with these */
  include_linked: boolean
}

export interface ManageUsersBatchResult {
  changed: number
  linked_changed: number
  /** Users that already had the status */
  unchanged: number
  failed: {
    id: number
    username: string
    reason: 'not_found' | 'forbidden' | 'error'
  }[]
  /** Users the server did not get to within its time limit */
  remaining: number
}

export type QuotaAdjustMode = 'add' | 'subtract' | 'override'

export interface ManageUserQuotaPayload {
  id: number
  action: 'add_quota'
  mode: QuotaAdjustMode
  value: number
}

// ============================================================================
// Dialog Types
// ============================================================================

export type UsersDialogType =
  | 'create'
  | 'update'
  | 'delete'
  | 'ips'
  | 'request-details'

/** What the batch dialog asks to confirm. */
export interface UsersBatchRequest {
  action: AdminUserBatchAction
  users: User[]
  /** Called once the server has gone through every user */
  onDone?: () => void
}

// ============================================================================
// Addresses of API calls (root only)
// ============================================================================

/**
 * What was called and spent in the period, in raw quota. The times are Unix
 * seconds; the first use is the first on record, also before the period.
 */
export interface IpUsage {
  /**
   * Calls to models, failed ones included. 0 when a key was only used to list
   * models, read the balance or poll tasks.
   */
  requests: number
  errors: number
  quota: number
  first_at: number
  last_at: number
}

export interface UserIpToken extends IpUsage {
  /** 0 for the playground */
  id: number
  /** Empty when the key is gone */
  name: string
  deleted: boolean
}

export interface UserIp extends IpUsage {
  /** An IPv4 address or the /64 network of an IPv6 address */
  ip: string
  user_agent: string
  /** How many other users used the address in the period */
  other_users: number
  tokens: UserIpToken[]
}

/** The highest spending first, or the latest use */
export type UserIpsOrder = 'quota' | 'last_at'

export interface UserIpsReport {
  /** Whether addresses are recorded at present */
  enabled: boolean
  days: number
  /** The first use on record of the whole site; 0 while there is none */
  recorded_since: number
  /** The first use on record of this user; 0 while there is none */
  first_at: number
  totals: Pick<IpUsage, 'requests' | 'errors' | 'quota'> & { ips: number }
  /** In the order that was asked for, the keys of each address too */
  ips: UserIp[]
  /** Uses whose addresses were too many in a day to be kept one by one */
  others: IpUsage | null
  /** More addresses were used than are listed */
  truncated: boolean
}

export interface IpUser extends IpUsage {
  user_id: number
  /** Empty when the account was deleted completely */
  username: string
  user_agent: string
}

export interface IpUsersReport {
  ip: string
  days: number
  users: IpUser[]
  truncated: boolean
}
