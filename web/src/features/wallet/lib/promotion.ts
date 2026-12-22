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
import type { TFunction } from 'i18next'

import { formatNumber } from '@/lib/format'

import type {
  TopupInfo,
  TopupPromotionActivity,
  TopupPromotionKind,
  TopupPromotionOffer,
  TopupPromotionQuote,
  TopupPromotionUserStatus,
} from '../types'

// ============================================================================
// Top-up promotion selection
//
// The server picks the offer a top-up gets and quotes its price; the wallet
// runs the same selection only to label the preset amounts before a quote is
// asked for. Both follow the shared algorithm and test vectors of the
// top-up promotions spec, so the labels match what the quote returns.
// ============================================================================

/**
 * Stripe cannot charge less than its configured price, so it takes bonus
 * offers only and has no permanent-discount candidate.
 */
export type PromotionProvider = 'stripe' | 'other'

export type TopupPromotionSelectionInput = {
  /** Activities in stored order, each offer with the user's status */
  activities: readonly TopupPromotionActivity[]
  /** Top-up amount in the top-up amount unit */
  amount: number
  provider: PromotionProvider
  /** Unix seconds */
  now: number
  /** The permanent per-amount discount (`amount_discount`) */
  amountDiscount: Record<number, number>
}

export type TopupPromotionSelection = {
  /** The activity offer that applies; null when none does or the permanent discount is worth more */
  applied: {
    activity: TopupPromotionActivity
    offer: TopupPromotionOffer
  } | null
  /** Multiplier of the regular price */
  payRate: number
  /** Extra amount credited, in the top-up amount unit */
  bonus: number
}

/** An exact decimal value: n / 10^scale. */
type Decimal = { n: bigint; scale: number }

type Candidate = {
  value: Decimal
  restricted: boolean
  /** 0 = activity offer, 1 = permanent discount */
  source: 0 | 1
  activityIndex: number
  offerIndex: number
  activity: TopupPromotionActivity | null
  offer: TopupPromotionOffer | null
}

const DECIMAL_PATTERN = /^(-?)(\d+)(?:\.(\d+))?(?:e([+-]?\d+))?$/

/**
 * Reads a number as the decimal it prints as. String() gives the shortest
 * digits that read back as the same number, the digits the server's decimal
 * type takes, so 0.9251 is exactly 9251/10000 and not its binary neighbour.
 */
function decimalOf(value: number): Decimal | null {
  if (!Number.isFinite(value)) return null
  const match = DECIMAL_PATTERN.exec(String(value))
  if (!match) return null
  const [, sign, integerDigits, fractionDigits = '', exponent = '0'] = match
  let n = BigInt(`${sign}${integerDigits}${fractionDigits}`)
  let scale = fractionDigits.length - Number(exponent)
  if (scale < 0) {
    n *= 10n ** BigInt(-scale)
    scale = 0
  }
  return { n, scale }
}

function compareDecimal(a: Decimal, b: Decimal): number {
  const scale = Math.max(a.scale, b.scale)
  const left = a.n * 10n ** BigInt(scale - a.scale)
  const right = b.n * 10n ** BigInt(scale - b.scale)
  if (left === right) return 0
  return left > right ? 1 : -1
}

/** amount × (1 − rate), exactly. */
function savingOf(amount: bigint, rate: Decimal): Decimal {
  const one = 10n ** BigInt(rate.scale)
  return { n: amount * (one - rate.n), scale: rate.scale }
}

/** The wallet ceiling, common.MaxWalletQuota: 2^53 − 1. */
const MAX_WALLET_QUOTA = BigInt(Number.MAX_SAFE_INTEGER)

/** How a top-up amount converts to wallet quota on this site. */
export type PromotionQuotaUnit = {
  /** TOKENS display: 1 top-up amount unit = 1 quota */
  tokens: boolean
  /** Quota per unit in the currency display types */
  quotaPerUnit: number
}

/**
 * The wallet quota a bonus (in the top-up amount unit) is credited as, the
 * way the server converts it on save and at order time: × QuotaPerUnit in the
 * currency display types, as is in TOKENS, rounded half away from zero, with
 * exact decimals. Null when the server refuses it: below 1 or above the
 * wallet ceiling.
 */
export function promotionBonusQuota(
  bonus: number,
  unit: PromotionQuotaUnit
): bigint | null {
  let quota = decimalOf(bonus)
  if (!quota) return null
  if (!unit.tokens) {
    const perUnit = decimalOf(unit.quotaPerUnit)
    if (!perUnit) return null
    quota = { n: quota.n * perUnit.n, scale: quota.scale + perUnit.scale }
  }
  if (quota.n <= 0n) return null
  const divisor = 10n ** BigInt(quota.scale)
  const rounded = (quota.n * 2n + divisor) / (divisor * 2n)
  return rounded >= 1n && rounded <= MAX_WALLET_QUOTA ? rounded : null
}

