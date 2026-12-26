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
import type { StatusVariant } from '@/components/status-badge'

import type { RefundState } from './types'

/** What the user sees of their own refunds. */
export const OWN_REFUNDS_QUERY_KEY = ['empty-refund', 'own']

/** What an administrator sees of everyone's refunds. */
export const ALL_REFUNDS_QUERY_KEY = ['empty-refund', 'all']

/** The shorter period to look at, as in the server's list of top users. */
export const RECENT_REFUND_DAYS = 30

/** The requests that move money: each asks once, however often it is clicked. */
export const CREATE_REFUND_KEY = ['empty-refund', 'create']
export const REVOKE_REFUND_KEY = ['empty-refund', 'revoke']

export const REFUND_STATES: Record<
  RefundState,
  { labelKey: string; variant: StatusVariant }
> = {
  ok: { labelKey: 'Refundable', variant: 'success' },
  deferred: { labelKey: 'Another day', variant: 'warning' },
  too_large: { labelKey: 'Over the daily limit', variant: 'danger' },
}
