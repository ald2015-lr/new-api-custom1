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

import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import {
  REGISTRATION_STEPS,
  RUN_STATUSES,
  codeLabel,
  codeVariant,
} from '../constants'
import { useRun } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'

type RegistrationProgressProps = {
  runId: number
  /** The plan's estimated requests, the denominator of the bar. */
  plannedRequests: number
}

/**
 * A started registration, polled every 5 s while it runs. The bar counts the
 * requests of the completed steps against the plan's estimate and stays
 * below 100% until the run succeeded, as the server reports its progress:
 * a run names its steps per round and question, so their count does not
 * match the plan's steps.
 */
export function RegistrationProgress(props: RegistrationProgressProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const runQuery = useRun(props.runId, 5000)
  const run = runQuery.data
  // Polling stops after a failed read (the failure was toasted); retrying
  // reads the run again and resumes it.
  const retry = runQuery.isError ? (
    <Button
      type='button'
      size='sm'
      variant='outline'
      onClick={() => void runQuery.refetch()}
    >
      {t('Retry')}
    </Button>
  ) : null
  if (!run) return retry ?? <LoadingState size='sm' />

  const progress = run.progress ?? {}
  const planned = Math.max(props.plannedRequests, 1)
  const done =
    run.status === 'succeeded'
      ? planned
      : Math.min(progress.requests ?? 0, planned - 1)
  const percent = Math.round((done / planned) * 100)
  const message = progress.error_message

  return (
    <div className='space-y-3' aria-live='polite'>
      <div className='flex flex-wrap items-center gap-2'>
        <StatusBadge
          label={codeLabel(t, RUN_STATUSES, run.status)}
          variant={codeVariant(RUN_STATUSES, run.status)}
          copyable={false}
        />
        {retry}
      </div>
      <Progress value={percent} aria-label={t('Registration progress')} />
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
      {message && (
        <p className='text-destructive text-sm'>
          {t(message.key, message.params)}
        </p>
      )}
    </div>
  )
}
