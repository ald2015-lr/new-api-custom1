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

import { getSyncPriceLines } from '@/features/system-settings/models/upstream-ratio-sync-helpers'

import { formatPricingAmount } from '../currency'

const site = (exchangeRate: number) => ({
  label: 'CNY',
  symbol: '¥',
  exchangeRate,
})
const amounts = [0.01, 0.5, 1, 1.5, 2, 4, 5, 20, 100, 299.99]
const twelveDecimals = (value: number) => Number(value.toFixed(12))

it.each([6.9, 7, 7.15, 7.2, 7.3])(
  'shows a price stored in USD as it was entered at rate %d',
  (rate) => {
    for (const amount of amounts) {
      expect(
        formatPricingAmount(twelveDecimals(amount / rate), site(rate))
      ).toBe(`¥${amount}`)
    }
  }
)

it('shows prices kept as old ratios without the digits the ratios lack', () => {
  // ¥2 input and ¥15 output, as the old editor stored them.
  const input = twelveDecimals(2 / 7.3)
  const lines = getSyncPriceLines(
    {
      model_ratio: twelveDecimals(input / 2),
      completion_ratio: twelveDecimals(15 / 7.3 / input),
    },
    (key) => key,
    site(7.3)
  )
  expect(lines.map((line) => line.value)).toEqual(['¥2', '¥15'])
})

it('keeps small prices and prices with many digits apart', () => {
  expect(formatPricingAmount(0.000001, site(7.3))).toBe('¥0.0000073')
  expect(formatPricingAmount(0.123456789 / 7.3, site(7.3))).toBe('¥0.123456789')
})
