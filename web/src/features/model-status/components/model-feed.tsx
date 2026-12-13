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
import {
  defaultRangeExtractor,
  useVirtualizer,
  type Range,
} from '@tanstack/react-virtual'
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
} from 'react'
import { useTranslation } from 'react-i18next'

import { CARD_ROW_ESTIMATE_PX, PLAIN_GRID_MAX_ITEMS } from '../constants'
import {
  columnsForWidth,
  useElementWidth,
} from '../hooks/use-container-columns'
import { useFeedKeyboard } from '../hooks/use-feed-keyboard'
import type { PublicModelSummary } from '../types'
import { ModelCard } from './model-card'

type ModelFeedProps = {
  /** Filtered names in display order. */
  items: PublicModelSummary[]
  /** The page's scroll container. */
  scrollElement: HTMLElement | null
  /** Height of the sticky filter bar, kept clear when scrolling to a card. */
  barHeight: number
  /** A refresh is in flight. */
  busy: boolean
  onOpenRecord: (item: PublicModelSummary) => void
  onOpenDetails: (item: PublicModelSummary) => void
  /** The page's search box, when it shows. */
  searchInput: HTMLInputElement | null
}

function gridStyle(columns: number): CSSProperties {
  return { gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` }
}

/** The card of a 0-based feed index, when it is rendered. */
function renderedCard(
  feed: HTMLElement | null,
  index: number
): HTMLElement | null {
  return (
    feed?.querySelector<HTMLElement>(`article[aria-posinset="${index + 1}"]`) ??
    null
  )
}

/**
 * The cards of the filtered names. Up to 200 cards render as a plain grid
 * (the browser's find sees them all); more render only the rows near the
 * screen, so a list of thousands stays fast.
 */
export function ModelFeed(props: ModelFeedProps) {
  const [measureRef, width] = useElementWidth<HTMLDivElement>()
  const columns = columnsForWidth(width)
  return (
    <div ref={measureRef} className='min-w-0'>
      {props.items.length > PLAIN_GRID_MAX_ITEMS ? (
        <WindowedFeed {...props} columns={columns} />
      ) : (
        <PlainFeed {...props} columns={columns} />
      )}
    </div>
  )
}

type FeedLayoutProps = ModelFeedProps & { columns: number }

function PlainFeed(props: FeedLayoutProps) {
  const { t } = useTranslation()
  const [feed, setFeed] = useState<HTMLDivElement | null>(null)
  const onKeyDown = useFeedKeyboard({
    feed,
    count: props.items.length,
    focusCard: (index) => renderedCard(feed, index)?.focus(),
    searchInput: props.searchInput,
    windowed: false,
  })
  return (
    <div
      ref={setFeed}
      role='feed'
      aria-label={t('Models')}
      aria-busy={props.busy}
      onKeyDown={onKeyDown}
      className='grid gap-3 sm:gap-4'
      style={gridStyle(props.columns)}
    >
      {props.items.map((item, index) => (
        <ModelCard
          key={item.name}
          item={item}
          position={index + 1}
          total={props.items.length}
          onOpenRecord={props.onOpenRecord}
          onOpenDetails={props.onOpenDetails}
          className='[contain-intrinsic-size:auto_170px] [content-visibility:auto]'
        />
      ))}
    </div>
  )
}

function WindowedFeed(props: FeedLayoutProps) {
  const { t } = useTranslation()
  const [feed, setFeed] = useState<HTMLDivElement | null>(null)
  const columns = props.columns
  const rows = useMemo(() => {
    const result: PublicModelSummary[][] = []
    for (let start = 0; start < props.items.length; start += columns) {
      result.push(props.items.slice(start, start + columns))
    }
    return result
  }, [props.items, columns])

  // Rows that must stay rendered whatever the scroll position: the row of
  // the focused card, and the row of a card about to receive focus. Card
  // indexes are kept (not rows), so a column change keeps the right row.
  const focusedCardRef = useRef(-1)
  const [pendingFocus, setPendingFocus] = useState<number | null>(null)
  const pendingRow =
    pendingFocus === null ? -1 : Math.floor(pendingFocus / columns)

  const [scrollMargin, setScrollMargin] = useState(0)
  const scrollElement = props.scrollElement
  useLayoutEffect(() => {
    if (!feed || !scrollElement) return
    const measure = () =>
      setScrollMargin(
        Math.round(
          feed.getBoundingClientRect().top -
            scrollElement.getBoundingClientRect().top +
            scrollElement.scrollTop
        )
      )
    measure()
    const content = scrollElement.firstElementChild
    if (!content || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(content)
    return () => observer.disconnect()
  }, [feed, scrollElement])

  const rangeExtractor = useCallback(
    (range: Range) => {
      const indexes = new Set(defaultRangeExtractor(range))
      const focusedRow =
        focusedCardRef.current < 0
          ? -1
          : Math.floor(focusedCardRef.current / columns)
      for (const row of [focusedRow, pendingRow]) {
        if (row >= 0 && row < range.count) indexes.add(row)
      }
      return [...indexes].sort((a, b) => a - b)
    },
    [pendingRow, columns]
  )

  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollElement,
    estimateSize: () => CARD_ROW_ESTIMATE_PX,
    overscan: 2,
    getItemKey: (index) => `${columns}:${rows[index]?.[0]?.name ?? index}`,
    scrollMargin,
    scrollPaddingStart: props.barHeight,
    rangeExtractor,
  })

  useEffect(() => {
    virtualizer.measure()
  }, [columns, virtualizer])

  const virtualRows = virtualizer.getVirtualItems()
  useEffect(() => {
    if (pendingFocus === null) return
    const card = renderedCard(feed, pendingFocus)
    if (!card) return
    card.focus()
    setPendingFocus(null)
  }, [feed, pendingFocus, virtualRows])

  const onKeyDown = useFeedKeyboard({
    feed,
    count: props.items.length,
    focusCard: (index) => {
      const card = renderedCard(feed, index)
      if (card) {
        card.focus()
        return
      }
      virtualizer.scrollToIndex(Math.floor(index / columns), { align: 'auto' })
      setPendingFocus(index)
    },
    searchInput: props.searchInput,
    windowed: true,
  })

  return (
    <div
      ref={setFeed}
      role='feed'
      aria-label={t('Models')}
      aria-busy={props.busy}
      onKeyDown={onKeyDown}
      onFocus={(event) => {
        const card = (event.target as HTMLElement).closest('article')
        if (!card) return
        focusedCardRef.current = Number(card.getAttribute('aria-posinset')) - 1
      }}
      className='relative w-full'
      style={{ height: virtualizer.getTotalSize() }}
    >
      {virtualRows.map((row) => (
        <div
          key={row.key}
          role='presentation'
          data-index={row.index}
          ref={virtualizer.measureElement}
          className='absolute top-0 left-0 grid w-full gap-3 pb-3 sm:gap-4 sm:pb-4'
          style={{
            ...gridStyle(columns),
            transform: `translateY(${row.start - scrollMargin}px)`,
          }}
        >
          {(rows[row.index] ?? []).map((item, offset) => {
            const index = row.index * columns + offset
            return (
              <ModelCard
                key={item.name}
                item={item}
                position={index + 1}
                total={props.items.length}
                onOpenRecord={props.onOpenRecord}
                onOpenDetails={props.onOpenDetails}
              />
            )
          })}
        </div>
      ))}
    </div>
  )
}
