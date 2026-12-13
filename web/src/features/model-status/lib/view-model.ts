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
import { formatNumber } from '@/lib/format'

import {
  SENTENCE_KEYS,
  STATUS_BADGES,
  UNKNOWN_STATE_TONE,
  VENDOR_LABEL_KEYS,
  VENDOR_ORDER,
  type StatusBadgeLook,
} from '../constants'
import type { PublicModelSummary, StatusFilter, Vendor } from '../types'

/** Reasons of `insufficient` that rank below a consistent name. */
const LOW_RANK_INSUFFICIENT: Record<string, number> = {
  quick_stale: 4,
  quick_unsupported: 6,
  quick_alias: 6,
}

const STATE_RANKS: Record<string, number> = {
  inconsistent: 0,
  pending_review: 1,
  consistent: 3,
  not_audited: 5,
  relay: 7,
}

/** Rank of a state this page does not know: after every known one. */
const UNKNOWN_RANK = 8

/**
 * Problem-first rank shared with the server: mismatches, pending reviews,
 * open questions with evidence, consistent names, then the names without a
 * usable result.
 */
export function statusRank(item: PublicModelSummary): number {
  if (item.state === 'insufficient') {
    return LOW_RANK_INSUFFICIENT[item.reason] ?? 2
  }
  return STATE_RANKS[item.state] ?? UNKNOWN_RANK
}

/** Rank order, then the lower-case name in code-point order. */
export function compareByRank(
  a: PublicModelSummary,
  b: PublicModelSummary
): number {
  const byRank = statusRank(a) - statusRank(b)
  if (byRank !== 0) return byRank
  const left = a.name.toLowerCase()
  const right = b.name.toLowerCase()
  if (left === right) return 0
  return left < right ? -1 : 1
}

const BUCKETS: Record<string, StatusFilter> = {
  inconsistent: 'inconsistent',
  pending_review: 'pending_review',
  consistent: 'consistent',
  insufficient: 'no_result',
  not_audited: 'no_result',
  relay: 'relay',
}

/** The status filter an item falls under; null for an unknown state. */
export function statusBucket(item: PublicModelSummary): StatusFilter | null {
  return BUCKETS[item.state] ?? null
}

/** The vendor bucket; an unknown code from a newer server is `other`. */
export function vendorOf(item: PublicModelSummary): Vendor {
  return item.vendor in VENDOR_LABEL_KEYS ? item.vendor : 'other'
}

/** The vendors present, in the filter order. */
export function vendorsOf(items: readonly PublicModelSummary[]): Vendor[] {
  const present = new Set(items.map(vendorOf))
  return VENDOR_ORDER.filter((vendor) => present.has(vendor))
}

/**
 * Search text in a comparable form: compatibility-folded (full-width
 * letters), lower case, without spaces, dots, underscores and hyphens, so
 * that "opus 4.7" finds claude-opus-4-7.
 */
export function normalizeSearch(text: string): string {
  return text
    .normalize('NFKC')
    .toLowerCase()
    .replaceAll(/[\s._-]+/g, '')
}

/** Active filters; `query` is already normalized. */
export type ModelFilters = {
  query: string
  status?: StatusFilter
  vendor?: Vendor
}

/** Whether an item passes every active filter. */
export function matchesFilters(
  item: PublicModelSummary,
  filters: ModelFilters
): boolean {
  if (filters.vendor && vendorOf(item) !== filters.vendor) return false
  if (filters.status && statusBucket(item) !== filters.status) return false
  if (filters.query === '') return true
  return normalizeSearch(item.name).includes(filters.query)
}

export type FacetCounts = Record<StatusFilter | 'all', number>

/**
 * Items per status bucket with the vendor filter and the search applied
 * (the status filter itself is ignored), so every tile shows what picking
 * it would show.
 */
export function facetCounts(
  items: readonly PublicModelSummary[],
  filters: Omit<ModelFilters, 'status'>
): FacetCounts {
  const counts: FacetCounts = {
    all: 0,
    inconsistent: 0,
    pending_review: 0,
    consistent: 0,
    no_result: 0,
    relay: 0,
  }
  for (const item of items) {
    if (!matchesFilters(item, filters)) continue
    counts.all += 1
    const bucket = statusBucket(item)
    if (bucket) counts[bucket] += 1
  }
  return counts
}

const DAY_PATTERN = /^(\d{4})-(\d{2})-(\d{2})$/

/**
 * A UTC day (YYYY-MM-DD) as a short date in `locale` (an Intl locale), with
 * the year only when it is not the current UTC year. An unparsable value is
 * returned as it is.
 */
export function formatDay(
  day: string,
  locale: string | undefined,
  now: Date
): string {
  const match = DAY_PATTERN.exec(day)
  if (!match) return day
  const year = Number(match[1])
  const date = new Date(Date.UTC(year, Number(match[2]) - 1, Number(match[3])))
  const options: Intl.DateTimeFormatOptions = {
    month: 'short',
    day: 'numeric',
    timeZone: 'UTC',
  }
  if (year !== now.getUTCFullYear()) options.year = 'numeric'
  return new Intl.DateTimeFormat(locale, options).format(date)
}

/**
 * Whether the card of an item carries the "Deep comparison" tag: deep
 * comparison on, and not a relay line, whose deep result this page never
 * shows.
 */
export function showsDeepTag(item: PublicModelSummary): boolean {
  return item.deep && !item.relay
}

/** The title the verify section has on this install. */
export function verifyTitleKey(publicLog: boolean, anyDeep: boolean): string {
  return publicLog && anyDeep
    ? 'How to check that this site is not faking it'
    : 'How the checks are done'
}

