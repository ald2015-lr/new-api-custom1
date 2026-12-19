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
import { Link } from '@tanstack/react-router'
import { EyeOff, Info, SearchX } from 'lucide-react'
import {
  useCallback,
  useDeferredValue,
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
} from 'react'
import { useTranslation } from 'react-i18next'

import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LazyDialog } from '@/components/lazy-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button, buttonVariants } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { lazyWithRetry } from '@/lib/lazy-with-retry'
import { useAuthStore } from '@/stores/auth-store'

import {
  COUNTERS_MIN_ITEMS,
  PLAIN_GRID_MAX_ITEMS,
  SEARCH_HIDDEN_MAX_ITEMS,
  VERIFY_AT_BOTTOM_MAX_ITEMS,
} from '../constants'
import { isCompactWidth, useElementWidth } from '../hooks/use-container-columns'
import { useModelStatusQuery } from '../hooks/use-model-status-query'
import { canReadModelAudit } from '../lib/access'
import {
  compareByRank,
  facetCounts,
  matchesFilters,
  normalizeSearch,
  showsDeepTag,
  vendorsOf,
  verifyTitleKey,
} from '../lib/view-model'
import type { ModelStatusSearch, PublicModelSummary, Vendor } from '../types'
import { FilterBar } from './filter-bar'
import { ModelFeed } from './model-feed'
import { PageIntro } from './page-intro'
import { StatusCounters } from './status-counters'
import { VerifySection } from './verify-section'

const RecordDialog = lazyWithRetry(() => import('./record-dialog'))
const DetailsDialog = lazyWithRetry(() => import('./details-dialog'))

const EMPTY_ITEMS: PublicModelSummary[] = []

/** The search without empty members, as written to the address. */
function compactSearch(search: ModelStatusSearch): ModelStatusSearch {
  const next: ModelStatusSearch = {}
  if (search.q) next.q = search.q
  if (search.status) next.status = search.status
  if (search.vendor) next.vendor = search.vendor
  return next
}

/** Tells root whether users can open the page now. */
function VisibilityBanner() {
  const { t } = useTranslation()
  const { status } = useStatus()
  return (
    // Advisory, not urgent: a note is read in place instead of being
    // announced on load as the Alert's default role='alert' would be.
    <Alert role='note'>
      <Info aria-hidden='true' />
      <AlertDescription>
        {status?.fingerprint_public_status_enabled === true
          ? t('Users can see this page.')
          : t(
              'Only root and administrators with model audit access can see this page now.'
            )}
      </AlertDescription>
    </Alert>
  )
}

function LoadingCards() {
  const { t } = useTranslation()
  return (
    <div role='status' aria-label={t('Loading...')} className='space-y-4'>
      <Skeleton className='h-24 w-full rounded-xl' />
      <Skeleton className='h-16 w-full rounded-xl' />
      <div className='grid gap-3 sm:grid-cols-2 sm:gap-4 xl:grid-cols-3'>
        {Array.from({ length: 6 }, (_, index) => (
          <Skeleton key={index} className='h-[170px] w-full rounded-xl' />
        ))}
      </div>
    </div>
  )
}

type ModelStatusPageProps = {
  /** Filters held in the address. */
  search: ModelStatusSearch
  onSearchChange: (next: ModelStatusSearch) => void
}

/**
 * The user page: one card per site name, problem first, with counters,
 * search and filters that stay fast with thousands of names. The order is
 * fixed when data arrives and whenever a filter changes, so a refresh
 * updates cards in place instead of moving them under the reader.
 */
