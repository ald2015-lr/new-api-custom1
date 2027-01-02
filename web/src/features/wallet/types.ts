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
// ============================================================================
// Wallet Type Definitions
// ============================================================================

/**
 * Generic API response
 */
export interface ApiResponse<T = unknown> {
  success?: boolean
  message?: string
  data?: T
}

/**
 * Standard API response types
 */
export type TopupInfoResponse = ApiResponse<TopupInfo>
export type RedemptionResponse = ApiResponse<number> & {
  /** The quota an earlier request added for this code; `data` is 0 then. */
  already_redeemed?: number
}
/**
 * A quote endpoint's answer: `data` is the money to pay, formatted by the
 * server. `promotion` is present only when an activity offer applies.
 */
export type AmountResponse = ApiResponse<string> & {
  promotion?: TopupPromotionQuote
}
export type PaymentResponse = ApiResponse<Record<string, unknown>> & {
  url?: string
}
export type StripePaymentResponse = ApiResponse<{ pay_link: string }>
export type AffiliateCodeResponse = ApiResponse<string>
export type AffiliateTransferResponse = ApiResponse
export type CreemPaymentResponse = ApiResponse<{ checkout_url: string }>
export type WaffoPaymentResponse = ApiResponse<
  { payment_url?: string } | string
>
export type WaffoPancakePaymentResponse = ApiResponse<
  | {
      checkout_url?: string
      session_id?: string
      expires_at?: number | string
      order_id?: string
      // Self-service session token + expiry — surfaced by the backend so
      // future flows (refund / cancel from new-api's own UI) can use them
      // without re-issuing checkout. Not consumed by the current handler.
      token?: string
      token_expires_at?: number | string
    }
  | string
>

/**
 * Creem product configuration
 */
export interface CreemProduct {
  /** Product display name */
  name: string
  /** Creem product ID */
  productId: string
  /** Product price */
  price: number
  /** Quota amount to credit */
  quota: number
  /** Currency (USD or EUR) */
  currency: 'USD' | 'EUR'
}

/**
 * Creem payment request
 */
export interface CreemPaymentRequest {
  /** Creem product ID */
  product_id: string
  /** Payment method identifier */
  payment_method: 'creem'
}

/**
 * Payment method configuration
 */
export interface PaymentMethod {
  /** Display name of payment method */
  name: string
  /** Payment method type identifier */
  type: string
  /** Legacy optional color for UI display */
  color?: string
  /** Minimum topup amount for this payment method */
  min_topup?: number
  /** Optional react-icons component name or safe icon URL */
  icon?: string
}

/**
 * Waffo payment method configuration
 */
export interface WaffoPayMethod {
  /** Display name of payment method */
  name: string
  /** Optional icon path */
  icon?: string
  /** Waffo pay method type */
  payMethodType?: string
  /** Waffo pay method name */
  payMethodName?: string
}

/**
 * Topup configuration information
 */
export interface TopupInfo {
  /** Whether online topup is enabled */
  enable_online_topup: boolean
  /** Whether Stripe topup is enabled */
  enable_stripe_topup: boolean
  /** Available payment methods */
  pay_methods: PaymentMethod[]
  /** Minimum topup amount for online topup */
  min_topup: number
  /** Minimum topup amount for Stripe */
  stripe_min_topup: number
  /** Preset amount options */
  amount_options: number[]
  /** Discount rates by amount */
  discount: Record<number, number>
  /** Optional topup link for purchasing codes */
  topup_link?: string
  /** What an amount unit costs (Epay); absent on older backends */
  price?: number
  /**
   * How many minutes an unpaid order keeps its price; absent on older
   * backends, where it does for good.
   */
  order_price_minutes?: number
  /** Whether Creem topup is enabled */
  enable_creem_topup?: boolean
  /** Available Creem products */
  creem_products?: CreemProduct[]
  /** Whether Waffo topup is enabled */
  enable_waffo_topup?: boolean
  /** Available Waffo payment methods */
  waffo_pay_methods?: WaffoPayMethod[]
  /** Minimum topup amount for Waffo */
  waffo_min_topup?: number
  /** Whether Waffo Pancake topup is enabled */
  enable_waffo_pancake_topup?: boolean
  /** Minimum topup amount for Waffo Pancake */
  waffo_pancake_min_topup?: number
  /** Whether redemption code usage is enabled */
  enable_redemption?: boolean
  /** Whether compliance confirmation has been completed */
  payment_compliance_confirmed?: boolean
  /** Current compliance terms version */
  payment_compliance_terms_version?: string
  /**
   * Live top-up promotions with the user's status per offer. Present only
   * when at least one activity is live.
   */
  promotions?: TopupPromotionActivity[]
}

