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
import { expect, it } from 'vitest'

import type { ModelPricingConfig } from '../api'
import {
  applyModelPrices,
  PRICING_KEYS,
  type PricingOptions,
  type PricingValues,
} from '../pricing'
import {
  carryPriceDraft,
  replacedPrices,
  sameModelPricing,
} from '../pricing-reload'

const EMPTY = Object.fromEntries(
  PRICING_KEYS.map((key) => [key, '{}'])
) as PricingOptions

const config = (prices: Record<string, PricingValues>): ModelPricingConfig => ({
  entries: Object.entries(prices).map(([model_name, configured]) => ({
    model_name,
    version: JSON.stringify(configured),
    configured,
    effective: configured,
  })),
  options: applyModelPrices(EMPTY, new Map(Object.entries(prices))),
  empty_version: '{}',
})
const price = (ModelPrice: number): PricingValues => ({ ModelPrice })
const drafted = (from: ModelPricingConfig, prices: Record<string, number>) =>
  applyModelPrices(
    from.options,
    new Map(Object.entries(prices).map(([name, value]) => [name, price(value)]))
  )

const before = config({ a: price(1), b: price(2), c: price(3) })

it('remembers the former price of the saved models that have another one now', () => {
  const now = config({ a: price(10), b: price(2), new: price(5) })

  const replaced = replacedPrices(['a', 'b', 'c', 'new'], before, now)

  expect([...replaced.keys()]).toEqual(['a', 'c', 'new'])
  expect(replaced.get('a')?.configured).toEqual(price(1))
  expect(replaced.get('new')).toEqual({
    configured: {},
    effective: {},
    version: '{}',
  })
})

it('remembers every saved model while the prices after the save are not known', () => {
  expect([...replacedPrices(['a', 'new'], before, null).keys()]).toEqual([
    'a',
    'new',
  ])
})

it('keeps unsaved changes and drops the one somebody else overtook', () => {
  const draft = drafted(before, { a: 10, b: 20, c: 30, new: 5 })
  const now = config({ a: price(1), b: price(7), c: price(30) })

  const carried = carryPriceDraft({
    before,
    saved: before.options,
    draft,
    now,
    own: new Set(),
  })

  // c already has the wanted price, so nothing is lost there.
  expect(carried.dropped).toEqual(['b'])
  expect(JSON.parse(carried.draft.ModelPrice)).toEqual({
    a: 10,
    b: 7,
    c: 30,
    new: 5,
  })
})

it('keeps a later edit of a model the page itself had saved', () => {
  const carried = carryPriceDraft({
    before,
    saved: before.options,
    draft: drafted(before, { a: 11 }),
    now: config({ a: price(10), b: price(2), c: price(3) }),
    own: new Set(['a']),
  })

  expect(carried.dropped).toEqual([])
  expect(JSON.parse(carried.draft.ModelPrice)).toEqual({ a: 11, b: 2, c: 3 })
})

it('names the models a save of the page changed although their change was withdrawn', () => {
  const carried = carryPriceDraft({
    before,
    saved: before.options,
    draft: drafted(before, { b: 20 }),
    now: config({ a: price(10), b: price(20), c: price(3) }),
    own: new Set(['a', 'b']),
  })

  // b has the price the page still wants to save.
  expect(carried.late).toEqual(['a'])
  expect(JSON.parse(carried.draft.ModelPrice)).toEqual({ a: 10, b: 20, c: 3 })
})

it.each([
  [
    'the same prices in another order',
    { c: price(3), b: price(2), a: price(1) },
    true,
  ],
  ['another price', { a: price(1), b: price(2), c: price(4) }, false],
  ['a model less', { a: price(1), b: price(2) }, false],
  ['another model', { a: price(1), b: price(2), d: price(3) }, false],
])('compares two lists: %s', (_name, prices, isSame) => {
  expect(sameModelPricing(before, config(prices))).toBe(isSame)
})

it('tells a list with a damaged price from one without', () => {
  const problems = [{ key: 'ModelPrice', models: ['z'] }]
  expect(sameModelPricing(before, { ...before, problems })).toBe(false)
})
