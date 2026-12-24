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
// ============================================================================
// User Actions
// ============================================================================
export { getUserActionMessage } from './user-actions'

// ============================================================================
// Usage Restrictions
// ============================================================================
export {
  matchDeniedModel,
  blocksEveryModel,
  isUserRestricted,
  sameAccessRestrictions,
  UNREADABLE_ACCESS_RESTRICTIONS,
} from './access-restrictions'

// ============================================================================
// Form Utilities
// ============================================================================
export {
  userFormSchema,
  type UserFormValues,
  USER_FORM_DEFAULT_VALUES,
  transformFormDataToPayload,
  transformUserToFormDefaults,
  adminPermissionEditorScope,
  normalizeTargetPermissions,
} from './user-form'

// ============================================================================
// Batch Actions
// ============================================================================
export {
  batchTargets,
  canManageInBatch,
  describeBatchFailures,
  listNames,
} from './batch'
