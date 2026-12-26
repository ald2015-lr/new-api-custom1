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

import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { Spinner } from '@/components/ui/spinner'
import { formatTimestampToDate } from '@/lib/format'

import { buildApiParams } from '../lib/utils'

interface LogSearchProgressProps {
  /** The URL search, which has the period. */
  searchParams: Record<string, unknown>
  /** The second since which every log was searched. */
  searchedTo: number
  searching: boolean
  /** Whether logs were found already. */
  found: boolean
  onContinue: () => void
  onStop: () => void
}

/**
 * Says how far the search of a page came that is not full yet: the logs on it
 * are never to be taken for all that match. It lets the reader stop the search,
 * or go on with it.
 */
export function LogSearchProgress(props: LogSearchProgressProps) {
  const { t } = useTranslation()
  const { start_timestamp: start, end_timestamp: end } = buildApiParams({
    page: 1,
    pageSize: 1,
    searchParams: props.searchParams,
    isAdmin: false,
  })
  const now = Math.floor(Date.now() / 1000)
  const newest = Math.min(end ?? now, now)
  // Nothing was searched before the first period was read.
  const searchedTo = Math.min(props.searchedTo, newest)
  const time = formatTimestampToDate(searchedTo)
  const share =
    start !== undefined && start < newest
      ? Math.round(((newest - searchedTo) / (newest - start)) * 100)
      : undefined

  let message: string
  if (props.searching) {
    message = props.found
      ? t('Searching older logs, back to {{time}} so far…', { time })
      : t('Searching older logs, nothing found back to {{time}} so far…', {
          time,
        })
  } else {
    message = props.found
      ? t(
          'These are the matching logs since {{time}}. Older logs were not searched yet.',
          { time }
        )
      : t(
          'No matching log since {{time}}. Older logs were not searched yet.',
          { time }
        )
  }

  return (
    <div
      role='group'
      aria-label={t('Search progress')}
      className='bg-muted/40 flex shrink-0 flex-col gap-2 rounded-lg border px-3 py-2 text-sm sm:flex-row sm:items-center sm:gap-3'
    >
      <div className='flex min-w-0 flex-1 items-center gap-2'>
        {props.searching && (
          <Spinner aria-hidden='true' role={undefined} className='shrink-0' />
        )}
        <span aria-live='polite' className='min-w-0'>
          {message}
        </span>
      </div>
      <div className='flex items-center gap-3 max-sm:w-full'>
        {share !== undefined && (
          <Progress
            value={share}
            aria-label={t('Part of the period that was searched')}
            className='min-w-24 flex-1 sm:w-32 sm:flex-none'
          />
        )}
        {props.searching ? (
          <Button size='sm' variant='outline' onClick={props.onStop}>
            {t('Stop')}
          </Button>
        ) : (
          <Button size='sm' variant='outline' onClick={props.onContinue}>
            {t('Search further back')}
          </Button>
        )}
      </div>
    </div>
  )
}
