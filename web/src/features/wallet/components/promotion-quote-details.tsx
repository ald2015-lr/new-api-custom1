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

import { Skeleton } from '@/components/ui/skeleton'
import { toIntlLocale } from '@/i18n/languages'
import { formatLocalCurrencyAmount } from '@/lib/currency'
import { cn } from '@/lib/utils'

import { getPromotionOfferLabel } from '../lib/promotion'
import type { TopupPromotionQuote } from '../types'
import { PromotionOfferTags } from './promotion-offer-tags'

type PromotionQuoteDetailsProps = {
  /** The activity offer the server's quote applies */
  promotion: TopupPromotionQuote
  /** Top-up amount in the top-up amount unit */
  topupAmount: number
  /** Display transform of top-up amounts, as for the top-up amount row */
  usdExchangeRate: number
  /**
   * A new quote is being asked for: the rows keep their place with
   * placeholders, so the controls below do not move.
   */
  pending?: boolean
  className?: string
}

/**
 * The offer a quote applies, what the top-up credits and the bonus in it, in
 * the same format as the top-up amount.
 */
export function PromotionQuoteDetails(props: PromotionQuoteDetailsProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const bonus = props.promotion.kind === 'bonus' ? props.promotion.bonus : 0
  const formatAmount = (amount: number) =>
    formatLocalCurrencyAmount(amount * props.usdExchangeRate, {
      digitsLarge: 2,
      digitsSmall: 2,
      abbreviate: false,
      locale,
    })

  return (
    <dl
      aria-busy={props.pending || undefined}
      className={cn('space-y-1.5 text-sm', props.className)}
    >
      <div className='flex flex-wrap items-center justify-between gap-x-3 gap-y-1'>
        <dt className='text-muted-foreground'>{t('Promotion')}</dt>
        <dd className='flex min-w-0 flex-wrap items-center justify-end gap-1.5'>
          {props.pending ? (
            <Skeleton className='h-5 w-40' />
          ) : (
            <>
              <span className='font-medium break-words'>
                {props.promotion.activity_name}
              </span>
              <span className='text-success font-medium'>
                {getPromotionOfferLabel(
                  t,
                  props.promotion,
                  props.usdExchangeRate,
                  locale
                )}
              </span>
              <PromotionOfferTags
                oncePerUser={props.promotion.once_per_user}
                newUsersOnly={props.promotion.new_users_only}
              />
            </>
          )}
        </dd>
      </div>
      <div className='flex items-center justify-between gap-3'>
        <dt className='text-muted-foreground'>{t('Credited')}</dt>
        <dd className='font-semibold'>
          {props.pending ? (
            <Skeleton className='h-5 w-16' />
          ) : (
            formatAmount(props.topupAmount + bonus)
          )}
        </dd>
      </div>
      {bonus > 0 && (
        <div className='flex items-center justify-between gap-3'>
          <dt className='text-muted-foreground'>{t('Includes bonus')}</dt>
          <dd className='text-success font-semibold'>
            {props.pending ? (
              <Skeleton className='h-5 w-12' />
            ) : (
              formatAmount(bonus)
            )}
          </dd>
        </div>
      )}
    </dl>
  )
}