export function ModelStatusPage(props: ModelStatusPageProps) {
  const { t, i18n } = useTranslation()
  // Model audit readers see every site name, also while the page is off for
  // users, and may open the audit console.
  const readsModelAudit = useAuthStore((state) =>
    canReadModelAudit(state.auth.user)
  )
  const { query, forbidden } = useModelStatusQuery()
  const data = query.data
  const items = data?.items ?? EMPTY_ITEMS

  const [scroller, setScroller] = useState<HTMLDivElement | null>(null)
  const [contentRef, width] = useElementWidth<HTMLDivElement>()
  const compact = isCompactWidth(width)
  const [barHeight, setBarHeight] = useState(0)
  const [searchInput, setSearchInput] = useState<HTMLInputElement | null>(null)

  // Search: typing filters at once (deferred); the address gets the text
  // only on Enter, on leaving the box and on clearing it.
  const urlQuery = props.search.q ?? ''
  const [draft, setDraft] = useState(urlQuery)
  const [applied, setApplied] = useState(urlQuery)
  const [syncedQuery, setSyncedQuery] = useState(urlQuery)
  const [composing, setComposing] = useState(false)
  if (urlQuery !== syncedQuery) {
    setSyncedQuery(urlQuery)
    setDraft(urlQuery)
    setApplied(urlQuery)
  }
  const deferredQuery = useDeferredValue(applied)
  // Below COUNTERS_MIN_ITEMS names the page offers no filter, so a filter
  // in the address (a shared link, an old bookmark) must not hide cards
  // without a word.
  const filtersOffered = items.length >= COUNTERS_MIN_ITEMS
  const normalizedQuery = filtersOffered ? normalizeSearch(deferredQuery) : ''
  const status = filtersOffered ? props.search.status : undefined
  const vendor = filtersOffered ? props.search.vendor : undefined
  const filterKey = `${normalizedQuery}|${status ?? ''}|${vendor ?? ''}`

  const onSearchChange = props.onSearchChange
  const writeSearch = useCallback(
    (patch: ModelStatusSearch) =>
      onSearchChange(compactSearch({ ...props.search, ...patch })),
    [onSearchChange, props.search]
  )
  const commitSearch = () => {
    const text = draft.trim()
    if (text !== urlQuery) writeSearch({ q: text || undefined })
  }

  // Order snapshot: rank order of the current names, taken on the first
  // data and whenever a filter changes. Later names go to the end.
  const [snapshot, setSnapshot] = useState<{
    key: string
    order: Map<string, number>
  } | null>(null)
  if (data && (snapshot === null || snapshot.key !== filterKey)) {
    const order = new Map<string, number>()
    ;[...items].sort(compareByRank).forEach((item, index) => {
      order.set(item.name, index)
    })
    setSnapshot({ key: filterKey, order })
  }

  const visible = useMemo(() => {
    const order = snapshot?.order
    const position = (item: PublicModelSummary) =>
      order?.get(item.name) ?? Number.POSITIVE_INFINITY
    return items
      .filter((item) =>
        matchesFilters(item, { query: normalizedQuery, status, vendor })
      )
      .sort((a, b) => position(a) - position(b) || compareByRank(a, b))
  }, [items, normalizedQuery, status, vendor, snapshot])
  const counts = useMemo(
    () => facetCounts(items, { query: normalizedQuery, vendor }),
    [items, normalizedQuery, vendor]
  )
  const vendors = useMemo(() => vendorsOf(items), [items])
  // Deep comparison runs on relay lines too, and their results go to the
  // public log (the verify section says so), but a relay card carries no
  // "Deep comparison" tag: the intro explains the tag only when a card
  // shows it (showsDeepTag, the card's own rule).
  const anyDeep = useMemo(() => items.some((item) => item.deep), [items])
  const anyDeepTag = useMemo(() => items.some(showsDeepTag), [items])
  const anyRelay = useMemo(
    () => items.some((item) => item.state === 'relay'),
    [items]
  )

  // Status select in the bar: always on phones; on wider screens only while
  // the counters are scrolled out of view.
  const [counters, setCounters] = useState<HTMLDivElement | null>(null)
  const [countersInView, setCountersInView] = useState(true)
  useEffect(() => {
    if (!counters || typeof IntersectionObserver === 'undefined') {
      setCountersInView(true)
      return
    }
    const observer = new IntersectionObserver(
      (entries) => setCountersInView(entries.some((e) => e.isIntersecting)),
      { root: scroller, rootMargin: `-${barHeight}px 0px 0px 0px` }
    )
    observer.observe(counters)
    return () => observer.disconnect()
  }, [counters, scroller, barHeight])

  // When a filter changes, go back to the top of the cards, but only when
  // the reader had scrolled past it.
  const feedTopRef = useRef<HTMLDivElement | null>(null)
  const lastFilterKey = useRef(filterKey)
  useEffect(() => {
    if (lastFilterKey.current === filterKey) return
    lastFilterKey.current = filterKey
    const feedTop = feedTopRef.current
    if (!scroller || !feedTop) return
    const top =
      feedTop.getBoundingClientRect().top -
      scroller.getBoundingClientRect().top +
      scroller.scrollTop -
      barHeight
    if (scroller.scrollTop > top) scroller.scrollTop = Math.max(0, top)
  }, [filterKey, scroller, barHeight])

  // "Clear filters" disappears once it has worked: the focus goes to the
  // search box, or without one to the first card, instead of the page.
  const refocusAfterClear = useRef(false)
  useEffect(() => {
    if (!refocusAfterClear.current) return
    refocusAfterClear.current = false
    const target =
      searchInput ??
      feedTopRef.current?.querySelector<HTMLElement>(
        'article[aria-posinset="1"]'
      )
    target?.focus({ preventScroll: true })
  }, [filterKey, searchInput])

  const [recordItem, setRecordItem] = useState<PublicModelSummary | null>(null)
  const [recordOpen, setRecordOpen] = useState(false)
  const [detailsItem, setDetailsItem] = useState<PublicModelSummary | null>(
    null
  )
  const [detailsOpen, setDetailsOpen] = useState(false)
  const openRecord = useCallback((item: PublicModelSummary) => {
    setRecordItem(item)
    setRecordOpen(true)
  }, [])
  const openDetails = useCallback((item: PublicModelSummary) => {
    setDetailsItem(item)
    setDetailsOpen(true)
  }, [])

  const verifyRef = useRef<HTMLElement | null>(null)
  const [verifyOpen, setVerifyOpen] = useState(false)

  const scrollerStyle = {
    '--model-status-bar-h': `${barHeight}px`,
    scrollPaddingTop: 'var(--model-status-bar-h)',
  } as CSSProperties

  let body
  if (forbidden) {
    body = (
      <EmptyState
        icon={EyeOff}
        title={t('The model status page is not available')}
        bordered
      />
    )
  } else if (!data && query.isError) {
    body = (
      <ErrorState
        title={t('Model status could not be loaded')}
        onRetry={() => void query.refetch()}
      />
    )
  } else if (!data) {
    body = <LoadingCards />
  } else {
    const verifyAtBottom = items.length <= VERIFY_AT_BOTTOM_MAX_ITEMS
    const verify = (
      <VerifySection
        ref={verifyRef}
        publicLog={data.public_log}
        logAnchored={data.log_anchored}
        anyDeep={anyDeep}
        collapsible={!verifyAtBottom}
        open={verifyOpen}
        onOpenChange={setVerifyOpen}
      />
    )
    const showFilters = filtersOffered
    const filtersActive =
      urlQuery !== '' || applied !== '' || !!status || !!vendor
    const clearFilters = () => {
      refocusAfterClear.current = true
      setDraft('')
      setApplied('')
      onSearchChange({})
    }
    const refreshTime = new Intl.DateTimeFormat(
      toIntlLocale(i18n.resolvedLanguage || i18n.language),
      {
        hour: '2-digit',
        minute: '2-digit',
        timeZone: 'UTC',
        timeZoneName: 'short',
      }
    ).format(new Date((data.generated_at || query.dataUpdatedAt / 1000) * 1000))
    body = (
      <div className='space-y-4'>
        <PageIntro
          compact={compact}
          anyDeepTag={anyDeepTag}
          verifyLinkLabel={
            verifyAtBottom && items.length > 0
              ? t(verifyTitleKey(data.public_log, anyDeep))
              : undefined
          }
          onShowVerify={() => {
            verifyRef.current?.scrollIntoView({ block: 'start' })
            verifyRef.current?.focus({ preventScroll: true })
          }}
        />
        {!verifyAtBottom && verify}
        {items.length === 0 ? (
          <EmptyState
            title={t('No model you can use is being checked yet')}
            action={
              readsModelAudit ? (
                <Link
                  to='/model-audit/$section'
                  params={{ section: 'status' }}
                  className={buttonVariants({ variant: 'outline' })}
                >
                  {t('Open the model audit console')}
                </Link>
              ) : undefined
            }
            bordered
          />
        ) : (
          <>
            {showFilters && !compact && (
              <div ref={setCounters}>
                <StatusCounters
                  counts={counts}
                  status={status}
                  showRelay={anyRelay}
                  onStatusChange={(next) => writeSearch({ status: next })}
                />
              </div>
            )}
            {showFilters && (
              <FilterBar
                compact={compact}
                showSearch={items.length > SEARCH_HIDDEN_MAX_ITEMS}
                searchRef={setSearchInput}
                draft={draft}
                onDraftChange={(value) => {
                  setDraft(value)
                  if (!composing) setApplied(value)
                }}
                onCommitSearch={commitSearch}
                onClearSearch={() => {
                  setDraft('')
                  setApplied('')
                  writeSearch({ q: undefined })
                  searchInput?.focus()
                }}
                onCompositionChange={setComposing}
                status={status}
                showStatusSelect={compact || !countersInView}
                counts={counts}
                showRelay={anyRelay}
                onStatusChange={(next) => writeSearch({ status: next })}
                vendor={vendor}
                vendors={vendors}
                onVendorChange={(next: Vendor | undefined) =>
                  writeSearch({ vendor: next })
                }
                shown={visible.length}
                total={items.length}
                filtersActive={filtersActive}
                onClearFilters={clearFilters}
                windowed={visible.length > PLAIN_GRID_MAX_ITEMS}
                onHeightChange={setBarHeight}
              />
            )}
            {query.isError && (
              <div
                role='status'
                className='text-muted-foreground flex flex-wrap items-center gap-2 text-sm'
              >
                <span>
                  {t('Refresh failed; showing data from {{time}}.', {
                    time: refreshTime,
                  })}
                </span>
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  onClick={() => void query.refetch()}
                >
                  {t('Retry')}
                </Button>
              </div>
            )}
            <div ref={feedTopRef}>
              {visible.length === 0 ? (
                <EmptyState
                  icon={SearchX}
                  title={t('No model matches the filters')}
                  action={
                    <Button
                      type='button'
                      variant='outline'
                      onClick={clearFilters}
                    >
                      {t('Clear filters')}
                    </Button>
                  }
                  bordered
                />
              ) : (
                <ModelFeed
                  items={visible}
                  scrollElement={scroller}
                  barHeight={barHeight}
                  busy={query.isFetching}
                  onOpenRecord={openRecord}
                  onOpenDetails={openDetails}
                  searchInput={searchInput}
                />
              )}
            </div>
          </>
        )}
        {verifyAtBottom && items.length > 0 && verify}
      </div>
    )
  }

  return (
    <div
      ref={setScroller}
      style={scrollerStyle}
      className='relative -mx-3 h-full overflow-y-auto overscroll-contain px-3 sm:-mx-4 sm:px-4'
    >
      <div ref={contentRef} className='space-y-4 pb-4'>
        {readsModelAudit && <VisibilityBanner />}
        {body}
      </div>
      <LazyDialog open={recordOpen} onLoadError={() => setRecordOpen(false)}>
        <RecordDialog
          open={recordOpen}
          onOpenChange={setRecordOpen}
          index={recordItem?.record_index ?? -1}
          publicLog={data?.public_log === true}
        />
      </LazyDialog>
      <LazyDialog open={detailsOpen} onLoadError={() => setDetailsOpen(false)}>
        <DetailsDialog
          open={detailsOpen}
          onOpenChange={setDetailsOpen}
          item={detailsItem}
        />
      </LazyDialog>
    </div>
  )
}
