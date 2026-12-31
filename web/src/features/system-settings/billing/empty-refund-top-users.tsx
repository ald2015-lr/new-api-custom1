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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import {
  RefundPeriodSwitch,
  RefundSwitch,
} from '@/features/empty-refund/components/refund-switch'
import { RECENT_REFUND_DAYS } from '@/features/empty-refund/constants'
import type {
  RefundFilter,
  RefundOverview,
  RefundSource,
  RefundTopUser,
} from '@/features/empty-refund/types'
import { toIntlLocale } from '@/i18n/languages'
import { canSeeSiteTotals } from '@/lib/admin-permissions'
import { formatNumber, formatPercent, formatQuota } from '@/lib/format'
import { useAuthStore } from '@/stores/auth-store'

type EmptyRefundTopUsersProps = {
  overview: RefundOverview
  hasImported: boolean
  /** The chosen user, and the filter that lists the refunds counted here. */
  onPick: (user: RefundTopUser, filter: RefundFilter) => void
}

/** The ten users who got the most back, from this site or from the old one. */
export function EmptyRefundTopUsers(props: EmptyRefundTopUsersProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const canSeeTotals = useAuthStore((state) =>
    canSeeSiteTotals(state.auth.user)
  )
  const [chosen, setChosen] = useState<RefundSource>('site')
  const [days, setDays] = useState<number | undefined>(RECENT_REFUND_DAYS)
  // The switch is gone when the last imported refund was taken back.
  const source = props.hasImported ? chosen : 'site'

  let users = props.overview.imported.top_users
  let covers = t(
    'What the old refund system paid with redemption codes. These are imported records of the past, this site does not pay them again. Refunds taken back are not counted.'
  )
  let emptyText = ''
  if (source === 'site' && days) {
    users = props.overview.site.top_users_30_days
    covers = t(
      'What this site paid back to balances in the last 30 days. Refunds taken back are not counted.'
    )
    emptyText = t('This site refunded nothing in the last 30 days')
  } else if (source === 'site') {
    users = props.overview.site.top_users
    covers = t(
      'Everything this site ever paid back to balances. Refunds taken back are not counted.'
    )
    emptyText = t('This site has not refunded anything yet')
  }

  return (
    <div className='flex flex-col gap-3'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <h4 className='text-sm font-medium'>
          {t('Users with the most refunds')}
        </h4>
        <div className='flex flex-wrap gap-2'>
          {props.hasImported && (
            <RefundSwitch
              label={t('Refunded by')}
              options={[
                { value: 'site', label: t('This site') },
                { value: 'imported', label: t('Old system') },
              ]}
              value={source}
              onValueChange={setChosen}
            />
          )}
          {source === 'site' && (
            <RefundPeriodSwitch days={days} onDaysChange={setDays} />
          )}
        </div>
      </div>
      <div className='text-muted-foreground flex flex-col gap-1 text-xs'>
        <p>
          {covers}
          {source === 'site' && props.hasImported && (
            <> {t('Refunds of the old system are not in this list.')}</>
          )}
        </p>
        <p>
          {canSeeTotals
            ? t(
                'The used quota is all a user ever used, before refunds, and the percentage is the share of it that was refunded here. Choose a user to list their refunds below.'
              )
            : t('Choose a user to list their refunds below.')}
        </p>
      </div>
      <StaticDataTable
        data={users}
        getRowKey={(user) => user.user_id}
        emptyContent={emptyText}
        columns={[
          {
            id: 'user',
            header: t('User'),
            cell: (user) => (
              <>
                <Button
                  variant='link'
                  className='h-auto max-w-full justify-start p-0'
                  onClick={() =>
                    props.onPick(user, {
                      keyword: '',
                      userId: user.user_id,
                      source,
                      days: source === 'site' ? days : undefined,
                    })
                  }
                >
                  <span className='truncate'>
                    {user.username || user.user_id}
                  </span>
                </Button>
                {user.username && (
                  <div
                    data-table-text='secondary'
                    className='text-muted-foreground'
                  >
                    {user.user_id}
                  </div>
                )}
              </>
            ),
          },
          {
            id: 'requests',
            header: t('Requests'),
            className: 'text-right',
            cellClassName: 'text-right',
            cell: (user) => formatNumber(user.log_count, locale),
          },
          {
            id: 'amount',
            header: t('Amount'),
            className: 'text-right',
            cellClassName: 'text-right',
            cell: (user) => formatQuota(user.quota),
          },
          ...(canSeeTotals
            ? [
                {
                  id: 'used',
                  header: t('Quota used'),
                  className: 'text-right',
                  cellClassName: 'text-right',
                  cell: (user: RefundTopUser) => <UsedQuota user={user} />,
                },
              ]
            : []),
        ]}
      />
    </div>
  )
}

/**
 * What a user used and how much of it came back. More than half stands out:
 * that user lives on refunds.
 */
function UsedQuota(props: { user: RefundTopUser }) {
  const { t } = useTranslation()
  const used = props.user.used_before_refunds
  if (used == null) return '-'
  const percent = used > 0 ? (props.user.quota / used) * 100 : null
  return (
    <div className='flex flex-col items-end gap-0.5'>
      {formatQuota(used)}
      {percent !== null && (
        <StatusBadge
          label={t('{{percent}} refunded', { percent: formatPercent(percent) })}
          variant={percent > 50 ? 'danger' : 'neutral'}
          copyable={false}
          className='pr-0'
        />
      )}
    </div>
  )
}
