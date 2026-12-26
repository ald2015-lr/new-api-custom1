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
import { useDeferredValue, useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { Textarea } from '@/components/ui/textarea'
import {
  planBatchPricing,
  type BatchPriceEdit,
} from '@/features/model-pricing/batch-pricing'
import {
  parsePriceTable,
  type PriceTableProblem,
} from '@/features/model-pricing/price-table'
import type {
  PricingOptions,
  PricingValues,
} from '@/features/model-pricing/pricing'
import { PricingCurrencySelector } from '@/features/model-pricing/pricing-currency-selector'
import { usePricingCurrency } from '@/features/model-pricing/use-pricing-currency'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { BatchPricingSummary, LeftOutList } from './batch-pricing-summary'
import { useBatchPricingContext } from './use-batch-pricing-context'

/** Takes over per-token prices pasted from a spreadsheet, in the draft only. */
export function PriceTableDialog(props: {
  /** Every model that has a price or is served by an enabled channel. */
  knownModels: ReadonlySet<string>
  savedOptions: PricingOptions
  draftOptions: PricingOptions
  taskModels: ReadonlySet<string>
  onApply: (changes: ReadonlyMap<string, PricingValues>) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const textId = useId()
  const textRef = useRef<HTMLTextAreaElement>(null)
  const [text, setText] = useState('')
  const deferredText = useDeferredValue(text)
  const { currency, siteCurrency } = usePricingCurrency()
  const { knownModels } = props
  const table = useMemo(
    () => parsePriceTable(deferredText, knownModels, currency),
    [deferredText, knownModels, currency]
  )
  const names = useMemo(() => table.rows.map((row) => row.name), [table])
  const { context, error, retry } = useBatchPricingContext({ ...props, names })
  const plan = useMemo(
    () =>
      context &&
      planBatchPricing(
        table.rows.map((row): [string, BatchPriceEdit] => [
          row.name,
          { kind: 'token', ...row.prices },
        ]),
        context
      ),
    [table, context]
  )
  const problems = useMemo(() => {
    const lines = new Map(table.rows.map((row) => [row.name, row.line]))
    const skipped = (plan?.skipped ?? []).map((item): PriceTableProblem => ({
      line: lines.get(item.name) ?? 0,
      ...item,
    }))
    return [...table.problems, ...skipped].sort((a, b) => a.line - b.line)
  }, [table, plan])
  const changeCount = plan?.changes.size ?? 0
  const empty = deferredText.trim() === ''

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      disablePointerDismissal
      title={t('Paste a price table')}
      description={t(
        'Nothing is saved yet. The new prices join the unsaved changes, which you check and save as usual.'
      )}
      contentClassName='sm:max-w-3xl'
      initialFocus={textRef}
      footer={
        <>
          <Button type='button' variant='outline' onClick={props.onClose}>
            {t('Cancel')}
          </Button>
          <Button
            type='button'
            disabled={changeCount === 0 || deferredText !== text}
            onClick={() => plan && props.onApply(plan.changes)}
          >
            {t('Apply to {{count}} models', { count: changeCount })}
          </Button>
        </>
      }
    >
      <PricingCurrencySelector siteCurrency={siteCurrency} />
      <p className='mb-4 text-2xl font-semibold'>
        {t('Prices in {{currency}} per 1M tokens', {
          currency: currency.label,
        })}
      </p>
      <Field className='gap-2'>
        <FieldLabel htmlFor={textId}>{t('Price table')}</FieldLabel>
        <Textarea
          ref={textRef}
          id={textId}
          aria-describedby={`${textId}-help`}
          value={text}
          rows={8}
          spellCheck={false}
          className='max-h-72 font-mono text-sm'
          placeholder={'model-a, 3, 15, 0.3, 3.75\nmodel-b, 0.5, 1.5'}
          onChange={(event) => setText(event.target.value)}
        />
        <FieldDescription id={`${textId}-help`}>
          {t(
            'One model per line: name, input, output, cache read, cache write. The cache prices can be left out: cached tokens then cost the input price. Columns are separated by tabs, commas or semicolons.'
          )}
        </FieldDescription>
      </Field>

      <div className='mt-5 space-y-4'>
        {error && (
          <ErrorState
            className='min-h-0'
            description={getServerErrorMessage(error)}
            onRetry={retry}
          />
        )}
        {!context && !error && <LoadingState className='min-h-0' />}
        {table.refusal && (
          <Alert variant='destructive'>
            <AlertDescription>
              <p>
                {t('Nothing is taken over because of line {{line}}.', {
                  line: table.refusal.line,
                })}
              </p>
              <p>{t(table.refusal.reason, table.refusal.values)}</p>
            </AlertDescription>
          </Alert>
        )}
        {!empty && !table.refusal && plan && context && (
          <>
            <div role='status'>
              <p className='text-base font-semibold'>
                {t(
                  '{{taken}} lines are taken over, {{skipped}} are left out.',
                  {
                    taken: changeCount + plan.unchanged.length,
                    skipped: problems.length,
                  }
                )}
              </p>
              {plan.unchanged.length > 0 && (
                <p className='text-muted-foreground text-sm'>
                  {t('{{count}} of them already have this price.', {
                    count: plan.unchanged.length,
                  })}
                </p>
              )}
              {table.headerLine !== undefined && (
                <p className='text-muted-foreground text-sm'>
                  {t('Line {{line}} is read as the header.', {
                    line: table.headerLine,
                  })}
                </p>
              )}
            </div>
            <LeftOutList
              title={t('Lines left out')}
              items={problems.map((problem) => ({
                name: `${t('Line {{line}}', { line: problem.line })} · ${problem.name}`,
                reason: t(problem.reason, problem.values),
              }))}
            />
            <BatchPricingSummary
              changes={plan.changes}
              notices={plan.notices}
              saved={context.saved}
            />
          </>
        )}
      </div>
    </Dialog>
  )
}
