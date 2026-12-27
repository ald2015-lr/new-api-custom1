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
import { Link } from '@tanstack/react-router'
import { ExternalLink } from 'lucide-react'
import { useState, type Key, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { DetailRow } from '@/features/usage-logs/components/dialogs/log-detail-layout'
import { toIntlLocale } from '@/i18n/languages'
import {
  formatLogQuota,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'
import { cn } from '@/lib/utils'

import { callLogsSearch } from '../lib/call-ips'
import type { IpUsage } from '../types'

const ITEMS_AT_ONCE = 50

/** On phones a DetailRow breaks its value anywhere, also inside an amount. */
export const WRAP_BETWEEN_WORDS = '[overflow-wrap:anywhere] [word-break:normal]'

/** A list that shows its first entries, and more of them on request. */
export function CallIpList<T>(props: {
  label: string
  items: T[]
  getKey: (item: T) => Key
  renderItem: (item: T) => ReactNode
}) {
  const { t } = useTranslation()
  const [limit, setLimit] = useState(ITEMS_AT_ONCE)
  const left = props.items.length - limit

  return (
    <>
      <ul aria-label={props.label} className='divide-y rounded-lg border'>
        {props.items.slice(0, limit).map((item) => (
          <li key={props.getKey(item)} className='min-w-0 space-y-2 p-3'>
            {props.renderItem(item)}
          </li>
        ))}
      </ul>
      {left > 0 && (
        <Button
          type='button'
          variant='outline'
          className='w-full'
          onClick={() => setLimit(limit + ITEMS_AT_ONCE)}
        >
          {t('Show more ({{count}} left)', { count: left })}
        </Button>
      )}
    </>
  )
}

/**
 * Leads to the usage logs of a user's calls from an address. They open in a new
 * tab: root goes through several addresses, or has the user's form open below.
 */
export function CallLogsLink(props: Parameters<typeof callLogsSearch>[0]) {
  const { t } = useTranslation()
  return (
    <Button
      variant='link'
      className='ml-auto h-auto min-h-7 gap-1 px-0 py-0 text-xs'
      render={
        <Link
          to='/usage-logs/$section'
          params={{ section: 'common' }}
          search={callLogsSearch(props)}
          target='_blank'
        />
      }
    >
      {t('View logs')}
      <ExternalLink aria-hidden='true' className='size-3' />
    </Button>
  )
}

/** What was called from an address, and when, as rows of a list entry. */
export function CallIpUsageRows(props: {
  usage: IpUsage
  /** The part of all spending, when there is something to compare */
  share?: string
  userAgent?: string
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const usage = props.usage

  return (
    <>
      <div className='grid min-w-0 gap-x-6 gap-y-1 sm:grid-flow-col sm:grid-cols-2 sm:grid-rows-2'>
        <DetailRow
          label={t('Spent')}
          value={
            <span className={cn(WRAP_BETWEEN_WORDS, 'tabular-nums')}>
              <span className='font-semibold'>
                {formatLogQuota(usage.quota)}
              </span>
              {props.share && (
                <span className='text-muted-foreground'>
                  {' · '}
                  {t('{{percent}} of the total', { percent: props.share })}
                </span>
              )}
            </span>
          }
        />
        <DetailRow
          label={t('Requests')}
          value={
            <span className={cn(WRAP_BETWEEN_WORDS, 'tabular-nums')}>
              {formatNumber(usage.requests, locale)}
              {usage.requests === 0 && (
                <span className='text-muted-foreground'>
                  {' · '}
                  {t('only checked models, balance or tasks')}
                </span>
              )}
              {usage.errors > 0 && (
                <span className='text-destructive'>
                  {' · '}
                  {t('Failed')} {formatNumber(usage.errors, locale)}
                </span>
              )}
            </span>
          }
        />
        <DetailRow
          label={t('First use')}
          value={formatTimestampToDate(usage.first_at)}
        />
        <DetailRow
          label={t('Last use')}
          value={formatTimestampToDate(usage.last_at)}
        />
      </div>
      {props.userAgent && (
        <DetailRow
          label={t('Client')}
          value={<span className={WRAP_BETWEEN_WORDS}>{props.userAgent}</span>}
          muted
        />
      )}
    </>
  )
}
