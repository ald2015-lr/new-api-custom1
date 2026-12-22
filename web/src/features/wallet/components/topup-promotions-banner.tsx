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
import { Gift } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampWithUtcOffset } from '@/lib/time'
import { cn } from '@/lib/utils'

import {
  getPromotionOfferLabel,
  getPromotionRangeLabel,
  isPromotionLive,
  type PromotionProvider,
} from '../lib/promotion'
import type { TopupPromotionActivity } from '../types'
import { PromotionOfferTags } from './promotion-offer-tags'

type TopupPromotionsBannerProps = {
  activities: TopupPromotionActivity[]
  /**
   * The provider the preset labels assume: on Stripe discount offers never
   * apply, so they are not advertised.
   */
  provider: PromotionProvider
  /** Display transform of top-up amounts, as for the preset amounts */
  usdExchangeRate: number
}

/** One notice per running top-up promotion with its offers. */
export function TopupPromotionsBanner(props: TopupPromotionsBannerProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const now = Date.now() / 1000
  const liveActivities = props.activities.flatMap((activity) => {
    if (!isPromotionLive(activity, now)) return []
    const offers =
      props.provider === 'stripe'
        ? activity.offers.filter((offer) => offer.kind !== 'discount')
        : activity.offers
    return offers.length > 0 ? [{ ...activity, offers }] : []
  })

  if (liveActivities.length === 0) return null

  return (
    <div className='space-y-2'>
      {liveActivities.map((activity) => (
        <Alert
          key={activity.id}
          role='note'
          aria-label={activity.name}
          className='border-success/40 bg-success/5'
        >
          <Gift aria-hidden='true' className='text-success' />
          <AlertTitle className='flex flex-wrap items-baseline gap-x-2'>
            <span className='min-w-0 break-words'>{activity.name}</span>
            {activity.ends_at > 0 && (
              <span className='text-muted-foreground text-xs font-normal'>
                {t('Ends {{time}}', {
                  time: formatTimestampWithUtcOffset(activity.ends_at),
                })}
              </span>
            )}
          </AlertTitle>
          <AlertDescription>
            <ul className='mt-1 space-y-1'>
              {activity.offers.map((offer) => {
                const used = offer.once_per_user && offer.user_status === 'used'
                const notNew =
                  offer.new_users_only && offer.user_status === 'not_new'
                return (
                  <li
                    key={offer.id}
                    className={cn(
                      'flex flex-wrap items-center gap-x-2 gap-y-1',
                      notNew && 'opacity-60'
                    )}
                  >
                    <span
                      className={cn('text-foreground', used && 'opacity-60')}
                    >
                      {getPromotionRangeLabel(
                        t,
                        offer,
                        props.usdExchangeRate,
                        locale
                      )}
                    </span>
                    <span
                      className={cn(
                        'text-success font-medium',
                        used && 'opacity-60'
                      )}
                    >
                      {getPromotionOfferLabel(
                        t,
                        offer,
                        props.usdExchangeRate,
                        locale
                      )}
                    </span>
                    <PromotionOfferTags
                      oncePerUser={offer.once_per_user}
                      newUsersOnly={offer.new_users_only}
                      used={used}
                    />
                  </li>
                )
              })}
            </ul>
          </AlertDescription>
        </Alert>
      ))}
    </div>
  )
}
