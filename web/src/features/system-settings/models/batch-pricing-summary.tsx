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
import { AlertTriangle } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription } from '@/components/ui/alert'
import {
  BATCH_PRICING_NOTICES,
  type BatchPricingContext,
  type BatchPricingNotice,
  type BatchPricingPlan,
} from '@/features/model-pricing/batch-pricing'
import { pricingSnapshot } from '@/features/model-pricing/pricing'

import { buildModelRow } from './model-pricing-snapshots'
import { PriceChangeList } from './price-change-diff'

/** Every model or line a batch edit leaves out, each with its reason. */
export function LeftOutList(props: {
  title: string
  items: { name: string; reason: string }[]
}) {
  if (props.items.length === 0) return null
  return (
    <section aria-label={props.title} className='min-w-0 space-y-2'>
      <h3 className='text-sm font-semibold'>
        {props.title} ({props.items.length})
      </h3>
      <ul className='max-h-48 divide-y overflow-y-auto rounded-lg border'>
        {props.items.map((item) => (
          <li key={item.name} className='min-w-0 px-3 py-2'>
            <p className='text-sm font-medium break-all'>{item.name}</p>
            <p className='text-muted-foreground text-xs break-words'>
              {item.reason}
            </p>
          </li>
        ))}
      </ul>
    </section>
  )
}

/** What a batch edit does to each model, before any of it enters the draft. */
export function BatchPricingSummary(props: {
  changes: BatchPricingPlan['changes']
  notices: BatchPricingPlan['notices']
  saved: BatchPricingContext['saved']
}) {
  const { t } = useTranslation()
  const { changes, saved } = props
  const rows = useMemo(
    () =>
      [...changes]
        .map(([name, price]) => {
          const before = saved.get(name)
          return buildModelRow(
            name,
            before && pricingSnapshot(name, before),
            pricingSnapshot(name, price)
          )
        })
        .sort((a, b) => a.name.localeCompare(b.name)),
    [changes, saved]
  )
  const notices = Object.entries(BATCH_PRICING_NOTICES).flatMap(
    ([notice, text]) => {
      const names = props.notices[notice as BatchPricingNotice]
      return names ? [{ notice, text, names }] : []
    }
  )

  return (
    <div className='min-w-0 space-y-4'>
      {notices.length > 0 && (
        <Alert className='border-amber-500/40 bg-amber-500/10 text-amber-900 dark:text-amber-100'>
          <AlertTriangle aria-hidden='true' />
          <AlertDescription className='text-inherit'>
            <ul
              aria-label={t('Check before you continue')}
              className='space-y-3'
            >
              {notices.map(({ notice, text, names }) => (
                <li key={notice} className='min-w-0'>
                  <div className='font-medium'>
                    {t(text, { count: names.length })}
                  </div>
                  <div className='max-h-16 overflow-y-auto text-xs break-all opacity-80'>
                    {names.join(', ')}
                  </div>
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      )}
      {rows.length > 0 && (
        <section aria-label={t('New prices')} className='min-w-0 space-y-2'>
          <h3 className='text-sm font-semibold'>
            {t('New prices')} ({rows.length})
          </h3>
          <PriceChangeList rows={rows} />
        </section>
      )}
    </div>
  )
}
