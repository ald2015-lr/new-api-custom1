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

import { buildPricingChanges, type ModelPricingConfig } from '../api'
import {
  applyModelPrices,
  PRICING_KEYS,
  type PricingOptions,
  type PricingValues,
} from '../pricing'
import { carryPriceDraft, modelsStoredBy } from '../pricing-reload'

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

it('recognizes a stored save by the prices it sent', () => {
  const save = buildPricingChanges(
    before,
    before.options,
    drafted(before, { a: 10, b: 20, new: 5 })
  )
  const stored = config({
    a: price(10),
    b: price(20),
    c: price(3),
    new: price(5),
  })

  expect(modelsStoredBy(save, before, stored)).toEqual(['a', 'b', 'new'])
  expect(modelsStoredBy(save, before, before)).toEqual([])
  // Somebody else changed one of the models instead.
  expect(
    modelsStoredBy(
      save,
      before,
      config({ a: price(7), b: price(2), c: price(3) })
    )
  ).toEqual([])
})

it('names the models a reset changed', () => {
  expect(
    modelsStoredBy('all', before, config({ b: price(2), c: price(9) }))
  ).toEqual(['a', 'c'])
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