/** The status badge of an item; an unknown state shows its raw code. */
export function statusBadgeOf(item: PublicModelSummary): StatusBadgeLook {
  switch (item.state) {
    case 'consistent':
      return item.basis === 'deep'
        ? STATUS_BADGES.consistentDeep
        : STATUS_BADGES.consistentQuick
    case 'pending_review':
      return STATUS_BADGES.pendingReview
    case 'inconsistent':
      return STATUS_BADGES.inconsistent
    case 'insufficient':
      return insufficientBadgeOf(item.reason)
    case 'not_audited':
      return STATUS_BADGES.notAudited
    case 'relay':
      return STATUS_BADGES.relay
    default:
      return {
        labelKey: item.state,
        variant: 'neutral',
        icon: null,
        tone: UNKNOWN_STATE_TONE,
      }
  }
}

function insufficientBadgeOf(reason: string): StatusBadgeLook {
  if (reason === 'quick_stale') return STATUS_BADGES.quickStale
  if (reason === 'quick_unsupported') return STATUS_BADGES.quickUnsupported
  if (reason === 'quick_alias') return STATUS_BADGES.quickAlias
  return STATUS_BADGES.insufficient
}

/** The sentence of a card: an i18n key and formatted interpolations. */
export type CardSentence = {
  key: string
  params: Record<string, string>
  /** i18n key of the `vendor` interpolation, translated by the card. */
  vendorLabelKey?: string
}

/** What the sentence needs besides the item. */
export type SentenceContext = {
  /** Intl locale. */
  locale: string | undefined
  now: Date
}

/** Vendors whose quick check reads only the family. */
const FAMILY_ONLY_VENDORS = new Set<string>(['deepseek', 'qwen', 'glm'])

/**
 * The one plain sentence that explains an item's status. It promises no
 * more than the deciding check can see; null for an unknown state.
 */
export function cardSentence(
  item: PublicModelSummary,
  context: SentenceContext
): CardSentence | null {
  const day = (value: string) => formatDay(value, context.locale, context.now)
  const number = (value: number) => formatNumber(value, context.locale)
  switch (item.state) {
    case 'consistent':
      if (item.basis === 'deep') {
        if (item.passes_in_window === item.audits_in_window) {
          return {
            key: SENTENCE_KEYS.deepAllPassed,
            params: { n: number(item.audits_in_window) },
          }
        }
        return {
          key: SENTENCE_KEYS.deepSomePassed,
          params: {
            passes: number(item.passes_in_window),
            audits: number(item.audits_in_window),
          },
        }
      }
      return quickConsistentSentence(item, day, number)
    case 'pending_review':
      return {
        key:
          item.basis === 'deep'
            ? SENTENCE_KEYS.deepPending
            : SENTENCE_KEYS.quickPending,
        params: { day: day(item.event_day || item.last_checked_day) },
      }
    case 'inconsistent':
      if (item.basis !== 'deep') {
        return { key: SENTENCE_KEYS.quickConfirmed, params: {} }
      }
      if (item.reason === 'incident_open') {
        return { key: SENTENCE_KEYS.deepIncidentOpen, params: {} }
      }
      return {
        key:
          item.reason === 'awaiting_clear_passes'
            ? SENTENCE_KEYS.deepAwaitingClear
            : SENTENCE_KEYS.deepConfirmedReject,
        params: { n: number(item.clear_passes) },
      }
    case 'insufficient':
      return insufficientSentence(item, number)
    case 'not_audited':
      return { key: SENTENCE_KEYS.notAudited, params: {} }
    case 'relay':
      return { key: SENTENCE_KEYS.relay, params: {} }
    default:
      return null
  }
}

function quickConsistentSentence(
  item: PublicModelSummary,
  day: (value: string) => string,
  number: (value: number) => string
): CardSentence {
  const vendor = vendorOf(item)
  if (FAMILY_ONLY_VENDORS.has(vendor)) {
    return {
      key: SENTENCE_KEYS.quickFamily,
      params: {},
      vendorLabelKey: VENDOR_LABEL_KEYS[vendor],
    }
  }
  const reported = vendor === 'gpt'
  const allOfMany =
    item.audits_in_window >= 2 &&
    item.passes_in_window === item.audits_in_window
  if (allOfMany) {
    return {
      key: reported
        ? SENTENCE_KEYS.quickReportedMany
        : SENTENCE_KEYS.quickNothingMany,
      params: {
        n: number(item.audits_in_window),
        days: number(item.window_days),
      },
    }
  }
  return {
    key: reported
      ? SENTENCE_KEYS.quickReportedLatest
      : SENTENCE_KEYS.quickNothingLatest,
    params: { date: day(item.last_checked_day) },
  }
}

const INSUFFICIENT_SENTENCE_KEYS: Record<string, string> = {
  baseline_stale: SENTENCE_KEYS.deepBaselineStale,
  review_unconfirmed: SENTENCE_KEYS.deepReviewUnconfirmed,
  quick_inconclusive: SENTENCE_KEYS.quickInconclusive,
  quick_no_reading: SENTENCE_KEYS.quickNoReading,
  quick_unsupported: SENTENCE_KEYS.quickUnsupported,
  quick_alias: SENTENCE_KEYS.quickAlias,
}

function insufficientSentence(
  item: PublicModelSummary,
  number: (value: number) => string
): CardSentence {
  if (item.reason === 'quick_stale') {
    return {
      key: SENTENCE_KEYS.quickStale,
      params: { days: number(item.window_days) },
    }
  }
  const key = INSUFFICIENT_SENTENCE_KEYS[item.reason]
  if (key) return { key, params: {} }
  return {
    key:
      item.basis === 'quick'
        ? SENTENCE_KEYS.quickInconclusive
        : SENTENCE_KEYS.deepInsufficient,
    params: {},
  }
}
