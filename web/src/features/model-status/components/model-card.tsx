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
import { memo, useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { cn } from '@/lib/utils'

import {
  cardSentence,
  formatDay,
  showsDeepTag,
  statusBadgeOf,
} from '../lib/view-model'
import type { PublicModelSummary } from '../types'

/** Link look of the card actions: underlined and AA on the card. */
const CARD_LINK_CLASS =
  'h-auto px-0 py-0 text-sky-700 underline underline-offset-2 dark:text-sky-300'

type ModelCardProps = {
  item: PublicModelSummary
  /** 1-based position in the filtered feed. */
  position: number
  /** Size of the filtered feed. */
  total: number
  onOpenRecord: (item: PublicModelSummary) => void
  onOpenDetails: (item: PublicModelSummary) => void
  className?: string
}

/**
 * One site name: its name, a status badge, one plain sentence and a meta
 * line. A focusable feed article; it never shows channels, costs or keys,
 * since the item carries none.
 */
export const ModelCard = memo(function ModelCard(props: ModelCardProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const nameId = useId()
  const badgeId = useId()
  const sentenceId = useId()
  const item = props.item
  const now = new Date()
  const badge = statusBadgeOf(item)
  const sentence = cardSentence(item, { locale, now })
  const label = t(badge.labelKey)
  const showIndistinguishable =
    item.basis === 'deep' && item.indistinguishable_from.length > 0
  const metaParts: { key: string; node: ReactNode }[] = []
  // A relay line's deep result is never shown here, so no deep tag.
  if (showsDeepTag(item)) {
    metaParts.push({
      key: 'deep',
      node: (
        <Badge variant='outline' className='font-normal'>
          {t('Deep comparison')}
        </Badge>
      ),
    })
  }
  if (item.last_checked_day !== '') {
    metaParts.push({
      key: 'last',
      node: (
        <time dateTime={item.last_checked_day}>
          {t('Last checked {{date}}', {
            date: formatDay(item.last_checked_day, locale, now),
          })}
        </time>
      ),
    })
  }
  if (item.record_index >= 0) {
    metaParts.push({
      key: 'record',
      node: (
        <Button
          type='button'
          variant='link'
          className={CARD_LINK_CLASS}
          onClick={() => props.onOpenRecord(item)}
        >
          {t('View state record')}
        </Button>
      ),
    })
  }
  if (item.basis === 'deep') {
    metaParts.push({
      key: 'details',
      node: (
        <Button
          type='button'
          variant='link'
          className={CARD_LINK_CLASS}
          onClick={() => props.onOpenDetails(item)}
        >
          {t('Details')}
        </Button>
      ),
    })
  }

  return (
    <article
      tabIndex={0}
      data-name={item.name}
      aria-labelledby={nameId}
      aria-describedby={sentence ? `${badgeId} ${sentenceId}` : badgeId}
      aria-posinset={props.position}
      aria-setsize={props.total}
      className={cn(
        'bg-card text-card-foreground focus-visible:ring-ring/50 flex h-full min-w-0 flex-col gap-2 rounded-xl border p-4 outline-none focus-visible:ring-3 sm:p-5',
        props.className
      )}
    >
      <div className='flex flex-wrap items-start justify-between gap-x-3 gap-y-2'>
        <h3
          id={nameId}
          className='min-w-0 flex-[1_1_auto] text-base font-semibold wrap-anywhere sm:text-lg'
        >
          {item.name}
        </h3>
        <StatusBadge
          id={badgeId}
          size='lg'
          copyable={false}
          icon={badge.icon ?? undefined}
          variant={badge.variant}
          className={cn(
            badge.tone,
            'h-auto min-h-6 py-0.5 text-start leading-snug whitespace-normal'
          )}
        >
          <span className='min-w-0'>{label}</span>
        </StatusBadge>
      </div>
      {sentence && (
        <p
          id={sentenceId}
          className='text-sm leading-relaxed sm:text-[0.9375rem]'
        >
          {t(sentence.key, {
            ...sentence.params,
            ...(sentence.vendorLabelKey
              ? { vendor: t(sentence.vendorLabelKey) }
              : {}),
          })}
        </p>
      )}
      {showIndistinguishable && (
        <p className='text-muted-foreground text-sm'>
          {t('Our checks cannot tell it apart from: {{models}}', {
            models: item.indistinguishable_from.join(', '),
          })}
        </p>
      )}
      {item.paused && (
        <p className='text-muted-foreground text-sm'>
          {t(
            'Regular checks of this model have stopped; this result stays until the issue is cleared.'
          )}
        </p>
      )}
      {metaParts.length > 0 && (
        <div className='text-muted-foreground mt-auto flex flex-wrap items-center gap-x-2 gap-y-1 pt-1 text-xs sm:text-sm'>
          {metaParts.map((part, index) => (
            <span key={part.key} className='inline-flex items-center gap-x-2'>
              {index > 0 && <span aria-hidden='true'>·</span>}
              {part.node}
            </span>
          ))}
        </div>
      )}
    </article>
  )
})
