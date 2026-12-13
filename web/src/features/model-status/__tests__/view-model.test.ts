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
import { describe, expect, it } from 'vitest'

import {
  compareByRank,
  facetCounts,
  formatDay,
  matchesFilters,
  normalizeSearch,
  statusBucket,
  statusRank,
  vendorOf,
  vendorsOf,
} from '../lib/view-model'
import type { PublicModelSummary } from '../types'
import { summary } from './fixtures'

describe('vendor buckets', () => {
  it('keeps a known vendor code', () => {
    expect(vendorOf(summary({ vendor: 'deepseek' }))).toBe('deepseek')
  })

  it('puts an unknown vendor code from a newer server under other', () => {
    const item = summary({ vendor: 'mistral' as PublicModelSummary['vendor'] })

    expect(vendorOf(item)).toBe('other')
  })

  it('lists the vendors present in the fixed filter order', () => {
    const items = [
      summary({ name: 'a', vendor: 'other' }),
      summary({ name: 'b', vendor: 'gemini' }),
      summary({ name: 'c', vendor: 'claude' }),
      summary({ name: 'd', vendor: 'gemini' }),
    ]

    expect(vendorsOf(items)).toEqual(['claude', 'gemini', 'other'])
  })
})

describe('problem-first rank', () => {
  it.each<[string, Partial<PublicModelSummary>, number]>([
    ['inconsistent', { state: 'inconsistent', reason: 'quick_confirmed' }, 0],
    [
      'pending review',
      { state: 'pending_review', reason: 'review_pending' },
      1,
    ],
    ['deep evidence', { state: 'insufficient', reason: 'too_few_passes' }, 2],
    [
      'quick inconclusive',
      { state: 'insufficient', reason: 'quick_inconclusive' },
      2,
    ],
    [
      'quick no reading',
      { state: 'insufficient', reason: 'quick_no_reading' },
      2,
    ],
    ['consistent', { state: 'consistent', reason: 'quick_consistent' }, 3],
    ['stale', { state: 'insufficient', reason: 'quick_stale' }, 4],
    ['not audited', { state: 'not_audited', reason: '' }, 5],
    ['unsupported', { state: 'insufficient', reason: 'quick_unsupported' }, 6],
    ['alias', { state: 'insufficient', reason: 'quick_alias' }, 6],
    ['relay', { state: 'relay', reason: '' }, 7],
    ['unknown state', { state: 'frozen' as PublicModelSummary['state'] }, 8],
  ])('%s ranks %i', (_name, overrides, rank) => {
    expect(statusRank(summary(overrides))).toBe(rank)
  })

  it('orders by rank, then by lower-case name', () => {
    const items = [
      summary({ name: 'beta', state: 'consistent' }),
      summary({ name: 'Alpha', state: 'consistent' }),
      summary({
        name: 'zeta',
        state: 'inconsistent',
        reason: 'quick_confirmed',
      }),
    ]

    expect([...items].sort(compareByRank).map((item) => item.name)).toEqual([
      'zeta',
      'Alpha',
      'beta',
    ])
  })
})

describe('search', () => {
  it('matches "opus 4.7" against claude-opus-4-7', () => {
    const item = summary({ name: 'claude-opus-4-7' })

    expect(matchesFilters(item, { query: normalizeSearch('opus 4.7') })).toBe(
      true
    )
  })

  it('folds full-width input before matching', () => {
    const item = summary({ name: 'gpt-5.5' })

    expect(matchesFilters(item, { query: normalizeSearch('ＧＰＴ５５') })).toBe(
      true
    )
  })

  it('does not match a different name', () => {
    const item = summary({ name: 'gpt-5.5' })

    expect(matchesFilters(item, { query: normalizeSearch('gemini') })).toBe(
      false
    )
  })
})

describe('status buckets and filters', () => {
  it.each<[Partial<PublicModelSummary>, string | null]>([
    [{ state: 'inconsistent' }, 'inconsistent'],
    [{ state: 'pending_review' }, 'pending_review'],
    [{ state: 'consistent' }, 'consistent'],
    [{ state: 'insufficient', reason: 'quick_stale' }, 'no_result'],
    [{ state: 'not_audited', reason: '' }, 'no_result'],
    [{ state: 'relay', reason: '' }, 'relay'],
    [{ state: 'frozen' as PublicModelSummary['state'] }, null],
  ])('%o falls in bucket %s', (overrides, bucket) => {
    expect(statusBucket(summary(overrides))).toBe(bucket)
  })

  it('a vendor filter keeps only that vendor', () => {
    const claude = summary({ name: 'a', vendor: 'claude' })
    const gpt = summary({ name: 'b', vendor: 'gpt' })

    expect(
      [claude, gpt].filter((item) =>
        matchesFilters(item, { query: '', vendor: 'gpt' })
      )
    ).toEqual([gpt])
  })

  it('a status filter keeps only that bucket', () => {
    const stale = summary({
      name: 'a',
      state: 'insufficient',
      reason: 'quick_stale',
    })
    const ok = summary({ name: 'b', state: 'consistent' })

    expect(
      [stale, ok].filter((item) =>
        matchesFilters(item, { query: '', status: 'no_result' })
      )
    ).toEqual([stale])
  })
})

describe('faceted counts', () => {
  const items = [
    summary({
      name: 'claude-opus-4-7',
      vendor: 'claude',
      state: 'pending_review',
    }),
    summary({
      name: 'claude-sonnet-4-5',
      vendor: 'claude',
      state: 'consistent',
    }),
    summary({ name: 'gpt-5.5', vendor: 'gpt', state: 'consistent' }),
    summary({
      name: 'gpt-4o',
      vendor: 'gpt',
      state: 'not_audited',
      reason: '',
    }),
  ]

  it('counts every bucket with vendor and search applied, ignoring the status filter', () => {
    expect(facetCounts(items, { query: '', vendor: 'claude' })).toEqual({
      all: 2,
      inconsistent: 0,
      pending_review: 1,
      consistent: 1,
      no_result: 0,
      relay: 0,
    })
  })

  it('applies the search to the counts', () => {
    expect(
      facetCounts(items, { query: normalizeSearch('gpt') }).consistent
    ).toBe(1)
  })
})

describe('day formatting', () => {
  const now = new Date(Date.UTC(2026, 11, 13, 12))

  it.each([
    ['zh-CN', '12月10日'],
    ['zh-TW', '12月10日'],
    ['fr', '10 déc.'],
  ])('a day of the current year in %s has no year', (locale, expected) => {
    expect(formatDay('2026-12-10', locale, now)).toBe(expected)
  })

  it.each([
    ['zh-CN', '2025年12月10日'],
    ['zh-TW', '2025年12月10日'],
    ['fr', '10 déc. 2025'],
  ])('a day of another year in %s shows the year', (locale, expected) => {
    expect(formatDay('2025-12-10', locale, now)).toBe(expected)
  })

  it('returns an unparsable day as it is', () => {
    expect(formatDay('soon', 'en', now)).toBe('soon')
  })
})
