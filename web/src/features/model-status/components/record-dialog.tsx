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
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { Skeleton } from '@/components/ui/skeleton'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { getLogEntry, logEntryPath } from '../api'
import { RECORD_REASON_LABEL_KEYS, RECORD_STATE_LABEL_KEYS } from '../constants'
import { stateChangeOf } from '../lib/record'

type RecordDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** Log index of the record; -1 while none was chosen. */
  index: number
  /** The public log is open (its addresses work for anyone). */
  publicLog: boolean
}

function Fact(props: { label: string; value: string }) {
  return (
    <div className='space-y-1'>
      <div className='text-muted-foreground text-xs'>{props.label}</div>
      <div className='flex min-w-0 items-center gap-2'>
        <code className='bg-muted min-w-0 flex-1 rounded px-1.5 py-1 text-xs break-all'>
          {props.value}
        </code>
        <CopyButton value={props.value} size='icon' className='size-7' />
      </div>
    </div>
  )
}

/** One state record of the transparency log, summarized. */
export default function RecordDialog(props: RecordDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useQuery({
    queryKey: ['fingerprint', 'log-entry', props.index],
    queryFn: () => getLogEntry(props.index),
    enabled: props.open && props.index >= 0,
    staleTime: Number.POSITIVE_INFINITY,
    meta: { errorToast: false, errorPage: false },
  })
  const stateLabel = (code: string) => {
    const key = RECORD_STATE_LABEL_KEYS[code]
    return key ? t(key) : code
  }
  const record = query.data ? stateChangeOf(query.data) : null
  const address = `${typeof window === 'undefined' ? '' : window.location.origin}${logEntryPath(props.index)}`

  let body
  if (query.isError) {
    body = (
      <ErrorState
        title={t('The record could not be loaded')}
        onRetry={() => void query.refetch()}
      />
    )
  } else if (!query.data || !record) {
    body = (
      <div role='status' aria-label={t('Loading...')} className='space-y-2'>
        <Skeleton className='h-4 w-2/3' />
        <Skeleton className='h-4 w-1/2' />
        <Skeleton className='h-8 w-full' />
      </div>
    )
  } else {
    const time = new Intl.DateTimeFormat(locale, {
      dateStyle: 'medium',
      timeStyle: 'short',
      timeZone: 'UTC',
    }).format(new Date(record.at * 1000))
    const reasonKey = RECORD_REASON_LABEL_KEYS[record.reason]
    body = (
      <div className='space-y-3 text-sm'>
        <p>{t('Recorded {{time}} (UTC)', { time })}</p>
        {(record.from !== '' || record.to !== '') && (
          <p>
            {t('Change: {{from}} → {{to}}', {
              from: stateLabel(record.from),
              to: stateLabel(record.to),
            })}
          </p>
        )}
        {record.reason !== '' && (
          <p>
            {t('Reason: {{reason}}', {
              reason: reasonKey ? t(reasonKey) : record.reason,
            })}
          </p>
        )}
        <Fact label={t('Leaf hash')} value={query.data.leaf_hash} />
        <Fact label={t('Record address')} value={address} />
        {props.publicLog && (
          <p className='text-muted-foreground'>
            {t(
              'The log can be read by anyone: download every record, the signed checkpoints and the anchors, and check that nothing was deleted or changed.'
            )}
          </p>
        )}
      </div>
    )
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('State record #{{index}}', {
        index: formatNumber(props.index, locale),
      })}
    >
      {body}
    </Dialog>
  )
}
