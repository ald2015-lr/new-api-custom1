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
import * as z from 'zod'

import {
  promotionBonusQuota,
  type PromotionQuotaUnit,
} from '@/features/wallet/lib/promotion'

import { safeJsonParseWithValidation } from '../utils/json-parser'
import { isArray, isObjectRecord } from '../utils/json-validators'

export const TOPUP_PROMOTIONS_KEY = 'payment_setting.topup_promotions'

/** The limits the server checks on save. */
export const TOPUP_PROMOTION_LIMITS = {
  activities: 20,
  offersPerActivity: 20,
  nameLength: 64,
  amount: 1_000_000_000_000,
  /** 2100-01-01T00:00:00Z */
  time: 4_102_444_800,
} as const

type TopupPromotionOfferKind = 'discount' | 'bonus'

/**
 * An offer as stored. Amounts are in the top-up amount unit; `rate` is the
 * pay rate of a discount (0.8 = 20% off), `bonus` the extra amount of a bonus.
 */
type TopupPromotionOfferSetting = {
  /** Assigned by the server on save; '' until then */
  id: string
  kind: TopupPromotionOfferKind
  min_amount: number
  /** 0 = no upper bound */
  max_amount: number
  rate: number
  bonus: number
  once_per_user: boolean
  new_users_only: boolean
}

/** A promotion (活动) as stored. Times are unix seconds, 0 = open-ended. */
export type TopupPromotionSetting = {
  /** Assigned by the server on save; '' until then */
  id: string
  name: string
  enabled: boolean
  starts_at: number
  ends_at: number
  offers: TopupPromotionOfferSetting[]
}

export type TopupPromotionPhase =
  | 'not_started'
  | 'active'
  | 'ended'
  | 'disabled'

