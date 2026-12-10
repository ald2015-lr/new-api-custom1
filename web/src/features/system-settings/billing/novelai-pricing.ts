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
import i18next from 'i18next'
import * as z from 'zod'

import { safeJsonParseWithValidation } from '../utils/json-parser'
import { isObjectRecord } from '../utils/json-validators'

/** Option key of the NovelAI price table: a JSON string, prices in USD. */
export const NOVELAI_PRICING_KEY = 'novelai_pricing'

// The highest prices the server accepts, in USD.
const NOVELAI_ITEM_PRICE_MAX_USD = 5
const NOVELAI_ANLAS_PRICE_MAX_USD = 0.5

export const NOVELAI_MIN_GROUP_RATIO_DEFAULT = 0.8

export type NovelAIPriceField =
  | 'unlimited_image'
  | 'v5_medium_image'
  | 'v5_image'
  | 'v5_long_image'
  | 'precise_reference'
  | 'upscale'
  | 'anlas'

export type NovelAIPriceRow = {
  field: NovelAIPriceField
  /** i18n keys, registered in static-keys.ts. */
  labelKey: string
  descriptionKey: string
  unitKey: string
  /**
   * The operator's default in CNY. Until the option is saved, the server
   * prices by it converted to USD at the site's USDExchangeRate.
   */
  defaultCNY: number
}

/** The rows of the price table, in the order the settings page lists them. */
export const NOVELAI_PRICE_ROWS: readonly NovelAIPriceRow[] = [
  {
    field: 'unlimited_image',
    labelKey: 'V4.5, V4, V3 and Furry image',
    descriptionKey:
      'One image within the free size (up to 1 MP and 28 steps) on the models NovelAI Opus generates without limit. V5 Curated inpainting runs on V4.5 and uses this price too.',
    unitKey: 'per image',
    defaultCNY: 0.02,
  },
  {
    field: 'v5_medium_image',
    labelKey: 'V5 Full Medium image',
    descriptionKey:
      'One image within the free size at up to 14 steps, without Precise Reference.',
    unitKey: 'per image',
    defaultCNY: 0.06,
  },
  {
    field: 'v5_image',
    labelKey: 'V5 image, up to 23 steps',
    descriptionKey:
      'One image within the free size at up to 23 steps on V5 Full or Curated. V5 Full Medium uses this price at 15 to 23 steps, or with Precise Reference at up to 23 steps.',
    unitKey: 'per image',
    defaultCNY: 0.1,
  },
  {
    field: 'v5_long_image',
    labelKey: 'V5 image, 24 to 28 steps',
    descriptionKey:
      'One image within the free size at 24 to 28 steps on V5 Full, Curated or Full Medium. Requests that set no steps use 28, except V5 Full Medium on the chat and OpenAI image APIs, which always runs at 14 steps.',
    unitKey: 'per image',
    defaultCNY: 0.12,
  },
  {
    field: 'precise_reference',
    labelKey: 'Precise Reference',
    descriptionKey: 'For each reference image, on each generated image.',
    unitKey: 'per reference',
    defaultCNY: 0.12,
  },
  {
    field: 'upscale',
    labelKey: '2x upscale',
    descriptionKey: 'For each image the upscaler actually doubles.',
    unitKey: 'per image',
    defaultCNY: 0.09,
  },
  {
    field: 'anlas',
    labelKey: 'Other Anlas costs',
    descriptionKey:
      'Everything else NovelAI charges Anlas for, at the Anlas it costs: further images of a request, sizes over 1 MP, more than 28 steps, Enhance Max, HD, vibe references NovelAI charges for, V5 images once the V5 allowance is used up, and every image while the account is not known to be on Opus.',
    unitKey: 'per Anlas',
    defaultCNY: 0.0225,
  },
]

// The exchange rate the server converts the defaults at while the site's
// USDExchangeRate is not a positive number.
const NOVELAI_FALLBACK_USD_EXCHANGE_RATE = 7.3

/** A row's default in USD, as the server applies it before the option is saved. */
export function novelAIDefaultPriceUSD(
  row: NovelAIPriceRow,
  usdExchangeRate: number
): string {
  const rate =
    Number.isFinite(usdExchangeRate) && usdExchangeRate > 0
      ? usdExchangeRate
      : NOVELAI_FALLBACK_USD_EXCHANGE_RATE
  return String(row.defaultCNY / rate)
}

