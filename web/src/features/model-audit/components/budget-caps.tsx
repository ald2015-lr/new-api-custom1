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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { MAX_DAILY_BUDGET_USD, OPTION_KEYS } from '../constants'
import { useCanWriteModelAudit } from '../hooks/use-can-write-model-audit'
import { modelAuditKeys, useBudget } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import type { BudgetResponse } from '../types'
import { NumberInput } from './number-input'

const capSchema = z
  .number('Enter an amount above 0 and at most 100,000')
  .gt(0, 'Enter an amount above 0 and at most 100,000')
  .max(MAX_DAILY_BUDGET_USD, 'Enter an amount above 0 and at most 100,000')

const budgetCapsSchema = z.object({
  e2e: capSchema,
  reference: capSchema,
  quick: capSchema,
})
type BudgetCapsValues = z.infer<typeof budgetCapsSchema>

// The quick-check cap first: quick checks are the default audit.
const CAP_FIELDS = [
  {
    name: 'quick',
    optionKey: OPTION_KEYS.quickBudget,
    labelKey: 'Daily quick-check budget (USD)',
  },
  {
    name: 'e2e',
    optionKey: OPTION_KEYS.e2eBudget,
    labelKey: 'Daily end-to-end budget (USD)',
  },
  {
    name: 'reference',
    optionKey: OPTION_KEYS.referenceBudget,
    labelKey: 'Daily reference budget (USD)',
  },
] as const

/** The quick-check cap is in USD whatever budget_unit says (spec 3.5). */
const QUICK_CAP_FIELDS = CAP_FIELDS.filter((field) => field.name === 'quick')

function todaySpend(budget: BudgetResponse, pool: string) {
  const row = budget.days?.find(
    (day) => day.day_start === budget.today && day.pool === pool
  )
  return { usd: row?.spent_usd ?? 0, tokens: row?.spent_tokens ?? 0 }
}

/**
 * Today's spend against the daily caps. USD caps are edited here; caps set
 * in tokens (budget_unit) are shown read-only, and the quick-check cap,
 * always in USD, stays editable.
 */
export function BudgetCaps() {
  const { t, i18n } = useTranslation()
  const canWrite = useCanWriteModelAudit()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const budgetQuery = useBudget()
  const optionsQuery = useSystemOptions()
  const updateOption = useUpdateOption()
  const budget = budgetQuery.data
  const options = optionsQuery.data?.data ?? []
  const storedValue = (key: string, fallback: number | undefined) => {
    const text = options.find((option) => option.key === key)?.value
    return text != null && text !== '' ? Number(text) : (fallback ?? 0)
  }
  const storedE2E = storedValue(OPTION_KEYS.e2eBudget, budget?.caps.e2e_usd)
  const storedReference = storedValue(
    OPTION_KEYS.referenceBudget,
    budget?.caps.reference_usd
  )
  const storedQuick = storedValue(
    OPTION_KEYS.quickBudget,
    budget?.caps.quick_usd ?? 1
  )

  const form = useForm<BudgetCapsValues>({
    resolver: zodResolver(budgetCapsSchema),
    defaultValues: {
      e2e: storedE2E,
      reference: storedReference,
      quick: storedQuick,
    },
  })

  useEffect(() => {
    form.reset({
      e2e: storedE2E,
      reference: storedReference,
      quick: storedQuick,
    })
  }, [form, storedE2E, storedReference, storedQuick])

  if (!budget) {
    return budgetQuery.isError ? (
      <ErrorState onRetry={() => void budgetQuery.refetch()} />
    ) : (
      <LoadingState />
    )
  }

  const tokensUnit = budget.unit === 'tokens'
  const fields = tokensUnit ? QUICK_CAP_FIELDS : CAP_FIELDS
  const tokenPools = [
    {
      pool: 'e2e',
      labelKey: 'End-to-end audit',
      cap: budget.caps.e2e_tokens,
    },
    {
      pool: 'reference',
      labelKey: 'Reference',
      cap: budget.caps.reference_tokens,
    },
  ]

  const stored: BudgetCapsValues = {
    e2e: storedE2E,
    reference: storedReference,
    quick: storedQuick,
  }
  const onSubmit = (values: BudgetCapsValues) => {
    for (const field of fields) {
      if (values[field.name] === stored[field.name]) continue
      updateOption.mutate(
        { key: field.optionKey, value: String(values[field.name]) },
        {
          onSuccess: () => {
            void queryClient.invalidateQueries({
              queryKey: modelAuditKeys.overview,
            })
            void queryClient.invalidateQueries({
              queryKey: modelAuditKeys.budget,
            })
          },
        }
      )
    }
  }

  return (
    <div className='space-y-3'>
      {tokensUnit && (
        <div className='space-y-2 text-sm'>
          <p className='text-muted-foreground'>
            {t(
              'Caps are set in tokens (budget_unit). This page edits USD caps only.'
            )}
          </p>
          <dl className='grid gap-1 sm:grid-cols-2'>
            {tokenPools.map((entry) => (
              <div key={entry.pool}>
                <dt className='text-muted-foreground'>{t(entry.labelKey)}</dt>
                <dd>
                  {t('Spent today')}:{' '}
                  {formatNumber(todaySpend(budget, entry.pool).tokens, locale)}{' '}
                  / {formatNumber(entry.cap, locale)}
                </dd>
              </div>
            ))}
          </dl>
        </div>
      )}
      <Form {...form}>
        <form
          noValidate
          className='grid gap-3 sm:grid-cols-2'
          onSubmit={(event) => {
            event.stopPropagation()
            void form.handleSubmit(onSubmit)(event)
          }}
        >
          {fields.map((field) => (
            <FormField
              key={field.name}
              control={form.control}
              name={field.name}
              render={({ field: input }) => (
                <FormItem>
                  <FormLabel>{t(field.labelKey)}</FormLabel>
                  <FormControl>
                    <NumberInput
                      name={input.name}
                      ref={input.ref}
                      onBlur={input.onBlur}
                      value={input.value}
                      onValueChange={input.onChange}
                    />
                  </FormControl>
                  <FormDescription>
                    {t('Spent today')}:{' '}
                    {formatUsd(todaySpend(budget, field.name).usd, locale)}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          ))}
          <div className='sm:col-span-2'>
            <Button
              type='submit'
              size='sm'
              disabled={
                !canWrite || !form.formState.isDirty || updateOption.isPending
              }
            >
              {t('Save')}
            </Button>
          </div>
        </form>
      </Form>
    </div>
  )
}