// ============================================================================
// Top-up promotions (充值活动)
// ============================================================================

/**
 * `discount`: pay `rate` × the regular price for the regular credit.
 * `bonus`: pay the regular price and get `bonus` more on top.
 */
export type TopupPromotionKind = 'discount' | 'bonus'

/**
 * Whether the signed-in user can still get an offer: `used` for a once-only
 * offer already applied to one of their top-ups, `not_new` for a new-users
 * offer when they have topped up before.
 */
export type TopupPromotionUserStatus = 'available' | 'used' | 'not_new'

/**
 * An offer of a promotion. Amounts are in the top-up amount unit, the same
 * unit as the preset amounts.
 */
export interface TopupPromotionOffer {
  id: string
  kind: TopupPromotionKind
  /** Applies to amounts >= min_amount */
  min_amount: number
  /** 0 = no upper bound */
  max_amount: number
  /** Pay rate of a discount, 0 < rate < 1 (0.8 = 20% off); 0 for a bonus */
  rate: number
  /** Extra amount of a bonus; 0 for a discount */
  bonus: number
  once_per_user: boolean
  new_users_only: boolean
  user_status?: TopupPromotionUserStatus
}

/** A promotion (活动) with its offers. Times are unix seconds, 0 = open. */
export interface TopupPromotionActivity {
  id: string
  name: string
  enabled: boolean
  starts_at: number
  ends_at: number
  offers: TopupPromotionOffer[]
}

/** The activity offer a quote applies (quote endpoints' `promotion`). */
export interface TopupPromotionQuote {
  activity_id: string
  activity_name: string
  offer_id: string
  kind: TopupPromotionKind
  rate: number
  bonus: number
  /** The bonus in quota units */
  bonus_quota: number
  once_per_user: boolean
  new_users_only: boolean
  /** Unix seconds; 0 = no end */
  ends_at: number
  /** The price without the offer, formatted like the quote's `data` */
  regular_money: string
}

/** What happened to the promotion of an order */
export type TopupPromotionStatus =
  | 'pending'
  | 'applied'
  | 'forfeited_used'
  | 'forfeited_not_new'
  | 'forfeited_late'

/**
 * Preset amount option with optional discount
 */
export interface PresetAmount {
  /** Preset amount value */
  value: number
  /** Optional discount rate (0-1) */
  discount?: number
}

/**
 * Redemption code request
 */
export interface RedemptionRequest {
  /** Redemption code key */
  key: string
}

/**
 * The quote the user confirmed. The server refuses the order when it has
 * changed since, e.g. because the page is open since before a price change.
 */
export interface ShownQuote {
  quoted_money?: number
  quoted_bonus_quota?: number
}

/**
 * Payment request parameters
 */
export interface PaymentRequest extends ShownQuote {
  /** Topup amount */
  amount: number
  /** Payment method identifier */
  payment_method: string
}

/**
 * Waffo payment request parameters
 */
export interface WaffoPaymentRequest extends ShownQuote {
  /** Topup amount */
  amount: number
  /** Optional server-side Waffo payment method index */
  pay_method_index?: number
}

/**
 * Waffo Pancake payment request parameters
 */
export interface WaffoPancakePaymentRequest extends ShownQuote {
  /** Topup amount */
  amount: number
}

/**
 * Amount calculation request
 */
export interface AmountRequest {
  /** Topup amount to calculate */
  amount: number
}

/**
 * Affiliate quota transfer request
 */
export interface AffiliateTransferRequest {
  /** Quota amount to transfer */
  quota: number
}

/**
 * User wallet data
 */
