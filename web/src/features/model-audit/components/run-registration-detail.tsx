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
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import { resumeRun } from '../api'
import {
  REGISTRATION_STEPS,
  RESUMABLE_RUN_KINDS,
  codeLabel,
} from '../constants'
import {
  REGISTRATION_CHANGE_KEYS,
  modelAuditKeys,
  useAuditMutation,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import type { RegistrationStep, Run } from '../types'

/** A registration run's steps, requests and cost, and its resume action. */
export function RunRegistrationDetail(props: { run: Run }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [confirmResume, setConfirmResume] = useState(false)
  const resume = useAuditMutation({
    mutationFn: (id: number) => resumeRun(id),
    invalidates: [...REGISTRATION_CHANGE_KEYS, modelAuditKeys.run],
    successMessage: 'Registration started',
    errorMessage: 'Failed to resume the registration',
  })
  const run = props.run
  const progress = run.progress ?? {}
  const resumable =
    RESUMABLE_RUN_KINDS.includes(run.kind) &&
    (run.status === 'failed' || run.status === 'cancelled')

  const columns: StaticDataTableColumn<RegistrationStep>[] = [
    {
      id: 'step',
      header: t('Steps'),
      cell: (step) => codeLabel(t, REGISTRATION_STEPS, step.name),
    },
    {
      id: 'requests',
      header: t('Requests'),
      cell: (step) => formatNumber(step.requests, locale),
    },
    {
      id: 'cost',
      header: t('Estimated cost'),
      cell: (step) => formatUsd(step.cost_usd, locale),
    },
    {
      id: 'finished',
      header: t('Finished'),
      cell: (step) => formatTimestampToDate(step.finished_at),
    },
  ]

  return (
    <div className='space-y-3'>
      <dl className='grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]'>
        <dt className='text-muted-foreground'>{t('Current step')}</dt>
        <dd>
          {progress.current
            ? codeLabel(t, REGISTRATION_STEPS, progress.current)
            : '-'}
        </dd>
        <dt className='text-muted-foreground'>{t('Requests')}</dt>
        <dd>{formatNumber(progress.requests ?? 0, locale)}</dd>
        <dt className='text-muted-foreground'>{t('Estimated cost')}</dt>
        <dd>{formatUsd(run.cost_estimate, locale)}</dd>
      </dl>
      <StaticDataTable
        columns={columns}
        data={progress.steps ?? []}
        getRowKey={(step) => step.name}
        emptyContent={t('No step finished yet')}
        className='overflow-x-auto'
      />
      {resumable && (
        <Button
          variant='outline'
          size='sm'
          onClick={() => setConfirmResume(true)}
        >
          {t('Resume registration')}
        </Button>
      )}
      <ConfirmDialog
        open={confirmResume}
        onOpenChange={setConfirmResume}
        title={t('Resume registration')}
        desc={t(
          'Resume this registration? It continues to spend the registration budget.'
        )}
        isLoading={resume.isPending}
        handleConfirm={() =>
          resume.mutate(run.id, { onSuccess: () => setConfirmResume(false) })
        }
      />
    </div>
  )
}
