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
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { DetailRow } from '@/features/usage-logs/components/dialogs/log-detail-layout'
import { logTokenName } from '@/features/usage-logs/lib/format'
import { toIntlLocale } from '@/i18n/languages'
import {
  formatLogQuota,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'

import type { RequestDetail } from '../types'
import { BodyPanel } from './body-panel'

/** One request of a user: what it cost, what was sent and what came back. */
export function RequestDetailView(props: { record: RequestDetail }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { record } = props
  const counted = (value: string) => (record.billed ? value : '—')
  const figures: { label: string; value: ReactNode }[] = [
    { label: t('Cost'), value: counted(formatLogQuota(record.quota)) },
    {
      label: t('Duration'),
      value: (
        <>
          {formatNumber(record.duration_ms, locale)}{' '}
          <span className='text-muted-foreground text-sm'>ms</span>
        </>
      ),
    },
    {
      label: t('Input Tokens'),
      value: counted(formatNumber(record.prompt_tokens, locale)),
    },
    {
      label: t('Output Tokens'),
      value: counted(formatNumber(record.completion_tokens, locale)),
    },
  ]

  return (
    <div className='flex flex-col gap-4 lg:h-full'>
      <dl className='grid grid-cols-2 gap-x-10 gap-y-3 sm:flex sm:flex-wrap'>
        {figures.map((figure) => (
          <div key={figure.label} className='min-w-0'>
            <dt className='text-muted-foreground text-sm'>{figure.label}</dt>
            <dd className='text-lg [overflow-wrap:anywhere] tabular-nums'>
              {figure.value}
            </dd>
          </div>
        ))}
      </dl>
      <div className='grid min-w-0 gap-x-6 gap-y-1 lg:grid-cols-3'>
        <DetailRow
          label={t('Time')}
          value={formatTimestampToDate(record.created_at)}
        />
        <DetailRow
          label={t('Path')}
          value={`${record.method} ${record.path}`}
          mono
        />
        <DetailRow
          label={t('Request ID')}
          value={
            <span className='flex min-w-0 items-start gap-1'>
              {record.request_id}
              <CopyButton
                value={record.request_id}
                aria-label={`${t('Copy')}: ${t('Request ID')}`}
                className='-my-1 size-6'
                iconClassName='size-3'
              />
            </span>
          }
          mono
        />
        <DetailRow
          label={t('API Key')}
          value={logTokenName(record, t) || '—'}
        />
        <DetailRow
          label={t('Streaming')}
          value={record.is_stream ? t('Yes') : t('No')}
        />
        <DetailRow label={t('Client')} value={record.user_agent || '—'} />
      </div>
      {/* Side by side they fill the dialog, and each scrolls on its own. */}
      <div className='grid min-w-0 gap-4 lg:min-h-80 lg:flex-1 lg:grid-cols-2 lg:grid-rows-[minmax(0,1fr)]'>
        <BodyPanel
          title={t('Request')}
          text={record.request}
          truncated={record.request_truncated}
          size={record.request_size}
        />
        <BodyPanel
          title={t('Response')}
          status={record.status_code}
          text={record.response}
          isStream={record.response_type === 'text/event-stream'}
          truncated={record.response_truncated}
          size={record.response_size}
        />
      </div>
    </div>
  )
}