/**
 * The form of the price table. Prices stay USD strings, the value the
 * pricing amount inputs own; the ratio is the text of its input.
 */
export type NovelAIPricingFormInput = {
  enabled: boolean
  min_group_ratio: string
  edits_free_on_opus: boolean
  free_only: boolean
} & Record<NovelAIPriceField, string>

/**
 * Reads the stored `novelai_pricing` value. The server always sends the
 * table in effect, its defaults until saved; a field it does not send (an
 * older server) shows the operator's default.
 */
export function parseNovelAIPricing(
  value: string | undefined | null,
  usdExchangeRate: number
): NovelAIPricingFormInput {
  const stored = safeJsonParseWithValidation<Record<string, unknown>>(value, {
    fallback: {},
    validator: isObjectRecord,
    context: 'NovelAI pricing',
  })
  const finite = (key: string): number | undefined => {
    const number = stored[key]
    return typeof number === 'number' && Number.isFinite(number)
      ? number
      : undefined
  }
  const prices = {} as Record<NovelAIPriceField, string>
  for (const row of NOVELAI_PRICE_ROWS) {
    const price = finite(row.field)
    prices[row.field] =
      price === undefined
        ? novelAIDefaultPriceUSD(row, usdExchangeRate)
        : String(price)
  }
  return {
    enabled: typeof stored.enabled === 'boolean' ? stored.enabled : true,
    ...prices,
    min_group_ratio: String(
      finite('min_group_ratio') ?? NOVELAI_MIN_GROUP_RATIO_DEFAULT
    ),
    edits_free_on_opus:
      typeof stored.edits_free_on_opus === 'boolean'
        ? stored.edits_free_on_opus
        : true,
    free_only: typeof stored.free_only === 'boolean' ? stored.free_only : false,
  }
}

/**
 * The checks the server makes on save: every price finite, above 0 and at
 * most its cap; the group ratio floor from 0 to 1. `formatUSD` shows a cap
 * in the currency the prices are entered in.
 */
export function createNovelAIPricingSchema(formatUSD: (usd: number) => string) {
  const price = (maxUSD: number) =>
    z.string().refine(
      (value) => {
        if (value.trim() === '') return false
        const usd = Number(value)
        return Number.isFinite(usd) && usd > 0 && usd <= maxUSD
      },
      {
        error: () =>
          i18next.t('Enter a price above 0 and at most {{max}}', {
            max: formatUSD(maxUSD),
          }),
      }
    )
  return z.object({
    enabled: z.boolean(),
    unlimited_image: price(NOVELAI_ITEM_PRICE_MAX_USD),
    v5_medium_image: price(NOVELAI_ITEM_PRICE_MAX_USD),
    v5_image: price(NOVELAI_ITEM_PRICE_MAX_USD),
    v5_long_image: price(NOVELAI_ITEM_PRICE_MAX_USD),
    precise_reference: price(NOVELAI_ITEM_PRICE_MAX_USD),
    upscale: price(NOVELAI_ITEM_PRICE_MAX_USD),
    anlas: price(NOVELAI_ANLAS_PRICE_MAX_USD),
    min_group_ratio: z.string().refine(
      (value) => {
        if (value.trim() === '') return false
        const ratio = Number(value)
        return Number.isFinite(ratio) && ratio >= 0 && ratio <= 1
      },
      { error: () => i18next.t('Enter a number from 0 to 1') }
    ),
    edits_free_on_opus: z.boolean(),
    free_only: z.boolean(),
  }) satisfies z.ZodType<NovelAIPricingFormInput>
}

/** The option value of a valid form: the table as JSON, in USD. */
export function serializeNovelAIPricing(
  values: NovelAIPricingFormInput
): string {
  const prices: Partial<Record<NovelAIPriceField, number>> = {}
  for (const row of NOVELAI_PRICE_ROWS) {
    prices[row.field] = Number(values[row.field])
  }
  return JSON.stringify({
    enabled: values.enabled,
    ...prices,
    min_group_ratio: Number(values.min_group_ratio),
    edits_free_on_opus: values.edits_free_on_opus,
    free_only: values.free_only,
  })
}
