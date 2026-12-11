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
  /** The plan's step names, the denominator of the bar. */
  stepNames: string[]
}

/** A started registration, polled every 5 s while it runs. */
export function RegistrationProgress(props: RegistrationProgressProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const runQuery = useRun(props.runId, 5000)
  const run = runQuery.data
  if (!run) return <LoadingState size='sm' />

  const progress = run.progress ?? {}
  const completed = progress.completed ?? []
  const total = Math.max(props.stepNames.length, 1)
  const percent = Math.min(100, Math.round((completed.length / total) * 100))
  const message = progress.error_message

  return (
    <div className='space-y-3' aria-live='polite'>
      <StatusBadge
        label={codeLabel(t, RUN_STATUSES, run.status)}
        variant={codeVariant(RUN_STATUSES, run.status)}
        copyable={false}
      />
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
