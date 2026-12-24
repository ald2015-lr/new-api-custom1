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
import type { TFunction } from 'i18next'

import type { AdminUserBatchAction } from '@/features/auth/secure-verification'
import type { AuthUser } from '@/stores/auth-store'

import { isUserDeleted, USER_STATUS } from '../constants'
import type { ManageUsersBatchResult, User } from '../types'

/** Usernames a message lists before it only counts the rest. */
const LISTED_NAMES = 5

/**
 * Whether the viewer may change the account in a batch: accounts below its
 * own role that are not deleted (the server enforces it too).
 */
export function canManageInBatch(viewer: AuthUser | null, user: User): boolean {
  return !isUserDeleted(user) && (viewer?.role ?? 0) > user.role
}

/** The selected users an action concerns; the others already are that way. */
export function batchTargets(
  action: AdminUserBatchAction,
  users: readonly User[]
): User[] {
  switch (action) {
    case 'enable':
      // An enabled user counts while accounts disabled together with it are
      // still disabled.
      return users.filter(
        (user) =>
          user.status === USER_STATUS.DISABLED ||
          (user.linked_ban_count ?? 0) > 0
      )
    case 'disable':
      return users.filter((user) => user.status !== USER_STATUS.DISABLED)
    case 'delete':
      return [...users]
  }
}

/** "a, b, c", or "a, b, c, d, e and 7 more" for a long list. */
export function listNames(t: TFunction, names: readonly string[]): string {
  const listed = names.slice(0, LISTED_NAMES).join(', ')
  const rest = names.length - LISTED_NAMES
  return rest > 0
    ? t('{{names}} and {{count}} more', {
        names: listed,
        count: rest,
        interpolation: { escapeValue: false },
      })
    : listed
}

/** Why a batch left users unchanged: "peer (no permission), 7 (not found)". */
export function describeBatchFailures(
  t: TFunction,
  failed: ManageUsersBatchResult['failed']
): string {
  const reasons = {
    forbidden: t('no permission'),
    not_found: t('not found'),
    error: t('server error'),
  }
  return listNames(
    t,
    failed.map(
      (failure) =>
        `${failure.username || failure.id} (${reasons[failure.reason]})`
    )
  )
}