/** Whether a promotion is running at `now` (start inclusive, end exclusive). */
export function isPromotionLive(
  activity: Pick<TopupPromotionActivity, 'enabled' | 'starts_at' | 'ends_at'>,
  now: number
): boolean {
  if (!activity.enabled) return false
  if (activity.starts_at !== 0 && now < activity.starts_at) return false
  return activity.ends_at === 0 || now < activity.ends_at
}

/** Today's pay rate without an activity offer: the permanent discount when positive. */
function legacyPayRate(discount: number | undefined): number {
  return typeof discount === 'number' && discount > 0 ? discount : 1
}

function isBetterCandidate(candidate: Candidate, best: Candidate): boolean {
  const byValue = compareDecimal(candidate.value, best.value)
  if (byValue !== 0) return byValue > 0
  // A once-only or new-users offer is not spent on a tie.
  if (candidate.restricted !== best.restricted) return !candidate.restricted
  if (candidate.source !== best.source) return candidate.source < best.source
  if (candidate.activityIndex !== best.activityIndex) {
    return candidate.activityIndex < best.activityIndex
  }
  return candidate.offerIndex < best.offerIndex
}

function offerValue(offer: TopupPromotionOffer, amount: bigint) {
  if (offer.kind === 'discount') {
    const rate = decimalOf(offer.rate)
    if (!rate || offer.rate <= 0 || offer.rate >= 1) return null
    return savingOf(amount, rate)
  }
  if (offer.kind === 'bonus') {
    return offer.bonus > 0 ? decimalOf(offer.bonus) : null
  }
  return null
}

/**
 * The single offer worth the most to the user for a top-up of `amount`:
 * activity offers whose threshold the amount reaches, and the permanent
 * discount of that exact amount. Ties go to unrestricted offers, then to
 * activity offers, then to list order.
 */
export function selectTopupPromotion(
  input: TopupPromotionSelectionInput
): TopupPromotionSelection {
  const permanent = input.amountDiscount[input.amount]
  const legacy: TopupPromotionSelection = {
    applied: null,
    payRate: legacyPayRate(permanent),
    bonus: 0,
  }
  if (!Number.isSafeInteger(input.amount)) return legacy
  const amount = BigInt(input.amount)

  const candidates: Candidate[] = []
  for (const [activityIndex, activity] of input.activities.entries()) {
    if (!isPromotionLive(activity, input.now)) continue
    for (const [offerIndex, offer] of activity.offers.entries()) {
      if (input.amount < offer.min_amount) continue
      if (offer.max_amount > 0 && input.amount > offer.max_amount) continue
      if (input.provider === 'stripe' && offer.kind === 'discount') continue
      if (offer.once_per_user && offer.user_status === 'used') continue
      if (offer.new_users_only && offer.user_status === 'not_new') continue
      const value = offerValue(offer, amount)
      if (!value) continue
      candidates.push({
        value,
        restricted: offer.once_per_user || offer.new_users_only,
        source: 0,
        activityIndex,
        offerIndex,
        activity,
        offer,
      })
    }
  }

  const permanentRate =
    input.provider !== 'stripe' &&
    typeof permanent === 'number' &&
    permanent > 0 &&
    permanent < 1
      ? decimalOf(permanent)
      : null
  if (permanentRate) {
    candidates.push({
      value: savingOf(amount, permanentRate),
      restricted: false,
      source: 1,
      activityIndex: Number.POSITIVE_INFINITY,
      offerIndex: Number.POSITIVE_INFINITY,
      activity: null,
      offer: null,
    })
  }

  let best: Candidate | null = null
  for (const candidate of candidates) {
    if (!best || isBetterCandidate(candidate, best)) best = candidate
  }
  if (!best?.activity || !best.offer) return legacy
  const applied = { activity: best.activity, offer: best.offer }
  if (best.offer.kind === 'discount') {
    return { applied, payRate: best.offer.rate, bonus: 0 }
  }
  return { applied, payRate: 1, bonus: best.offer.bonus }
}

/**
 * The provider the preset labels assume: Stripe only when it is the sole
 * way to top up an amount of one's choice.
 */
export function getPresetPromotionProvider(
  topupInfo: TopupInfo | null
): PromotionProvider {
  if (!topupInfo?.enable_stripe_topup) return 'other'
  const otherAmountMethods =
    topupInfo.enable_online_topup ||
    topupInfo.enable_waffo_topup ||
    topupInfo.enable_waffo_pancake_topup
  return otherAmountMethods ? 'other' : 'stripe'
}

// ============================================================================
// Parsing the top-up info
// ============================================================================

const USER_STATUSES: readonly TopupPromotionUserStatus[] = [
  'available',
  'used',
  'not_new',
]

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value)
}

