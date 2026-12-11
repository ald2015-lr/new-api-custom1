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
import { afterEach, describe, expect, it } from 'vitest'

import { toIntlLocale } from '@/i18n/languages'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { formatPValue, formatUsd } from '../lib/format'

// Intl separates groups and currency signs with (narrow) no-break spaces.
const plainSpaces = (text: string) => text.replaceAll(/[  ]/g, ' ')

afterEach(() => {
  useSystemConfigStore
    .getState()
    .setConfig({ currency: { ...DEFAULT_CURRENCY_CONFIG } })
})

describe('formatUsd', () => {
  it.each([
    ['zhCN', 'US$1,234.50'],
    ['zhTW', 'US$1,234.50'],
    ['en', '$1,234.50'],
    ['fr', '1 234,50 $US'],
    ['ru', '1 234,50 $'],
    ['ja', '$1,234.50'],
    ['vi', '1.234,50 US$'],
  ])('formats USD for interface language %s as %s', (language, expected) => {
    expect(plainSpaces(formatUsd(1234.5, toIntlLocale(language)))).toBe(
      expected
    )
  })

  it('falls back to the default locale for an invalid interface language', () => {
    const locale = toIntlLocale('not a language!')

    expect(locale).toBeUndefined()
    expect(formatUsd(1234.5, locale)).toBe(formatUsd(1234.5, undefined))
  })

  it('stays in USD when the site displays amounts in another currency', () => {
    useSystemConfigStore.getState().setConfig({
      currency: {
        ...DEFAULT_CURRENCY_CONFIG,
        quotaDisplayType: 'CNY',
        usdExchangeRate: 7,
      },
    })

    expect(formatUsd(10, 'en')).toBe('$10.00')
  })

  it('keeps four fraction digits for amounts below one cent', () => {
    expect(formatUsd(0.0042, 'en')).toBe('$0.0042')
  })
})

describe('formatPValue', () => {
  it.each([
    [0.0004, '0.0004'],
    [0.00002, '2E-5'],
    [1e-7, '1E-7'],
    [0.5, '0.5'],
  ])('formats %s as %s', (value, expected) => {
    expect(formatPValue(value, 'en')).toBe(expected)
  })

  it('shows a dash for a missing p-value', () => {
    expect(formatPValue(null, 'en')).toBe('-')
  })
})
