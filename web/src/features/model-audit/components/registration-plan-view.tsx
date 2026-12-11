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

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { REGISTRATION_STEPS, codeLabel } from '../constants'
import { formatUsd } from '../lib/format'
import type { PlanStep, RegistrationPlan } from '../types'

/**
 * A registration estimate: its steps, totals and expected FC batches. A
 * step's note is English server text and is not shown.
 */
export function RegistrationPlanView(props: { plan: RegistrationPlan }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const plan = props.plan

  const columns: StaticDataTableColumn<PlanStep>[] = [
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
      id: 'tokens',
      header: t('Tokens (input / output)'),
      cell: (step) =>
        `${formatNumber(step.input_tokens, locale)} / ${formatNumber(step.output_tokens, locale)}`,
    },
    {
      id: 'cost',
      header: t('Estimated cost'),
      cell: (step) => formatUsd(step.cost_usd, locale),
    },
  ]

  return (
    <div className='space-y-3'>
      <dl className='grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr]'>
        <dt className='text-muted-foreground'>{t('Requests')}</dt>
        <dd>{formatNumber(plan.requests, locale)}</dd>
        <dt className='text-muted-foreground'>
          {t('Tokens (input / output)')}
        </dt>
        <dd>
          {formatNumber(plan.input_tokens, locale)} /{' '}
          {formatNumber(plan.output_tokens, locale)}
        </dd>
        <dt className='text-muted-foreground'>{t('Estimated cost')}</dt>
        <dd>
          {formatUsd(plan.cost_usd, locale)} / {formatUsd(plan.max_usd, locale)}
        </dd>
      </dl>
      <p className='text-sm'>
        {t('Expected FC batches: {{batches}}', {
          batches: formatNumber(plan.fc_batches_max, locale),
        })}
      </p>
      <StaticDataTable
        columns={columns}
        data={plan.steps ?? []}
        getRowKey={(step) => step.name}
        className='overflow-x-auto'
      />
    </div>
  )
}
