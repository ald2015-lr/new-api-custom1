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
import type { StaticDataTableColumn } from '@/components/data-table'
import { toIntlLocale } from '@/i18n/languages'
import {
  formatLogQuota,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'

import type { RefundLog } from '../types'

/** The columns of a request without output, `extra` before its request ID. */
export function useRefundLogColumns<T extends RefundLog>(
  ...extra: StaticDataTableColumn<T>[]
): StaticDataTableColumn<T>[] {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return [
    {
      id: 'time',
      header: t('Time'),
      cell: (log) => formatTimestampToDate(log.log_time),
    },
    { id: 'model', header: t('Model'), cell: (log) => log.model_name },
    {
      id: 'input',
      header: t('Input tokens'),
      className: 'text-right',
      cellClassName: 'text-right',
      cell: (log) => formatNumber(log.prompt_tokens, locale),
    },
    {
      id: 'amount',
      header: t('Amount'),
      className: 'text-right',
      cellClassName: 'text-right',
      cell: (log) => formatLogQuota(log.quota),
    },
    ...extra,
    {
      id: 'request-id',
      header: t('Request ID'),
      cell: (log) =>
        log.request_id ? (
          <div className='flex items-center gap-1'>
            <span className='font-mono'>{log.request_id}</span>
            <CopyButton value={log.request_id} />
          </div>
        ) : (
          '-'
        ),
    },
  ]
}
