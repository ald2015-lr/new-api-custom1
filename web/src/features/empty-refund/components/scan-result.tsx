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
import { Undo2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatQuota } from '@/lib/format'

import { REFUND_STATES, SKIP_REASON_LABEL_KEYS } from '../constants'
import { useRefundLogColumns } from '../hooks/use-refund-log-columns'
import type { RefundScan, RefundScanItem } from '../types'

type ScanResultProps = {
  scan: RefundScan
  onRefund: () => void
}

/** What a search found: the sum, what is left out and why, and the requests. */
export function ScanResult(props: ScanResultProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const columns = useRefundLogColumns<RefundScanItem>({
    id: 'state',
    header: t('Status'),
    cell: (item) => (
      <StatusBadge
        label={t(REFUND_STATES[item.state].labelKey)}
        variant={REFUND_STATES[item.state].variant}
        copyable={false}
      />
    ),
  })
  const scan = props.scan
  const found = scan.count + scan.deferred_count + scan.too_large_count
  const skipped = Object.entries(scan.skipped)
  const notices: string[] = []
  if (scan.deferred_count > 0) {
    notices.push(
      t(
        "{{count}} more requests exceed today's limit. You can refund them on another day.",
        { count: scan.deferred_count }
      )
    )
  }
  if (scan.too_large_count > 0) {
    notices.push(
      t(
        '{{count}} requests cost more than the daily limit each. Contact the administrator.',
        { count: scan.too_large_count }
      )
    )
  }
  if (scan.truncated) {
    notices.push(
      t(
        'There are more requests than one search covers. Refund these first or choose a shorter period.'
      )
    )
  }

  return (
    <div className='flex flex-col gap-4'>
      {found > 0 ? (
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <p className='text-sm font-medium'>
            {t('{{count}} requests can be refunded now, {{amount}} in total.', {
              count: scan.count,
              amount: formatQuota(scan.quota),
            })}
          </p>
          <Button onClick={props.onRefund} disabled={scan.count === 0}>
            <Undo2 data-icon='inline-start' />
            {t('Refund {{amount}}', { amount: formatQuota(scan.quota) })}
          </Button>
        </div>
      ) : (
        <EmptyState
          title={t('Nothing to refund')}
          description={t(
            'No charged request without output was found in this period.'
          )}
          className='min-h-32'
        />
      )}

      {notices.length > 0 && (
        <Alert>
          <AlertDescription className='flex flex-col gap-1 [&_p]:mb-0!'>
            {notices.map((notice) => (
              <p key={notice}>{notice}</p>
            ))}
          </AlertDescription>
        </Alert>
      )}

      {skipped.length > 0 && (
        <div className='text-sm'>
          <p className='font-medium'>{t('Not refundable')}</p>
          <ul className='text-muted-foreground'>
            {skipped.map(([reason, count]) => (
              <li key={reason}>
                {t(SKIP_REASON_LABEL_KEYS[reason] ?? reason)}
                {': '}
                {formatNumber(count, locale)}
              </li>
            ))}
          </ul>
        </div>
      )}

      {found > 0 && (
        <StaticDataTable
          columns={columns}
          data={scan.items}
          // Up to 500 rows: the refund history stays within reach below.
          className='max-h-[36rem] overflow-y-auto'
          tableClassName='min-w-[800px]'
        />
      )}
      {scan.items.length < found && (
        <p className='text-muted-foreground text-xs'>
          {t('Only the latest {{shown}} of {{count}} requests are listed.', {
            shown: scan.items.length,
            count: found,
          })}
        </p>
      )}
    </div>
  )
}
