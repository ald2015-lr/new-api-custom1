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
import { useQuery } from '@tanstack/react-query'
import { useDeferredValue, useMemo } from 'react'
import { useForm, useWatch, type Resolver } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Combobox } from '@/components/ui/combobox'
import { Field, FieldLabel } from '@/components/ui/field'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from '@/components/ui/input-group'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { previewModelPricingConversion } from '@/features/model-pricing/api'
import {
  copiedModelPrice,
  expressionPrice,
  hasModelPrice,
  isTaskPricedModel,
  planBatchPricing,
  type BatchPriceEdit,
} from '@/features/model-pricing/batch-pricing'
import type {
  PricingOptions,
  PricingValues,
} from '@/features/model-pricing/pricing'
import { PricingAmountInput } from '@/features/model-pricing/pricing-amount-input'
import { PricingCurrencySelector } from '@/features/model-pricing/pricing-currency-selector'
import { usePricingCurrency } from '@/features/model-pricing/use-pricing-currency'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { BatchPricingSummary, LeftOutList } from './batch-pricing-summary'
import { PriceInput } from './model-pricing-inputs'
import { roundPrice } from './pricing-format'
import { useBatchPricingContext } from './use-batch-pricing-context'

const amount = z
  .string()
  .trim()
  .min(1)
  .transform(Number)
  .pipe(z.number().nonnegative())
const optionalAmount = z
  .string()
  .trim()
  .transform((value) => (value === '' ? undefined : Number(value)))
  .pipe(z.number().nonnegative().optional())
const factor = z
  .string()
  .trim()
  .min(1, 'Enter a number.')
  .transform(Number)
  .pipe(z.number('Enter a number.'))

const batchPricingSchema = z.discriminatedUnion('way', [
  z.object({
    way: z.literal('token'),
    input: amount,
    output: amount,
    cacheRead: optionalAmount,
    cacheWrite: optionalAmount,
  }),
  z.object({ way: z.literal('request'), price: amount }),
  z.object({
    way: z.literal('percent'),
    percent: factor.refine(
      (value) => value > -100,
      'The cut must be less than 100%. To make models free, enter 0 under Same price.'
    ),
  }),
  z.object({
    way: z.literal('multiplier'),
    multiplier: factor.refine(
      (value) => value > 0,
      'The multiplier must be above 0. To make models free, enter 0 under Same price.'
    ),
  }),
  z.object({ way: z.literal('copy'), source: z.string().min(1) }),
])
type BatchPricingInput = {
  way: 'token' | 'request' | 'percent' | 'multiplier' | 'copy'
  input: string
  output: string
  cacheRead: string
  cacheWrite: string
  price: string
  percent: string
  multiplier: string
  source: string
}

const TABS = {
  same: { label: 'Same price', way: 'token' },
  factor: { label: 'Raise or lower', way: 'percent' },
  copy: { label: 'Copy a model', way: 'copy' },
} as const
const TAB_BY_WAY = {
  token: 'same',
  request: 'same',
  percent: 'factor',
  multiplier: 'factor',
  copy: 'copy',
} as const

