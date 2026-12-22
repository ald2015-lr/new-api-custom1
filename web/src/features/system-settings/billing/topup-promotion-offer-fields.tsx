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
import { Trash2 } from 'lucide-react'
import { useWatch, type Control } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  promotionDiscountParams,
  promotionRateBp,
} from '@/features/wallet/lib/promotion'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { TopupPromotionFormValues } from './topup-promotions'

type TopupPromotionOfferFieldsProps = {
  control: Control<TopupPromotionFormValues>
  index: number
  canRemove: boolean
  onRemove: () => void
}

/** The fields of one offer in the promotion dialog. */
export function TopupPromotionOfferFields(
  props: TopupPromotionOfferFieldsProps
) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const offer = useWatch({
    control: props.control,
    name: `offers.${props.index}`,
  })
  const isDiscount = offer.kind === 'discount'
  const offerTitle = t('Offer {{index}}', { index: props.index + 1 })

  const rate = Number(offer.rate)
  const rateHint =
    offer.rate.trim() !== '' && rate > 0 && rate < 1
      ? t('Promo {{percent}}% off', {
          ...promotionDiscountParams(promotionRateBp(rate), locale),
        })
      : ''
  const bonus =
    Math.round((Number(offer.total) - Number(offer.minAmount)) * 100) / 100
  const bonusHint =
    offer.total.trim() !== '' && Number.isFinite(bonus) && bonus > 0
      ? t('Bonus: {{amount}}', { amount: formatNumber(bonus, locale) })
      : ''

  return (
    <div
      role='group'
      aria-label={offerTitle}
      className='space-y-3 rounded-lg border p-3'
    >
      <div className='flex items-center justify-between gap-2'>
        <span className='text-sm font-medium'>{offerTitle}</span>
        <Button
          type='button'
          variant='ghost'
          size='sm'
          onClick={props.onRemove}
          disabled={!props.canRemove}
          aria-label={t('Remove offer {{index}}', { index: props.index + 1 })}
        >
          <Trash2 aria-hidden='true' />
        </Button>
      </div>

      <div className='grid gap-3 sm:grid-cols-2'>
        <FormField
          control={props.control}
          name={`offers.${props.index}.kind`}
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Type')}</FormLabel>
              <Select
                items={[
                  { value: 'bonus', label: t('Bonus') },
                  {
                    value: 'discount',
                    label: t('Discount', { context: 'promotion' }),
                  },
                ]}
                value={field.value}
                onValueChange={(value) =>
                  value !== null && field.onChange(value)
                }
              >
                <FormControl>
                  <SelectTrigger className='w-full'>
                    <SelectValue />
                  </SelectTrigger>
                </FormControl>
                <SelectContent alignItemWithTrigger={false}>
                  <SelectGroup>
                    <SelectItem value='bonus'>{t('Bonus')}</SelectItem>
                    <SelectItem value='discount'>
                      {t('Discount', { context: 'promotion' })}
                    </SelectItem>
                  </SelectGroup>
                </SelectContent>
              </Select>
              <FormDescription>
                {isDiscount
                  ? t('The user pays less for the same amount.')
                  : t('The user pays the regular price and gets more.')}
              </FormDescription>
            </FormItem>
          )}
        />

        <FormField
          control={props.control}
          name={`offers.${props.index}.minAmount`}
          render={({ field }) => (
            <FormItem>
              <FormLabel>
                {isDiscount ? t('Minimum amount') : t('Top up')}
              </FormLabel>
              <FormControl>
                <Input
                  {...field}
                  type='number'
                  inputMode='numeric'
                  min={1}
                  step={1}
                  placeholder={t('e.g., 100')}
                />
              </FormControl>
              <FormDescription>
                {t('Applies to top-ups of this amount or more.')}
              </FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />

        {isDiscount ? (
          <FormField
            control={props.control}
            name={`offers.${props.index}.rate`}
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Pay rate')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    type='number'
                    inputMode='decimal'
                    min={0.0001}
                    max={0.9999}
                    step='any'
                    placeholder='0.8'
                  />
                </FormControl>
                <FormDescription>
                  {t('Share of the price the user pays, e.g. 0.8 for 20% off.')}
                  {rateHint && (
                    <span className='text-success ml-1 font-medium'>
                      {rateHint}
                    </span>
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        ) : (
          <FormField
            control={props.control}
            name={`offers.${props.index}.total`}
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Get')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    type='number'
                    inputMode='decimal'
                    step='any'
                    placeholder={t('e.g., 110')}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Credited for a top-up of that amount. Larger top-ups get the same bonus.'
                  )}
                  {bonusHint && (
                    <span className='text-success ml-1 font-medium'>
                      {bonusHint}
                    </span>
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        )}

        <FormField
          control={props.control}
          name={`offers.${props.index}.maxAmount`}
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Maximum amount')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  type='number'
                  inputMode='numeric'
                  min={0}
                  step={1}
                />
              </FormControl>
              <FormDescription>
                {t('0 = no limit. The same as the minimum = that amount only.')}
              </FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
      </div>

      <div className='grid gap-3 sm:grid-cols-2'>
        <FormField
          control={props.control}
          name={`offers.${props.index}.oncePerUser`}
          render={({ field }) => (
            <FormItem className='flex items-center justify-between gap-3 rounded-md border p-2.5'>
              <div className='space-y-0.5'>
                <FormLabel>{t('Once per user')}</FormLabel>
                <FormDescription>
                  {t('Each user gets this offer at most once.')}
                </FormDescription>
              </div>
              <FormControl>
                <Switch
                  checked={field.value}
                  onCheckedChange={field.onChange}
                />
              </FormControl>
            </FormItem>
          )}
        />
        <FormField
          control={props.control}
          name={`offers.${props.index}.newUsersOnly`}
          render={({ field }) => (
            <FormItem className='flex items-center justify-between gap-3 rounded-md border p-2.5'>
              <div className='space-y-0.5'>
                <FormLabel>{t('New users only')}</FormLabel>
                <FormDescription>
                  {t('Only for users without a successful top-up yet.')}
                </FormDescription>
              </div>
              <FormControl>
                <Switch
                  checked={field.value}
                  onCheckedChange={field.onChange}
                />
              </FormControl>
            </FormItem>
          )}
        />
      </div>
    </div>
  )
}
