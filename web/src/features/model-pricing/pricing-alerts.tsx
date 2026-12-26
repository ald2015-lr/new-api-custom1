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
import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  getServerErrorStatus,
  getServerMessage,
} from '@/lib/server-error-message'

import {
  modelPricingRefusals,
  type ModelPricingProblem,
  type ModelPricingRefusal,
} from './api'

/** Stored prices that nothing is charged with until somebody repairs them. */
export function PricingProblemsAlert(props: {
  problems?: ModelPricingProblem[]
}) {
  const { t } = useTranslation()
  if (!props.problems?.length) return null
  return (
    <Alert variant='destructive' className='mb-3 shrink-0'>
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

/** Models whose price is not the one the page showed before. */
export function PriceSurpriseAlert(props: { text: string; models: string[] }) {
  if (props.models.length === 0) return null
  return (
    <Alert className='mb-3 shrink-0 border-amber-500/40 bg-amber-500/10 text-amber-900 dark:text-amber-100'>
      <AlertDescription className='text-inherit'>
        <p className='font-medium'>{props.text}</p>
        <p className='max-h-24 overflow-y-auto break-all'>
          {props.models.join(', ')}
        </p>
      </AlertDescription>
    </Alert>
  )
}

/** The model and what is wrong with it; the server often names it itself. */
function refusalText(t: TFunction, refusal: ModelPricingRefusal): string {
  const model = refusal.model_name
  if (refusal.code === 'conflict') {
    return t('{{model}}: changed after this page loaded its price', { model })
  }
  const reason = getServerMessage(refusal) ?? ''
  return reason.includes(model) ? reason : `${model}: ${reason}`
}

/**
 * What became of a save that failed, every model because of which it was
 * refused, and a way to go on from the prices that are saved now.
 */
export function FailedSaveAlert(props: {
  error: unknown
  /** Whether it, or one before it, may be stored all the same. */
  uncertain: boolean
  /** Whether that is one before a save that succeeded. */
  isOvertaken?: boolean
  isReloading: boolean
  onReload: () => void
}) {
  const { t } = useTranslation()
  const refusals = modelPricingRefusals(props.error)
  let problem = t('Nothing was saved.')
  const isConflict =
    getServerErrorStatus(props.error) === 409 ||
    refusals.some((refusal) => refusal.code === 'conflict')
  if (isConflict) {
    problem = t(
      'Some prices are no longer the ones this page loaded, so nothing was saved. Reload them: your other unsaved changes stay.'
    )
  } else if (props.uncertain && props.isOvertaken) {
    problem = t(
      'An earlier save still has no answer. It may still be running and change the prices of its models. Reload the prices to see what became of it.'
    )
  } else if (props.uncertain) {
    problem = t(
      'The server did not answer. The save may still be running, so it is not known yet whether the prices were saved. You can safely save the same prices again.'
    )
  } else if (refusals.length > 1) {
    problem = t('Nothing was saved because of these {{count}} models', {
      count: refusals.length,
    })
  }
  return (
    <Alert variant='destructive' className='mb-3 shrink-0'>
      <AlertDescription>
        <div className='flex flex-wrap items-center gap-3'>
          <span className='min-w-0'>{problem}</span>
          <Button
            variant='outline'
            size='sm'
            disabled={props.isReloading}
            onClick={props.onReload}
          >
            {t('Reload pricing')}
          </Button>
        </div>
        {refusals.length > 0 && (
          <ul className='mt-2 max-h-40 list-disc overflow-y-auto pl-4 break-words'>
            {refusals.map((refusal) => (
              <li key={refusal.model_name}>{refusalText(t, refusal)}</li>
            ))}
          </ul>
        )}
      </AlertDescription>
    </Alert>
  )
}