function finiteNumber(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

function parsePromotionOffer(value: unknown): TopupPromotionOffer | null {
  if (!isRecord(value) || typeof value.id !== 'string') return null
  const kind = value.kind
  if (kind !== 'discount' && kind !== 'bonus') return null
  const userStatus = USER_STATUSES.find(
    (status) => status === value.user_status
  )
  return {
    id: value.id,
    kind: kind as TopupPromotionKind,
    min_amount: finiteNumber(value.min_amount),
    max_amount: finiteNumber(value.max_amount),
    rate: finiteNumber(value.rate),
    bonus: finiteNumber(value.bonus),
    once_per_user: value.once_per_user === true,
    new_users_only: value.new_users_only === true,
    user_status: userStatus ?? 'available',
  }
}

/** Reads `promotions` of the top-up info, dropping malformed entries. */
export function parseTopupPromotions(value: unknown): TopupPromotionActivity[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((entry): TopupPromotionActivity[] => {
    if (!isRecord(entry) || typeof entry.id !== 'string') return []
    if (typeof entry.name !== 'string' || !Array.isArray(entry.offers)) {
      return []
    }
    const offers = entry.offers.flatMap((offer) => {
      const parsed = parsePromotionOffer(offer)
      return parsed ? [parsed] : []
    })
    if (offers.length === 0) return []
    return [
      {
        id: entry.id,
        name: entry.name,
        enabled: entry.enabled !== false,
        starts_at: finiteNumber(entry.starts_at),
        ends_at: finiteNumber(entry.ends_at),
        offers,
      },
    ]
  })
}

/** Reads the `promotion` of a quote response; null when absent or malformed. */
export function parsePromotionQuote(
  value: unknown
): TopupPromotionQuote | null {
  if (!isRecord(value)) return null
  const kind = value.kind
  if (kind !== 'discount' && kind !== 'bonus') return null
  if (typeof value.offer_id !== 'string') return null
  return {
    activity_id: typeof value.activity_id === 'string' ? value.activity_id : '',
    activity_name:
      typeof value.activity_name === 'string' ? value.activity_name : '',
    offer_id: value.offer_id,
    kind,
    rate: finiteNumber(value.rate),
    bonus: finiteNumber(value.bonus),
    bonus_quota: finiteNumber(value.bonus_quota),
    once_per_user: value.once_per_user === true,
    new_users_only: value.new_users_only === true,
    ends_at: finiteNumber(value.ends_at),
    regular_money:
      typeof value.regular_money === 'string' ? value.regular_money : '',
  }
}

// ============================================================================
// Labels
// ============================================================================

/** A pay rate in basis points (0.8 → 8000). */
export function promotionRateBp(rate: number): number {
  return Math.round(rate * 10000)
}

/**
 * Parameters of the `Promo {{percent}}% off` label: `percent` off with up to
 * 2 decimals (20, 7.49) and `tenths`, the Chinese 折 (8, 9.251).
 */
export function promotionDiscountParams(
  rateBp: number,
  locale?: string
): { percent: string; tenths: string } {
  return {
    percent: formatNumber((10000 - rateBp) / 100, locale),
    // formatNumber keeps 2 decimals; a rate of 4 decimals needs 3 here.
    tenths: new Intl.NumberFormat(locale, {
      maximumFractionDigits: 3,
    }).format(rateBp / 1000),
  }
}

/**
 * A promotion amount (threshold or bonus) as the preset amounts show it:
 * the top-up amount times the display exchange rate.
 */
function formatPromotionAmount(
  amount: number,
  usdExchangeRate: number,
  locale?: string
): string {
  return formatNumber(amount * usdExchangeRate, locale)
}

/**
 * The badge of an offer, `Promo 20% off` or `Promo +5`, with the bonus shown
 * like the preset amounts.
 */
export function getPromotionOfferLabel(
  t: TFunction,
  offer: { kind: TopupPromotionKind; rate: number; bonus: number },
  usdExchangeRate: number,
  locale?: string
): string {
  if (offer.kind === 'discount') {
    return t(
      'Promo {{percent}}% off',
      promotionDiscountParams(promotionRateBp(offer.rate), locale)
    )
  }
  return t('Promo +{{amount}}', {
    amount: formatPromotionAmount(offer.bonus, usdExchangeRate, locale),
  })
}

/** Which amounts an offer covers: one tier, a threshold or a range. */
export function getPromotionRangeLabel(
  t: TFunction,
  offer: Pick<TopupPromotionOffer, 'min_amount' | 'max_amount'>,
  usdExchangeRate: number,
  locale?: string
): string {
  const min = formatPromotionAmount(offer.min_amount, usdExchangeRate, locale)
  if (offer.max_amount === 0) {
    return t('Top up {{amount}} or more', { amount: min })
  }
  if (offer.max_amount === offer.min_amount) {
    return t('Top up {{amount}}', { amount: min })
  }
  return t('Top up {{min}} to {{max}}', {
    min,
    max: formatPromotionAmount(offer.max_amount, usdExchangeRate, locale),
  })
}