export interface UserWalletData {
  /** User ID */
  id: number
  /** Username */
  username: string
  /** Current quota balance */
  quota: number
  /** Total used quota */
  used_quota: number
  /** Total request count */
  request_count: number
  /** Affiliate quota (pending rewards) */
  aff_quota: number
  /** Total affiliate quota earned (historical) */
  aff_history_quota: number
  /** Number of successful affiliate invites */
  aff_count: number
  /** User group */
  group: string
}

/**
 * Topup record status
 */
export type TopupStatus = 'success' | 'pending' | 'expired'

/**
 * Topup billing record
 */
export interface TopupRecord {
  /** Record ID */
  id: number
  /** User ID */
  user_id: number
  /** Price units at checkout, including fractional purchases. */
  amount: number
  /** Exact credit on orders created with a quota snapshot. */
  credit_quota?: number
  /** Payment amount (actual money paid) */
  money: number
  /** Trade/order number */
  trade_no: string
  /** Payment method type */
  payment_method: string
  /** Creation timestamp */
  create_time: number
  /** Completion timestamp */
  complete_time?: number
  /** Payment status */
  status: TopupStatus
  /** The promotion snapshot of the order; absent when it had none */
  promotion_activity_id?: string
  promotion_offer_id?: string
  promotion_name?: string
  promotion_kind?: TopupPromotionKind
  /** Pay rate of a discount in basis points (8000 = 0.8) */
  promotion_rate_bp?: number
  /** Bonus in quota units */
  promotion_bonus_quota?: number
  promotion_status?: TopupPromotionStatus
}

/**
 * Billing history response
 */
export interface BillingHistoryResponse {
  items: TopupRecord[]
  total: number
}

/**
 * Complete order request (admin only)
 */
export interface CompleteOrderRequest {
  trade_no: string
}

// ============================================================================
// Expiring reward (bonus) types — GET /api/user/bonus
// ============================================================================

/** Where an expiring reward came from */
export type BonusGrantSource =
  | 'checkin_free'
  | 'checkin_paid'
  | 'invitee'
  | 'inviter'

/** An active expiring reward with an unspent remainder */
export interface BonusGrant {
  id: number
  source: BonusGrantSource
  amount: number
  /** Unspent part; only this is deducted when the reward expires */
  remaining: number
  /** Unix seconds */
  created_at: number
  /** Unix seconds of the current deadline under the current rule */
  expires_at: number
  expire_days: number
  /** The deadline moves forward with every use */
  expire_only_when_unused: boolean
}

/** Every active reward of a pool with a remainder, also the unlisted ones */
export interface BonusGrantTotals {
  count: number
  remaining: number
}

/** An invite whose invitee has not reached the recharge threshold yet */
interface BonusPendingInvite {
  id: number
  created_at: number
  inviter_quota: number
}

export interface SelfBonusSummary {
  recharged_quota: number
  checkin: {
    enabled: boolean
    paid_threshold_quota: number
    paid_multiplier: number
    is_paid_user: boolean
    free_expire_days: number
    paid_expire_days: number
    expire_only_when_unused: boolean
  }
  invite: {
    threshold_quota: number
    expire_days: number
    expire_only_when_unused: boolean
    /** The inviter's share of each recharge of an invited user; 0 = off */
    commission_percent: number
    /** 0 = no cap */
    commission_cap_quota: number
    commission_cap_scope: 'recharge' | 'invitee' | 'inviter'
    /** All commissions the user got so far */
    commission_earned_quota: number
    /**
     * Unix time; only invited users who signed up since then pay the
     * commission. 0 = all of them
     */
    commission_since: number
  }
  /**
   * Expiring rewards in the wallet balance in the order they are spent, at
   * most 100 of them
   */
  wallet_grants: BonusGrant[]
  wallet_totals: BonusGrantTotals
  /**
   * Expiring rewards in the invitation balance in the order they are
   * transferred, at most 100 of them
   */
  aff_grants: BonusGrant[]
  aff_totals: BonusGrantTotals
  /** The newest pending invites and their total count */
  pending_invites: { count: number; items: BonusPendingInvite[] }
  /** The user's own invitation-code bonus; null when they were not invited */
  own_invite_reward: {
    status: 'pending' | 'granted'
    invitee_quota: number
    threshold_quota: number
  } | null
}

export type SelfBonusResponse = ApiResponse<SelfBonusSummary>
