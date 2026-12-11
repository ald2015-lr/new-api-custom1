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
import { getRouteApi } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import { QUICK_CHECK_SET_LABELS, codeLabel } from '../constants'
import { useQuickCheckHistory } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import { detectedText, quickCheckChip } from '../lib/quick-check'
import type { QuickCheckView } from '../types'

const route = getRouteApi('/_authenticated/model-audit/$section')

/**
 * The quick checks of one site name, newest first; the name and the page
 * live in the URL (qTarget, qPage, qPageSize).
 */
export function QuickCheckHistory(props: {
  targetId: number
  name: string
  onOpenCheck: (id: number) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const page = search.qPage ?? 1
  const pageSize = search.qPageSize ?? 20
  const query = useQuickCheckHistory({
    targetId: props.targetId,
    page,
    pageSize,
  })
  const setPage = (next: number) =>
    void navigate({ search: (previous) => ({ ...previous, qPage: next }) })
  const close = () =>
    void navigate({
      search: (previous) => ({
        ...previous,
        qTarget: undefined,
        qPage: undefined,
      }),
    })

  const columns: StaticDataTableColumn<QuickCheckView>[] = [
    {
      id: 'time',
      header: t('Time'),
      cell: (check) =>
        formatTimestampToDate(check.finished_at || check.created_at),
    },
    {
      id: 'path',
      header: t('Path'),
      cell: (check) =>
        check.path === 'channel'
          ? check.channel_name || `#${check.channel_id}`
          : t('Through the site'),
    },
    {
      id: 'result',
      header: t('Result'),
      cell: (check) => {
        const chip = quickCheckChip(t, check)
        return (
          <Button
            type='button'
            variant='link'
            size='sm'
            className='h-auto p-0'
            onClick={() => props.onOpenCheck(check.id)}
          >
            <StatusBadge
              label={chip.label}
              variant={chip.variant}
              copyable={false}
            />
          </Button>
        )
      },
    },
    {
      id: 'detected',
      header: t('Detected'),
      cell: (check) => detectedText(t, check) || '-',
    },
    {
      id: 'set',
      header: t('Check set'),
      cell: (check) => codeLabel(t, QUICK_CHECK_SET_LABELS, check.check_set),
    },
    {
      id: 'cost',
      header: t('Cost'),
      cell: (check) => formatUsd(check.cost_usd, locale),
    },
  ]

  let table = <LoadingState size='sm' />
  if (query.isError) {
    table = <ErrorState onRetry={() => void query.refetch()} />
  } else if (query.data) {
    const total = query.data.total
    table = (
      <div className='space-y-2'>
        <StaticDataTable
          columns={columns}
          data={query.data.items ?? []}
          getRowKey={(check) => check.id}
          emptyContent={t('No quick check yet')}
          className='overflow-x-auto'
        />
        <div className='flex justify-end gap-2'>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={page <= 1}
            onClick={() => setPage(page - 1)}
          >
            {t('Previous page')}
          </Button>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={page * pageSize >= total}
            onClick={() => setPage(page + 1)}
          >
            {t('Next page')}
          </Button>
        </div>
      </div>
    )
  }

  return (
    <section className='space-y-2'>
      <div className='flex items-center justify-between gap-2'>
        <h2 className='text-base font-semibold'>
          {t('History')}: <span className='font-mono'>{props.name}</span>
        </h2>
        <Button type='button' size='sm' variant='ghost' onClick={close}>
          {t('Close')}
        </Button>
      </div>
      {table}
    </section>
  )
}
