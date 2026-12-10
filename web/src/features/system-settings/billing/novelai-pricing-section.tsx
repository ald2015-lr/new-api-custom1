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
import { Info } from 'lucide-react'
import { useMemo } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription } from '@/components/ui/alert'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon } from '@/components/ui/input-group'
import { Switch } from '@/components/ui/switch'
import {
  USD_PRICING_CURRENCY,
  formatPricingAmount,
  getSitePricingCurrency,
  isValidPricingCurrency,
} from '@/features/model-pricing/currency'
import { PricingAmountInput } from '@/features/model-pricing/pricing-amount-input'
import { useSystemConfigStore } from '@/stores/system-config-store'

import {
  SettingsForm,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useUpdateOption } from '../hooks/use-update-option'
import {
  NOVELAI_MIN_GROUP_RATIO_DEFAULT,
  NOVELAI_PRICE_ROWS,
  NOVELAI_PRICING_KEY,
  createNovelAIPricingSchema,
  novelAIDefaultPriceUSD,
  parseNovelAIPricing,
  serializeNovelAIPricing,
  type NovelAIPricingFormInput,
} from './novelai-pricing'

type NovelAIPricingSectionProps = {
  defaultValues: {
    /** Stored JSON string of `novelai_pricing`, the table in effect. */
    pricing: string
    /** The site's USDExchangeRate, which converts the CNY defaults. */
    usdExchangeRate: number
  }
}

export function NovelAIPricingSection(props: NovelAIPricingSectionProps) {
  const { t } = useTranslation()
  const updateOption = useUpdateOption()
  // Amounts are shown and entered in the site currency, converted as in the
  // model pricing editor; the option holds USD.
  const currencyConfig = useSystemConfigStore((state) => state.config.currency)
  const currency = useMemo(() => {
    const siteCurrency = getSitePricingCurrency(currencyConfig)
    return isValidPricingCurrency(siteCurrency)
      ? siteCurrency
      : USD_PRICING_CURRENCY
  }, [currencyConfig])

  const schema = useMemo(
    () =>
      createNovelAIPricingSchema((usd) => formatPricingAmount(usd, currency)),
    [currency]
  )
  const formDefaults = useMemo(
    () =>
      parseNovelAIPricing(
        props.defaultValues.pricing,
        props.defaultValues.usdExchangeRate
      ),
    [props.defaultValues.pricing, props.defaultValues.usdExchangeRate]
  )
  const form = useForm<NovelAIPricingFormInput>({
    resolver: zodResolver(schema),
    defaultValues: formDefaults,
  })
  useResetForm(form, formDefaults)
  const isSaving = updateOption.isPending || form.formState.isSubmitting

  const onSubmit = async (values: NovelAIPricingFormInput) => {
    try {
      await updateOption.mutateAsync({
        key: NOVELAI_PRICING_KEY,
        value: serializeNovelAIPricing(values),
      })
    } catch {
      // useUpdateOption already shows the server's reason; keep the edits.
      return
    }
    form.reset(values)
  }

  return (
    <SettingsSection title={t('NovelAI Pricing')}>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)} autoComplete='off'>
          {/* Saving the table unchanged is allowed: it keeps the defaults
              from following later changes of the exchange rate. */}
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={isSaving}
            saveLabel='Save NovelAI pricing'
          />

          <Alert role='note' data-settings-form-span='full'>
            <Info aria-hidden='true' />
            <AlertDescription>
              <ul className='list-disc space-y-1 pl-4'>
                <li>
                  {t(
                    "When on, requests served by a NovelAI channel, and requests for nai-diffusion-* models on any channel, are billed by this table instead of the model's own price, from the user's balance like other models. Group ratios apply, but not below the lowest group ratio set here."
                  )}
                </li>
                <li>
                  {t(
                    'The first image of a request within the free size is billed at its image price; everything else NovelAI charges Anlas for is billed per Anlas. Users need balance for the most a request can cost, and what it does not use is refunded.'
                  )}
                </li>
                <li>
                  {currency.label === USD_PRICING_CURRENCY.label
                    ? t('Prices are in USD.')
                    : t(
                        'Prices are entered in {{currency}} and saved in USD at the site exchange rate (1 USD = {{rate}} {{currency}}).',
                        {
                          currency: currency.label,
                          rate: String(currency.exchangeRate),
                        }
                      )}
                </li>
              </ul>
            </AlertDescription>
          </Alert>

          <FormField
            control={form.control}
            name='enabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Bill NovelAI requests by this table')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      "Off: NovelAI requests are billed by each model's own price, as before."
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='free_only'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Use only the free allowance by default')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      "On: NovelAI requests of tokens that follow the site default never spend Anlas. They are generated within NovelAI Opus's free limits (up to 1 MP and 28 steps, one image per call, no HD, Enhance Max or upscale) and billed at this table's image prices, or at each model's own price while this table is off. A request that cannot be generated free is refused at no charge, and so is every edit (image-to-image or inpainting) while this table is on and “Bill edits within the free size as images” is off. Each token can override this."
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          {NOVELAI_PRICE_ROWS.map((row) => {
            const defaultUSD = novelAIDefaultPriceUSD(
              row,
              props.defaultValues.usdExchangeRate
            )
            return (
              <FormField
                key={row.field}
                control={form.control}
                name={row.field}
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t(row.labelKey)}</FormLabel>
                    <InputGroup className='has-[[data-pricing-error]]:h-auto has-[[data-pricing-error]]:flex-wrap'>
                      <InputGroupAddon>{currency.symbol}</InputGroupAddon>
                      <FormControl>
                        <PricingAmountInput
                          {...field}
                          currency={currency}
                          grouped
                          onChange={field.onChange}
                        />
                      </FormControl>
                      <InputGroupAddon align='inline-end'>
                        {t(row.unitKey)}
                      </InputGroupAddon>
                    </InputGroup>
                    <FormDescription>
                      {t(row.descriptionKey)}{' '}
                      {t('Default: {{value}}', {
                        value: formatPricingAmount(defaultUSD, currency),
                      })}
                    </FormDescription>
                    <FormMessage />
                  </FormItem>
                )}
              />
            )
          })}

          <FormField
            control={form.control}
            name='min_group_ratio'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Lowest group ratio')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    inputMode='decimal'
                    step='any'
                    {...field}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    "NovelAI bills use the user's group ratio, but at least this value (0 to 1). A group whose ratio is 0 stays free."
                  )}{' '}
                  {t('Default: {{value}}', {
                    value: String(NOVELAI_MIN_GROUP_RATIO_DEFAULT),
                  })}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='edits_free_on_opus'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Bill edits within the free size as images')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      "On: image-to-image and inpainting within the free size are billed at the model's image price, as NovelAI Opus generates them without Anlas. Off: they are billed per Anlas."
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />
        </SettingsForm>
      </Form>
    </SettingsSection>
  )
}