/** Changes the price of all ticked models at once, in the draft only. */
export function BatchPricingDialog(props: {
  names: string[]
  savedOptions: PricingOptions
  draftOptions: PricingOptions
  taskModels: ReadonlySet<string>
  onApply: (changes: ReadonlyMap<string, PricingValues>) => void
  onClose: () => void
}) {
  const { t } = useTranslation()
  const { currency, siteCurrency } = usePricingCurrency()
  const { context, error, retry } = useBatchPricingContext(props)
  const form = useForm<BatchPricingInput>({
    // The form keeps the fields of every way and is never submitted: the
    // schema validates, and reads below, only those of the chosen way.
    resolver: zodResolver(
      batchPricingSchema
    ) as unknown as Resolver<BatchPricingInput>,
    mode: 'onChange',
    defaultValues: {
      way: 'token',
      input: '',
      output: '',
      cacheRead: '',
      cacheWrite: '',
      price: '',
      percent: '',
      multiplier: '',
      source: '',
    },
  })
  const values = useWatch({ control: form.control }) as BatchPricingInput
  const { way, source } = values

  const sources = useMemo(
    () =>
      context
        ? [...context.saved]
            .filter(
              ([name, price]) =>
                hasModelPrice(price) && !isTaskPricedModel(name, context)
            )
            .map(([name]) => ({ value: name, label: name }))
            .sort((a, b) => a.label.localeCompare(b.label))
        : [],
    [context]
  )
  const sourcePrice = context?.saved.get(source)
  const copied = useMemo(
    () => (sourcePrice ? copiedModelPrice(sourcePrice) : null),
    [sourcePrice]
  )
  const conversion = useQuery({
    queryKey: ['model-pricing-conversion', source, sourcePrice],
    queryFn: () =>
      previewModelPricingConversion({
        model_name: source,
        pricing: sourcePrice ?? {},
      }),
    enabled: way === 'copy' && sourcePrice !== undefined && copied === null,
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
    refetchOnWindowFocus: false,
    meta: { errorToast: false },
  })
  let sourceRefusal = ''
  if (way === 'copy' && copied === null) {
    if (conversion.isError) {
      sourceRefusal = getServerErrorMessage(conversion.error)
    } else if (conversion.data && !conversion.data.expression) {
      sourceRefusal = t(
        conversion.data.unsupported_reason ??
          'Failed to prepare pricing conversion'
      )
    }
  }
  const convertedExpression = conversion.data?.expression

  const edit = useMemo<BatchPriceEdit | null>(() => {
    const parsed = batchPricingSchema.safeParse(values)
    if (!parsed.success) return null
    const data = parsed.data
    switch (data.way) {
      case 'token':
        return {
          kind: 'token',
          input: data.input,
          output: data.output,
          cacheRead: data.cacheRead,
          cacheWrite: data.cacheWrite,
        }
      case 'request':
        return { kind: 'request', price: data.price }
      case 'percent':
        return {
          kind: 'multiply',
          factor: roundPrice((100 + data.percent) / 100),
        }
      case 'multiplier':
        return { kind: 'multiply', factor: data.multiplier }
      default: {
        if (copied) return { kind: 'copy', price: copied }
        return convertedExpression
          ? { kind: 'copy', price: expressionPrice(convertedExpression) }
          : null
      }
    }
  }, [values, copied, convertedExpression])
  const deferredEdit = useDeferredValue(edit)
  const { names } = props
  const plan = useMemo(
    () =>
      deferredEdit && context
        ? planBatchPricing(
            names.map((name) => [name, deferredEdit]),
            context
          )
        : null,
    [deferredEdit, context, names]
  )
  const changeCount = plan?.changes.size ?? 0
  const upToDate = deferredEdit === edit

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      disablePointerDismissal
      title={t('Change the price of {{count}} models', {
        count: names.length,
      })}
      description={t(
        'Nothing is saved yet. The new prices join the unsaved changes, which you check and save as usual.'
      )}
      contentClassName='sm:max-w-3xl'
      footer={
        <>
          <Button type='button' variant='outline' onClick={props.onClose}>
            {t('Cancel')}
          </Button>
          <Button
            type='button'
            disabled={changeCount === 0 || !upToDate}
            onClick={() => plan && props.onApply(plan.changes)}
          >
            {t('Apply to {{count}} models', { count: changeCount })}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          autoComplete='off'
          className='space-y-5'
          onSubmit={(event) => event.preventDefault()}
        >
          <Tabs
            value={TAB_BY_WAY[way]}
            onValueChange={(tab) =>
              form.setValue('way', TABS[tab as keyof typeof TABS].way)
            }
          >
            <TabsList className='w-full'>
              {Object.entries(TABS).map(([tab, option]) => (
                <TabsTrigger key={tab} value={tab}>
                  {t(option.label)}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>

          {(way === 'token' || way === 'request') && (
            <div>
              <PricingCurrencySelector siteCurrency={siteCurrency} />
              <WayToggle
                label={t('Billing')}
                value={way}
                options={{ token: 'Per token', request: 'Per call' }}
                onChange={(next) => form.setValue('way', next)}
              />
            </div>
          )}

          {way === 'token' && (
            <div className='grid gap-4 sm:grid-cols-2'>
              {(
                [
                  ['input', 'Input price'],
                  ['output', 'Output price'],
                  ['cacheRead', 'Cache read price'],
                  ['cacheWrite', 'Cache write price'],
                ] as const
              ).map(([name, label]) => (
                <FormField
                  key={name}
                  control={form.control}
                  name={name}
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>
                        {t(label)}
                        {name.startsWith('cache') && (
                          <span className='text-muted-foreground font-normal'>
                            ({t('Optional')})
                          </span>
                        )}
                      </FormLabel>
                      <PriceInput
                        aria-label={t(label)}
                        currency={currency}
                        value={field.value}
                        onChange={field.onChange}
                      />
                    </FormItem>
                  )}
                />
              ))}
              <p className='text-muted-foreground text-xs sm:col-span-2'>
                {t(
                  'An empty cache price means cached tokens cost the input price. Enter 0 to make them free.'
                )}
              </p>
            </div>
          )}

          {way === 'request' && (
            <FormField
              control={form.control}
              name='price'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Price per request')}</FormLabel>
                  <InputGroup className='has-[[data-pricing-error]]:h-auto has-[[data-pricing-error]]:flex-wrap'>
                    <InputGroupAddon>{currency.symbol}</InputGroupAddon>
                    <FormControl>
                      <PricingAmountInput
                        {...field}
                        grouped
                        currency={currency}
                      />
                    </FormControl>
                    <InputGroupAddon align='inline-end'>
                      {t('per request')}
                    </InputGroupAddon>
                  </InputGroup>
                  <FormDescription>
                    {t('Image models charge this price for every image.')}
                  </FormDescription>
                </FormItem>
              )}
            />
          )}

          {(way === 'percent' || way === 'multiplier') && (
            <div className='space-y-4'>
              <WayToggle
                label={t('Enter as')}
                value={way}
                options={{ percent: 'Percentage', multiplier: 'Multiplier' }}
                onChange={(next) => form.setValue('way', next)}
              />
              <FormField
                key={way}
                control={form.control}
                name={way}
                render={({ field, fieldState }) => (
                  <FormItem>
                    <FormLabel>
                      {way === 'percent' ? t('Change in %') : t('Multiplier')}
                    </FormLabel>
                    <InputGroup>
                      {way === 'multiplier' && (
                        <InputGroupAddon>×</InputGroupAddon>
                      )}
                      <FormControl>
                        <InputGroupInput
                          {...field}
                          inputMode={way === 'percent' ? 'text' : 'decimal'}
                          placeholder={way === 'percent' ? '+10 / -20' : '1.1'}
                          aria-invalid={fieldState.invalid || undefined}
                          onChange={(event) => {
                            const next = event.target.value
                            if (/^[+-]?\d*(?:\.\d*)?$/.test(next)) {
                              field.onChange(next)
                            }
                          }}
                        />
                      </FormControl>
                      {way === 'percent' && (
                        <InputGroupAddon align='inline-end'>%</InputGroupAddon>
                      )}
                    </InputGroup>
                    <FormDescription>
                      {edit?.kind === 'multiply'
                        ? t('New price = saved price × {{factor}}', {
                            factor: edit.factor,
                          })
                        : t(
                            'Every price of a model changes by the same factor, starting from its saved price.'
                          )}
                    </FormDescription>
                    <FormMessage />
                  </FormItem>
                )}
              />
            </div>
          )}

          {way === 'copy' && (
            <FormField
              control={form.control}
              name='source'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Copy the price of')}</FormLabel>
                  <Combobox
                    options={sources}
                    value={field.value}
                    onValueChange={(next) => field.onChange(next ?? '')}
                    placeholder={t('Search models...')}
                    emptyText={t('No matching models')}
                    aria-label={t('Copy the price of')}
                  />
                  <FormDescription>
                    {t(
                      'All models with a saved price are listed, except task models. The saved price is copied.'
                    )}
                    {copied?.ModelPrice !== undefined && (
                      <>
                        {' '}
                        {t('Image models charge this price for every image.')}
                      </>
                    )}
                  </FormDescription>
                </FormItem>
              )}
            />
          )}
        </form>
      </Form>

      <div className='mt-5 space-y-4'>
        {sourceRefusal && (
          <Alert variant='destructive'>
            <AlertDescription>
              <p>
                {t('The price of {{model}} cannot be copied.', {
                  model: source,
                })}
              </p>
              <p>{sourceRefusal}</p>
            </AlertDescription>
          </Alert>
        )}
        {error && (
          <ErrorState
            className='min-h-0'
            description={getServerErrorMessage(error)}
            onRetry={retry}
          />
        )}
        {!context && !error && <LoadingState className='min-h-0' />}
        {conversion.isFetching && <LoadingState className='min-h-0' />}
        {plan && context && (
          <>
            <p role='status' className='text-base font-semibold'>
              {t(
                '{{changed}} models change, {{unchanged}} already have this price, {{skipped}} are skipped.',
                {
                  changed: changeCount,
                  unchanged: plan.unchanged.length,
                  skipped: plan.skipped.length,
                }
              )}
            </p>
            <LeftOutList
              title={t('Skipped models')}
              items={plan.skipped.map((item) => ({
                name: item.name,
                reason: t(item.reason, item.values),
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

function WayToggle<Value extends string>(props: {
  label: string
  value: Value
  options: Partial<Record<Value, string>>
  onChange: (value: Value) => void
}) {
  const { t } = useTranslation()
  return (
    <Field className='gap-2'>
      <FieldLabel>{props.label}</FieldLabel>
      <ToggleGroup
        aria-label={props.label}
        value={[props.value]}
        spacing={2}
        variant='outline'
        onValueChange={(values) => {
          const next = values[0] as Value | undefined
          if (next) props.onChange(next)
        }}
      >
        {Object.entries<string | undefined>(props.options).map(
          ([value, label]) => (
            <ToggleGroupItem
              key={value}
              value={value}
              className='aria-pressed:border-primary aria-pressed:bg-accent px-3'
            >
              {t(label ?? value)}
            </ToggleGroupItem>
          )
        )}
      </ToggleGroup>
    </Field>
  )
}
