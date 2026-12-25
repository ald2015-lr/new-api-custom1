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
import { useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import type { StaticDataTableColumn } from '@/components/data-table'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatQuota, formatTimestampToDate } from '@/lib/format'

import { RefundStatus } from '../components/refund-status'
import { RefundUser } from '../components/refund-user'
import type { RefundRecord } from '../types'

type RefundColumnsOptions = {
  /** The administrator's list names the user of each refund. */
  showUser?: boolean
  /** The buttons at the end of a row. Give it a stable function. */
  actions: (refund: RefundRecord) => ReactNode
}

/** The columns of a list of refunds. */
export function useRefundColumns(
  options: RefundColumnsOptions
): StaticDataTableColumn<RefundRecord>[] {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { showUser, actions } = options
  return useMemo(() => {
    const userColumn: StaticDataTableColumn<RefundRecord> = {
      id: 'user',
      header: t('User'),
      cell: (refund) => (
        <RefundUser id={refund.user_id} username={refund.username} />
      ),
    }
    return [
      {
        id: 'time',
        header: t('Time'),
        cell: (refund) => formatTimestampToDate(refund.created_at),
      },
      ...(showUser ? [userColumn] : []),
      {
        id: 'amount',
        header: t('Amount'),
        className: 'text-right',
        cellClassName: 'text-right',
        cell: (refund) => formatQuota(refund.quota),
      },
      {
        id: 'requests',
        header: t('Requests'),
        className: 'text-right',
        cellClassName: 'text-right',
        cell: (refund) => formatNumber(refund.log_count, locale),
      },
      {
        id: 'status',
        header: t('Status'),
        cell: (refund) => <RefundStatus refund={refund} />,
      },
      {
        id: 'actions',
        header: <span className='sr-only'>{t('Details')}</span>,
        cell: (refund) => (
          <div className='flex justify-end gap-2'>{actions(refund)}</div>
        ),
      },
    ]
  }, [t, locale, showUser, actions])
}
