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

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'

import { modelPricingRefusals, type ModelPricingProblem } from './api'

/** Stored prices that nothing is charged with until somebody repairs them. */
export function PricingProblemsAlert(props: {
  problems?: ModelPricingProblem[]
}) {
  const { t } = useTranslation()
  if (!props.problems?.length) return null
  return (
    <Alert variant='destructive' className='shrink-0'>
      <AlertTitle>{t('Some stored prices cannot be used')}</AlertTitle>
      <AlertDescription>
        <p>{t('The other prices work and can be saved as usual.')}</p>
        <ul className='max-h-40 list-disc overflow-y-auto pl-4 break-words'>
          {props.problems.map((problem) => (
            <li key={problem.key}>
              {problem.models
                ? t(
                    '{{key}}: the values of {{models}} are not prices. Save these models again.',
                    { key: problem.key, models: problem.models.join(', ') }
                  )
                : t(
                    '{{key}}: the stored setting is damaged. The prices it holds are not known, and none can be added until it is repaired.',
                    { key: problem.key }
                  )}
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  )
}

/** Every model because of which a save was refused; one is in the error text. */
export function PricingRefusalsAlert(props: { error: unknown }) {
  const { t } = useTranslation()
  const refusals = modelPricingRefusals(props.error)
  if (refusals.length < 2) return null
  return (
    <Alert variant='destructive' className='shrink-0'>
      <AlertTitle>
        {t('Nothing was saved because of these {{count}} models', {
          count: refusals.length,
        })}
      </AlertTitle>
      <AlertDescription>
        <ul className='max-h-40 list-disc overflow-y-auto pl-4 break-words'>
          {refusals.map((refusal) => (
            <li key={refusal.model_name}>
              {refusal.code === 'conflict'
                ? t('{{model}}: changed by somebody else in the meantime', {
                    model: refusal.model_name,
                  })
                : `${refusal.model_name}: ${refusal.message}`}
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  )
}
