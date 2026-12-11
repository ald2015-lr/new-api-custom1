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

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import { removeRegistrationQueueEntry } from '../api'
import {
  REFERENCE_SOURCES,
  REGISTRATION_QUEUE_STATUSES,
  codeLabel,
  codeVariant,
} from '../constants'
import {
  REGISTRATION_CHANGE_KEYS,
  useAuditMutation,
  useRegistrationQueue,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import { messageText } from '../lib/server-refusal'
import type { RegistrationQueueEntry } from '../types'

/**
 * Registrations confirmed while another one ran (spec D10): they start one
 * after another. A dropped entry says why and offers a new estimate, or
 * can be removed; it also goes away once its model's registration starts.
 */
export function RegistrationQueue(props: {
  onEstimateAgain: (entry: RegistrationQueueEntry) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useRegistrationQueue()
  const [removing, setRemoving] = useState<RegistrationQueueEntry | null>(null)
  const remove = useAuditMutation({
    mutationFn: (id: number) => removeRegistrationQueueEntry(id),
    invalidates: REGISTRATION_CHANGE_KEYS,
    successMessage: 'Removed from the queue',
    errorMessage: 'Delete failed',
  })

  if (query.isError) {
    return <ErrorState onRetry={() => void query.refetch()} />
  }
  const entries = query.data ?? []
  if (entries.length === 0) return null

  const columns: StaticDataTableColumn<RegistrationQueueEntry>[] = [
    {
      id: 'model',
      header: t('Model key'),
      cell: (entry) => (
        <div className='flex flex-col'>
          <span className='font-mono'>{entry.model_key}</span>
          <span className='text-muted-foreground text-xs'>
            {codeLabel(t, REFERENCE_SOURCES, entry.source_type)}
          </span>
        </div>
      ),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (entry) => (
        <div className='flex flex-col items-start gap-0.5'>
          <StatusBadge
            label={codeLabel(t, REGISTRATION_QUEUE_STATUSES, entry.status)}
            variant={codeVariant(REGISTRATION_QUEUE_STATUSES, entry.status)}
            copyable={false}
          />
          {entry.error && (
            <span className='text-muted-foreground text-xs'>
              {messageText(t, entry.error)}
            </span>
          )}
        </div>
      ),
    },
    {
      id: 'cost',
      header: t('Estimated cost'),
      cell: (entry) => formatUsd(entry.confirmed_usd, locale),
    },
    {
      id: 'queued',
      header: t('Queued'),
      cell: (entry) => formatTimestampToDate(entry.queued_at),
    },
    {
      id: 'actions',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (entry) => (
        <div className='flex flex-wrap justify-end gap-1'>
          {entry.status === 'dropped' && (
            <Button
              size='sm'
              variant='outline'
              onClick={() => props.onEstimateAgain(entry)}
            >
              {t('Estimate again')}
            </Button>
          )}
          {(entry.status === 'queued' || entry.status === 'dropped') && (
            <Button
              size='sm'
              variant='ghost'
              onClick={() => setRemoving(entry)}
            >
              {t('Remove from the queue')}
            </Button>
          )}
        </div>
      ),
    },
  ]

  return (
    <section className='space-y-3'>
      <h2 className='text-base font-semibold'>{t('Registration queue')}</h2>
      <StaticDataTable
        columns={columns}
        data={entries}
        getRowKey={(entry) => entry.id}
        className='overflow-x-auto'
      />
      <ConfirmDialog
        open={removing != null}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        title={t('Remove from the queue')}
        desc={t('Remove {{model}} from the registration queue?', {
          model: removing?.model_key ?? '',
        })}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => {
          if (!removing) return
          remove.mutate(removing.id, { onSuccess: () => setRemoving(null) })
        }}
      />
    </section>
  )
}
