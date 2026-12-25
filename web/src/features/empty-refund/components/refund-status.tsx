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
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { StatusBadge, type StatusVariant } from '@/components/status-badge'

import type { RefundRecord } from '../types'

function statusOf(refund: RefundRecord): {
  labelKey: string
  variant: StatusVariant
} {
  if (refund.status === 'revoked') {
    return { labelKey: 'Taken back', variant: 'neutral' }
  }
  if (!refund.imported) {
    return { labelKey: 'Refunded to balance', variant: 'success' }
  }
  return refund.code_usable
    ? { labelKey: 'Not redeemed yet', variant: 'warning' }
    : { labelKey: 'Redeemed or no longer valid', variant: 'neutral' }
}

/**
 * Where the money of a refund is. An imported refund was paid with a
 * redemption code: its owner sees the code, an administrator only that there
 * is one.
 */
export function RefundStatus(props: { refund: RefundRecord }) {
  const { t } = useTranslation()
  const status = statusOf(props.refund)
  return (
    <div className='flex flex-col items-start gap-0.5'>
      <StatusBadge
        label={t(status.labelKey)}
        variant={status.variant}
        copyable={false}
      />
      {props.refund.imported && !props.refund.code && (
        <span
          data-table-text='secondary'
          className='text-muted-foreground pl-1.5'
        >
          {t('Redemption code from the old site')}
        </span>
      )}
      {props.refund.code && (
        <span className='flex max-w-full min-w-0 items-center gap-1 pl-1.5'>
          <span className='min-w-0 font-mono max-sm:break-all max-sm:whitespace-normal'>
            {props.refund.code}
          </span>
          <CopyButton
            value={props.refund.code}
            tooltip={t('Copy redemption code')}
          />
        </span>
      )}
    </div>
  )
}
