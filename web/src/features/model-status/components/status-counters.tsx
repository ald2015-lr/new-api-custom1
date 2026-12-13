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

import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import { PRESSED_TONE, STATUS_FILTERS } from '../constants'
import type { FacetCounts } from '../lib/view-model'
import type { StatusFilter } from '../types'

type StatusCountersProps = {
  /** Faceted counts: vendor and search applied, status ignored. */
  counts: FacetCounts
  status?: StatusFilter
  /** The relay tile shows only when some listed name is a relay line. */
  showRelay: boolean
  onStatusChange: (status: StatusFilter | undefined) => void
}

/**
 * The summary counters, which are also the status filter. The set of tiles
 * never changes while typing: a tile whose count drops to 0 is disabled in
 * place instead of disappearing.
 */
export function StatusCounters(props: StatusCountersProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const tiles = [
    { value: 'all', labelKey: 'All' },
    ...STATUS_FILTERS.filter(
      (filter) => filter.value !== 'relay' || props.showRelay
    ),
  ]
  return (
    <ToggleGroup
      value={[props.status ?? 'all']}
      onValueChange={(values) => {
        const next = values[0]
        props.onStatusChange(
          next === undefined || next === 'all'
            ? undefined
            : (next as StatusFilter)
        )
      }}
      aria-label={t('Filter by status')}
      variant='outline'
      spacing={2}
      className='grid w-full grid-cols-[repeat(auto-fit,minmax(9rem,1fr))] gap-2'
    >
      {tiles.map((tile) => {
        const count =
          tile.value === 'all'
            ? props.counts.all
            : props.counts[tile.value as StatusFilter]
        const pressed = (props.status ?? 'all') === tile.value
        const label = t(tile.labelKey)
        const shown = formatNumber(count, locale)
        return (
          <ToggleGroupItem
            key={tile.value}
            value={tile.value}
            disabled={count === 0 && !pressed}
            aria-label={`${label}, ${shown}`}
            className={cn(
              'h-auto w-full flex-col items-start gap-0.5 px-3 py-2 text-start whitespace-normal',
              PRESSED_TONE
            )}
          >
            <span className='text-lg leading-tight font-semibold tabular-nums'>
              {shown}
            </span>
            <span className='text-muted-foreground text-xs leading-snug'>
              {label}
            </span>
          </ToggleGroupItem>
        )
      })}
    </ToggleGroup>
  )
}
