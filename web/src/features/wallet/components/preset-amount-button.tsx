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
import { Trans, useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  calculatePresetPricing,
  formatCurrency,
  getDiscountLabel,
} from '../lib'
import {
  getPromotionOfferLabel,
  type TopupPromotionSelection,
} from '../lib/promotion'
import type { PresetAmount } from '../types'
import { PromotionOfferTags } from './promotion-offer-tags'

type PresetAmountButtonProps = {
  preset: PresetAmount
  selected: boolean
  onSelect: (preset: PresetAmount) => void
  /** Today's per-amount discount of this preset (1 = none) */
  discount: number
  /** The promotion selection for this amount; an applied offer replaces the discount */
  promotion: TopupPromotionSelection | null
  priceRatio: number
  usdExchangeRate: number
}

/**
 * A preset top-up amount with its estimated price and the offer it gets:
 * the activity offer that would apply, otherwise the per-amount discount.
 */
export function PresetAmountButton(props: PresetAmountButtonProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const applied = props.promotion?.applied ?? null
  const payRate =
    applied && props.promotion ? props.promotion.payRate : props.discount
  const { displayValue, actualPrice, savedAmount, hasDiscount } =
    calculatePresetPricing(
      props.preset.value,
      props.priceRatio,
      payRate,
      props.usdExchangeRate
    )

  let offerLabel = ''
  if (applied) {
    offerLabel = getPromotionOfferLabel(
      t,
      applied.offer,
      props.usdExchangeRate,
      locale
    )
  } else if (hasDiscount) {
    offerLabel = getDiscountLabel(props.discount, t)
  }

  return (
    <Button
      variant='outline'
      className={cn(
        'flex h-auto min-h-16 flex-col items-start justify-start rounded-lg px-3 py-[5px] text-left whitespace-normal sm:min-h-[72px] sm:px-4 sm:py-1.5',
        props.selected
          ? 'border-foreground bg-foreground/5 dark:border-foreground dark:bg-foreground/10'
          : 'border-muted'
      )}
      onClick={() => props.onSelect(props.preset)}
    >
      <div className='flex w-full items-center justify-between gap-2'>
        <div className='text-base font-semibold sm:text-lg'>
          {formatNumber(displayValue, locale)}
        </div>
        {offerLabel && (
          <div className='text-right text-xs font-medium text-green-600'>
            {offerLabel}
          </div>
        )}
      </div>
      <div className='text-muted-foreground mt-1.5 w-full text-xs sm:mt-2'>
        {hasDiscount && savedAmount > 0 ? (
          <Trans
            t={t}
            i18nKey='Pay {{amount}} <savings>• Save {{saved}}</savings>'
            values={{
              amount: formatCurrency(actualPrice),
              saved: formatCurrency(savedAmount),
            }}
            components={{
              savings: <span className='text-green-600' />,
            }}
          />
        ) : (
          t('Pay {{amount}}', {
            amount: formatCurrency(actualPrice),
          })
        )}
      </div>
      {applied &&
        (applied.offer.once_per_user || applied.offer.new_users_only) && (
          <div className='mt-1.5 flex w-full flex-wrap gap-x-2'>
            <PromotionOfferTags
              oncePerUser={applied.offer.once_per_user}
              newUsersOnly={applied.offer.new_users_only}
            />
          </div>
        )}
    </Button>
  )
}
