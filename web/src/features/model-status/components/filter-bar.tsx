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
import { Search, X } from 'lucide-react'
import { useId, useLayoutEffect, useState, type Ref } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from '@/components/ui/input-group'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useDebounce } from '@/hooks/use-debounce'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { PRESSED_TONE, STATUS_FILTERS, VENDOR_LABEL_KEYS } from '../constants'
import type { FacetCounts } from '../lib/view-model'
import type { StatusFilter, Vendor } from '../types'

type FilterBarProps = {
  /** Phone layout: selects instead of chips. */
  compact: boolean
  showSearch: boolean
  searchRef: Ref<HTMLInputElement>
  draft: string
  onDraftChange: (value: string) => void
  /** Writes the search to the address (Enter, leaving the box). */
  onCommitSearch: () => void
  onClearSearch: () => void
  onCompositionChange: (composing: boolean) => void
  status?: StatusFilter
  /** Show the status select (phones, or counters scrolled away). */
  showStatusSelect: boolean
  counts: FacetCounts
  showRelay: boolean
  onStatusChange: (status: StatusFilter | undefined) => void
  vendor?: Vendor
  vendors: Vendor[]
  onVendorChange: (vendor: Vendor | undefined) => void
  shown: number
  total: number
  filtersActive: boolean
  onClearFilters: () => void
  /** The feed renders a window of its cards. */
  windowed: boolean
  onHeightChange: (height: number) => void
}

/**
 * The sticky bar above the cards: search, status and vendor filters and the
 * count of shown names. Solid and light so it never hides much of a card:
 * the find-in-page hint sits below it and scrolls away (it is also the
 * search box's description).
 */
export function FilterBar(props: FilterBarProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [bar, setBar] = useState<HTMLDivElement | null>(null)
  const hintId = useId()
  const showHint = props.windowed && props.showSearch
  // The status select stays while it has the focus: picking a status can
  // shorten the page and scroll the counters back into view.
  const [statusFocused, setStatusFocused] = useState(false)
  const onHeightChange = props.onHeightChange
  useLayoutEffect(() => {
    if (!bar) return
    const measure = () =>
      onHeightChange(Math.round(bar.getBoundingClientRect().height))
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(bar)
    return () => observer.disconnect()
  }, [bar, onHeightChange])

  const countText = t('Showing {{shown}} of {{total}} models', {
    shown: formatNumber(props.shown, locale),
    total: formatNumber(props.total, locale),
  })
  const announced = useDebounce(countText, 500)
  const statusOptions = STATUS_FILTERS.filter(
    (filter) => filter.value !== 'relay' || props.showRelay
  )

  return (
    <>
      <div
        ref={setBar}
        role='search'
        className='bg-background sticky top-0 z-10 -mx-3 border-b px-3 py-2 sm:-mx-4 sm:px-4'
      >
        <div className='flex flex-wrap items-center gap-2'>
          {props.showSearch && (
            <InputGroup className='h-9 max-w-md min-w-48 flex-1'>
              <InputGroupAddon>
                <Search aria-hidden='true' />
              </InputGroupAddon>
              <InputGroupInput
                ref={props.searchRef}
                type='text'
                inputMode='search'
                enterKeyHint='search'
                autoComplete='off'
                spellCheck={false}
                placeholder={t('Search models...')}
                aria-label={t('Search models')}
                aria-describedby={showHint ? hintId : undefined}
                value={props.draft}
                onChange={(event) => props.onDraftChange(event.target.value)}
                onCompositionStart={() => props.onCompositionChange(true)}
                onCompositionEnd={(event) => {
                  props.onCompositionChange(false)
                  props.onDraftChange(event.currentTarget.value)
                }}
                onKeyDown={(event) => {
                  if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
                    props.onCommitSearch()
                  }
                }}
                onBlur={props.onCommitSearch}
              />
              {props.draft !== '' && (
                <InputGroupAddon align='inline-end'>
                  <InputGroupButton
                    size='icon-xs'
                    aria-label={t('Clear search')}
                    onClick={props.onClearSearch}
                  >
                    <X aria-hidden='true' />
                  </InputGroupButton>
                </InputGroupAddon>
              )}
            </InputGroup>
          )}
          {(props.showStatusSelect || statusFocused) && (
            <NativeSelect
              aria-label={t('Filter by status')}
              onFocus={() => setStatusFocused(true)}
              onBlur={() => setStatusFocused(false)}
              value={props.status ?? ''}
              onChange={(event) =>
                props.onStatusChange(
                  event.target.value === ''
                    ? undefined
                    : (event.target.value as StatusFilter)
                )
              }
            >
              <NativeSelectOption value=''>
                {`${t('All statuses')} (${formatNumber(props.counts.all, locale)})`}
              </NativeSelectOption>
              {statusOptions.map((filter) => (
                <NativeSelectOption key={filter.value} value={filter.value}>
                  {`${t(filter.labelKey)} (${formatNumber(props.counts[filter.value], locale)})`}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          )}
          {props.vendors.length > 1 &&
            (props.compact ? (
              <NativeSelect
                aria-label={t('Filter by vendor')}
                value={props.vendor ?? ''}
                onChange={(event) =>
                  props.onVendorChange(
                    event.target.value === ''
                      ? undefined
                      : (event.target.value as Vendor)
                  )
                }
              >
                <NativeSelectOption value=''>
                  {t('All vendors')}
                </NativeSelectOption>
                {props.vendors.map((vendor) => (
                  <NativeSelectOption key={vendor} value={vendor}>
                    {t(VENDOR_LABEL_KEYS[vendor])}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            ) : (
              <ToggleGroup
                value={props.vendor ? [props.vendor] : []}
                onValueChange={(values) =>
                  props.onVendorChange(values[0] as Vendor | undefined)
                }
                aria-label={t('Filter by vendor')}
                variant='outline'
                size='sm'
                spacing={1}
                className='flex-wrap'
              >
                {props.vendors.map((vendor) => (
                  <ToggleGroupItem
                    key={vendor}
                    value={vendor}
                    className={PRESSED_TONE}
                  >
                    {t(VENDOR_LABEL_KEYS[vendor])}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            ))}
          <div className='text-muted-foreground ms-auto flex items-center gap-2 text-xs sm:text-sm'>
            <span aria-hidden='true' className='tabular-nums'>
              {countText}
            </span>
            <span className='sr-only' aria-live='polite'>
              {announced}
            </span>
            {props.filtersActive && (
              <Button
                type='button'
                variant='ghost'
                size='sm'
                onClick={props.onClearFilters}
              >
                {t('Clear filters')}
              </Button>
            )}
          </div>
        </div>
      </div>
      {showHint && (
        <p id={hintId} className='text-muted-foreground -mt-2 text-xs'>
          {t(
            "With many models, use this search: the browser's find only finds cards near the screen."
          )}
        </p>
      )}
    </>
  )
}