function finiteNumber(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

/**
 * Reads the stored option value. Malformed entries are dropped so the editor
 * still shows the valid ones.
 */
export function parseTopupPromotionSettings(
  value: string
): TopupPromotionSetting[] {
  const parsed = safeJsonParseWithValidation<unknown[]>(value, {
    fallback: [],
    validator: isArray,
    context: 'top-up promotions',
  })

  return parsed.flatMap((entry): TopupPromotionSetting[] => {
    if (!isObjectRecord(entry) || !Array.isArray(entry.offers)) return []
    const offers = entry.offers.flatMap(
      (offer): TopupPromotionOfferSetting[] => {
        if (!isObjectRecord(offer)) return []
        if (offer.kind !== 'discount' && offer.kind !== 'bonus') return []
        return [
          {
            id: typeof offer.id === 'string' ? offer.id : '',
            kind: offer.kind,
            min_amount: finiteNumber(offer.min_amount),
            max_amount: finiteNumber(offer.max_amount),
            rate: finiteNumber(offer.rate),
            bonus: finiteNumber(offer.bonus),
            once_per_user: offer.once_per_user === true,
            new_users_only: offer.new_users_only === true,
          },
        ]
      }
    )
    return [
      {
        id: typeof entry.id === 'string' ? entry.id : '',
        name: typeof entry.name === 'string' ? entry.name : '',
        enabled: entry.enabled === true,
        starts_at: finiteNumber(entry.starts_at),
        ends_at: finiteNumber(entry.ends_at),
        offers,
      },
    ]
  })
}

/** Writes promotions into the stored option shape, every field present. */
export function serializeTopupPromotionSettings(
  promotions: TopupPromotionSetting[]
): string {
  return JSON.stringify(
    promotions.map((promotion) => ({
      id: promotion.id,
      name: promotion.name,
      enabled: promotion.enabled,
      starts_at: promotion.starts_at,
      ends_at: promotion.ends_at,
      offers: promotion.offers.map((offer) => ({
        id: offer.id,
        kind: offer.kind,
        min_amount: offer.min_amount,
        max_amount: offer.max_amount,
        rate: offer.rate,
        bonus: offer.bonus,
        once_per_user: offer.once_per_user,
        new_users_only: offer.new_users_only,
      })),
    }))
  )
}

/**
 * Where a promotion stands at `now` (unix seconds) by the browser clock:
 * the start is inclusive, the end exclusive.
 */
export function getTopupPromotionPhase(
  promotion: Pick<TopupPromotionSetting, 'enabled' | 'starts_at' | 'ends_at'>,
  now: number
): TopupPromotionPhase {
  if (!promotion.enabled) return 'disabled'
  if (promotion.starts_at !== 0 && now < promotion.starts_at) {
    return 'not_started'
  }
  if (promotion.ends_at !== 0 && now >= promotion.ends_at) return 'ended'
  return 'active'
}

// ============================================================================
// Dialog form
// ============================================================================

/**
 * An offer in the dialog. Numbers stay as typed until saved. A bonus is
 * entered as "top up `minAmount`, get `total`".
 */
export type TopupPromotionOfferFormValues = {
  id: string
  kind: TopupPromotionOfferKind
  minAmount: string
  maxAmount: string
  rate: string
  total: string
  oncePerUser: boolean
  newUsersOnly: boolean
}

export type TopupPromotionFormValues = {
  name: string
  enabled: boolean
  startsAt: Date | null
  endsAt: Date | null
  offers: TopupPromotionOfferFormValues[]
}

export function newTopupPromotionOffer(): TopupPromotionOfferFormValues {
  return {
    id: '',
    kind: 'bonus',
    minAmount: '',
    maxAmount: '0',
    rate: '',
    total: '',
    oncePerUser: false,
    newUsersOnly: false,
  }
}

function roundTo(value: number, decimals: number): number {
  const factor = 10 ** decimals
  return Math.round(value * factor) / factor
}

function hasAtMostDecimals(value: number, decimals: number): boolean {
  const scaled = value * 10 ** decimals
  return Math.abs(scaled - Math.round(scaled)) < 1e-6
}

function unixSeconds(date: Date | null): number {
  return date ? Math.floor(date.getTime() / 1000) : 0
}

/** The dialog values of a stored promotion, or of a new one. */
export function toTopupPromotionFormValues(
  promotion: TopupPromotionSetting | null
): TopupPromotionFormValues {
  if (!promotion) {
    return {
      name: '',
      enabled: true,
      startsAt: null,
      endsAt: null,
      offers: [newTopupPromotionOffer()],
    }
  }
  return {
    name: promotion.name,
    enabled: promotion.enabled,
    startsAt: promotion.starts_at ? new Date(promotion.starts_at * 1000) : null,
    endsAt: promotion.ends_at ? new Date(promotion.ends_at * 1000) : null,
    offers: promotion.offers.map((offer) => ({
      id: offer.id,
      kind: offer.kind,
      minAmount: String(offer.min_amount),
      maxAmount: String(offer.max_amount),
      rate: offer.kind === 'discount' ? String(offer.rate) : '',
      total:
        offer.kind === 'bonus'
          ? String(roundTo(offer.min_amount + offer.bonus, 2))
          : '',
      oncePerUser: offer.once_per_user,
      newUsersOnly: offer.new_users_only,
    })),
  }
}

/** The stored form of valid dialog values; ids stay as they were. */
export function toTopupPromotionSetting(
  values: TopupPromotionFormValues,
  id: string
): TopupPromotionSetting {
  return {
    id,
    name: values.name.trim(),
    enabled: values.enabled,
    starts_at: unixSeconds(values.startsAt),
    ends_at: unixSeconds(values.endsAt),
    offers: values.offers.map((offer) => {
      const minAmount = Number(offer.minAmount)
      const isDiscount = offer.kind === 'discount'
      return {
        id: offer.id,
        kind: offer.kind,
        min_amount: minAmount,
        max_amount: Number(offer.maxAmount || 0),
        rate: isDiscount ? roundTo(Number(offer.rate), 4) : 0,
        bonus: isDiscount ? 0 : roundTo(Number(offer.total) - minAmount, 2),
        once_per_user: offer.oncePerUser,
        new_users_only: offer.newUsersOnly,
      }
    }),
  }
}

/** A number typed into a field, or NaN when it is not one. */
function typedNumber(text: string): number {
  return text.trim() === '' ? Number.NaN : Number(text)
}

function validateOffer(
  offer: TopupPromotionOfferFormValues,
  index: number,
  unit: PromotionQuotaUnit,
  ctx: z.RefinementCtx
) {
  const path = (field: keyof TopupPromotionOfferFormValues) => [
    'offers',
    index,
    field,
  ]
  const minAmount = typedNumber(offer.minAmount)
  const minValid =
    Number.isInteger(minAmount) &&
    minAmount >= 1 &&
    minAmount <= TOPUP_PROMOTION_LIMITS.amount
  if (!minValid) {
    ctx.addIssue({
      code: 'custom',
      path: path('minAmount'),
      message: 'Enter a whole number from 1 to 1,000,000,000,000',
    })
  }

  const maxAmount = offer.maxAmount.trim() === '' ? 0 : Number(offer.maxAmount)
  const maxValid =
    maxAmount === 0 ||
    (Number.isInteger(maxAmount) &&
      maxAmount <= TOPUP_PROMOTION_LIMITS.amount &&
      (!minValid || maxAmount >= minAmount))
  if (!maxValid) {
    ctx.addIssue({
      code: 'custom',
      path: path('maxAmount'),
      message:
        'Enter 0 or a whole number from the minimum amount to 1,000,000,000,000',
    })
  }

  if (offer.kind === 'discount') {
    const rate = typedNumber(offer.rate)
    if (!(rate > 0 && rate < 1 && hasAtMostDecimals(rate, 4))) {
      ctx.addIssue({
        code: 'custom',
        path: path('rate'),
        message:
          'Enter a rate greater than 0 and less than 1, with at most 4 decimal places',
      })
    }
    return
  }

  const total = typedNumber(offer.total)
  const totalValid =
    Number.isFinite(total) &&
    hasAtMostDecimals(total, 2) &&
    (!minValid || roundTo(total - minAmount, 2) > 0)
  if (!totalValid) {
    ctx.addIssue({
      code: 'custom',
      path: path('total'),
      message:
        'Enter an amount greater than the top-up amount, with at most 2 decimal places',
    })
    return
  }
  // The bonus as stored, converted the way the server checks it on save.
  if (
    minValid &&
    promotionBonusQuota(roundTo(total - minAmount, 2), unit) === null
  ) {
    ctx.addIssue({
      code: 'custom',
      path: path('total'),
      message: 'The bonus must convert to 1 to 9,007,199,254,740,991 quota',
    })
  }
}

/**
 * The dialog schema. `unit` is the site's current amount-to-quota
 * conversion, which the server applies to the bonus on save.
 */
export const createTopupPromotionFormSchema = (unit: PromotionQuotaUnit) =>
  z
    .object({
      name: z.string(),
      enabled: z.boolean(),
      startsAt: z.date().nullable(),
      endsAt: z.date().nullable(),
      offers: z.array(
        z.object({
          id: z.string(),
          kind: z.enum(['discount', 'bonus']),
          minAmount: z.string(),
          maxAmount: z.string(),
          rate: z.string(),
          total: z.string(),
          oncePerUser: z.boolean(),
          newUsersOnly: z.boolean(),
        })
      ),
    })
    .superRefine((values, ctx) => {
      const nameLength = [...values.name.trim()].length
      if (nameLength < 1 || nameLength > TOPUP_PROMOTION_LIMITS.nameLength) {
        ctx.addIssue({
          code: 'custom',
          path: ['name'],
          message: 'Enter a name of 1 to 64 characters',
        })
      }

      const startsAt = unixSeconds(values.startsAt)
      const endsAt = unixSeconds(values.endsAt)
      for (const [field, time] of [
        ['startsAt', startsAt],
        ['endsAt', endsAt],
      ] as const) {
        if (time < 0 || time > TOPUP_PROMOTION_LIMITS.time) {
          ctx.addIssue({
            code: 'custom',
            path: [field],
            message: 'Choose a time before the year 2100',
          })
        }
      }
      if (startsAt > 0 && endsAt > 0 && endsAt <= startsAt) {
        ctx.addIssue({
          code: 'custom',
          path: ['endsAt'],
          message: 'The end must be later than the start',
        })
      }

      if (
        values.offers.length < 1 ||
        values.offers.length > TOPUP_PROMOTION_LIMITS.offersPerActivity
      ) {
        ctx.addIssue({
          code: 'custom',
          path: ['offers'],
          message: 'Add 1 to 20 offers',
        })
      }
      values.offers.forEach((offer, index) =>
        validateOffer(offer, index, unit, ctx)
      )
    })
