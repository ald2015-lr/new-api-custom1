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

import type { TopupPromotionActivity } from '../../types'
import {
  getPresetPromotionProvider,
  parsePromotionQuote,
  parseTopupPromotions,
  promotionDiscountParams,
  selectTopupPromotion,
  type PromotionProvider,
} from '../promotion'

// The shared offer-selection vectors of the top-up promotions spec, copied
// verbatim; the server's selection runs the same table. bonus_quota is the
// server's conversion (USD display, QuotaPerUnit = 500000) and is not
// computed by the wallet.
const FIXTURE = `{
  "activities": [
    {"id": "a1", "name": "Double 12", "enabled": true, "starts_at": 1000, "ends_at": 2000, "offers": [
      {"id": "o1", "kind": "bonus", "min_amount": 10,  "max_amount": 0, "rate": 0, "bonus": 1,  "once_per_user": false, "new_users_only": false},
      {"id": "o2", "kind": "bonus", "min_amount": 50,  "max_amount": 0, "rate": 0, "bonus": 5,  "once_per_user": false, "new_users_only": false},
      {"id": "o3", "kind": "bonus", "min_amount": 100, "max_amount": 0, "rate": 0, "bonus": 12, "once_per_user": false, "new_users_only": false},
      {"id": "o4", "kind": "bonus", "min_amount": 500, "max_amount": 0, "rate": 0, "bonus": 75, "once_per_user": false, "new_users_only": false}]},
    {"id": "a2", "name": "First top-up", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
      {"id": "o5", "kind": "discount", "min_amount": 10, "max_amount": 0, "rate": 0.8, "bonus": 0, "once_per_user": false, "new_users_only": true}]},
    {"id": "a3", "name": "Tier 200 once", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
      {"id": "o6", "kind": "discount", "min_amount": 200, "max_amount": 200, "rate": 0.85, "bonus": 0, "once_per_user": true, "new_users_only": false}]},
    {"id": "a4", "name": "Closed", "enabled": false, "starts_at": 0, "ends_at": 0, "offers": [
      {"id": "o7", "kind": "bonus", "min_amount": 10, "max_amount": 0, "rate": 0, "bonus": 100, "once_per_user": false, "new_users_only": false}]},
    {"id": "a5", "name": "Later", "enabled": true, "starts_at": 5000, "ends_at": 0, "offers": [
      {"id": "o8", "kind": "bonus", "min_amount": 10, "max_amount": 0, "rate": 0, "bonus": 100, "once_per_user": false, "new_users_only": false}]},
    {"id": "a6", "name": "Tier 300 once", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
      {"id": "o9", "kind": "bonus", "min_amount": 300, "max_amount": 300, "rate": 0, "bonus": 30, "once_per_user": true, "new_users_only": false}]},
    {"id": "a7", "name": "Same value", "enabled": true, "starts_at": 1000, "ends_at": 2000, "offers": [
      {"id": "o10", "kind": "bonus", "min_amount": 500, "max_amount": 0, "rate": 0, "bonus": 75, "once_per_user": false, "new_users_only": false}]},
    {"id": "a8", "name": "Exact tie", "enabled": true, "starts_at": 0, "ends_at": 0, "offers": [
      {"id": "o11", "kind": "discount", "min_amount": 1000, "max_amount": 1000, "rate": 0.9251, "bonus": 0, "once_per_user": false, "new_users_only": false},
      {"id": "o12", "kind": "bonus", "min_amount": 1000, "max_amount": 1000, "rate": 0, "bonus": 74.9, "once_per_user": false, "new_users_only": false}]}
  ],
  "amount_discount": {"100": 0.88, "300": 0.9, "1000": 0.95}
}`

const VECTORS = `
| # | now | provider | user | used | amount | applied | pay_rate | bonus | bonus_quota | why |
|---|---|---|---|---|---|---|---|---|---|---|
| V1 | 1500 | epay | old | – | 9 | - | 1 | 0 | 0 | below every threshold |
| V2 | 1500 | epay | old | – | 10 | o1 | 1 | 1 | 500000 | o7 disabled, o8 not started, o5 not new |
| V3 | 1500 | epay | new | – | 10 | o5 | 0.8 | 0 | 0 | 2 > 1 |
| V4 | 1500 | epay | old | – | 60 | o2 | 1 | 5 | 2500000 | highest reached tier |
| V5 | 1500 | epay | new | – | 60 | o5 | 0.8 | 0 | 0 | 12 > 5 |
| V6 | 1500 | epay | old | – | 100 | o3 | 1 | 12 | 6000000 | tie 12 with permanent 0.88: activity offer first |
| V7 | 1500 | epay | old | – | 150 | o3 | 1 | 12 | 6000000 | threshold |
| V8 | 1500 | epay | old | – | 200 | o6 | 0.85 | 0 | 0 | 30 > 12 |
| V9 | 1500 | epay | old | o6 | 200 | o3 | 1 | 12 | 6000000 | once-only used |
| V10 | 1500 | epay | old | – | 201 | o3 | 1 | 12 | 6000000 | above o6 max |
| V11 | 1500 | epay | old | – | 300 | - | 0.9 | 0 | 0 | tie 30: permanent (unrestricted) beats o9 (restricted) |
| V12 | 1500 | stripe | old | – | 300 | o9 | 1 | 30 | 15000000 | no permanent candidate on Stripe |
| V13 | 1500 | epay | new | – | 300 | o5 | 0.8 | 0 | 0 | 60 |
| V14 | 1500 | epay | old | – | 1000 | o4 | 1 | 75 | 37500000 | tie 75 with o10: lower activity index |
| V15 | 2000 | epay | old | – | 1000 | o11 | 0.9251 | 0 | 0 | a1/a7 ended (end exclusive); exact tie 74.9 with o12: lower offer index |
| V16 | 2000 | stripe | old | – | 1000 | o12 | 1 | 74.9 | 37450000 | discount excluded on Stripe |
| V17 | 2000 | epay | old | – | 60 | - | 1 | 0 | 0 | nothing live applies |
| V18 | 999 | epay | old | – | 60 | - | 1 | 0 | 0 | a1 not started |
| V19 | 5000 | epay | old | – | 10 | o8 | 1 | 100 | 50000000 | a5 started (start inclusive) |
| V20 | 1500 | stripe | new | – | 60 | o2 | 1 | 5 | 2500000 | o5 is a discount |
| V21 | 2000 | stripe | old | o9 | 300 | - | 0.9 | 0 | 0 | legacy Stripe quote factor (display only, as today) |
| V22 | 2000 | epay | old | o9 | 300 | - | 0.9 | 0 | 0 | permanent discount only |
| V23 | 1500 | epay | new | – | 200 | o5 | 0.8 | 0 | 0 | 40 > 30 > 12 |
| V24 | any | any | any | – | 300 | - | 0.9 | 0 | 0 | activities = [] (nothing configured): today's behaviour, no DB query |
`

type Vector = {
  id: string
  now: string
  provider: string
  user: string
  used: string[]
  amount: number
  applied: string
  payRate: number
  bonus: number
}

function parseVectors(table: string): Vector[] {
  return table
    .trim()
    .split('\n')
    .slice(2)
    .map((line) => {
      const cells = line
        .split('|')
        .slice(1, -1)
        .map((cell) => cell.trim())
      return {
        id: cells[0],
        now: cells[1],
        provider: cells[2],
        user: cells[3],
        used: cells[4] === '–' ? [] : cells[4].split(','),
        amount: Number(cells[5]),
        applied: cells[6],
        payRate: Number(cells[7]),
        bonus: Number(cells[8]),
      }
    })
}

type Fixture = {
  activities: TopupPromotionActivity[]
  amount_discount: Record<string, number>
}

const fixture = JSON.parse(FIXTURE) as Fixture
const amountDiscount = Object.fromEntries(
  Object.entries(fixture.amount_discount).map(([amount, rate]) => [
    Number(amount),
    rate,
  ])
)

/** The activities as the top-up info sends them to this user. */
function activitiesFor(user: string, used: string[]) {
  return fixture.activities.map((activity) => ({
    ...activity,
    offers: activity.offers.map((offer) => {
      let userStatus: 'available' | 'used' | 'not_new' = 'available'
      if (used.includes(offer.id)) userStatus = 'used'
      else if (offer.new_users_only && user === 'old') userStatus = 'not_new'
      return { ...offer, user_status: userStatus }
    }),
  }))
}

function providerOf(name: string): PromotionProvider {
  return name === 'stripe' ? 'stripe' : 'other'
}

const vectors = parseVectors(VECTORS)

describe('top-up promotion selection vectors', () => {
  it('reads all 24 shared vectors', () => {
    expect(vectors.map((vector) => vector.id)).toEqual(
      Array.from({ length: 24 }, (_, index) => `V${index + 1}`)
    )
  })

  it.each(vectors.filter((vector) => vector.now !== 'any'))(
    '$id: $provider, $user user, amount $amount applies $applied',
    (vector) => {
      const result = selectTopupPromotion({
        activities: activitiesFor(vector.user, vector.used),
        amount: vector.amount,
        provider: providerOf(vector.provider),
        now: Number(vector.now),
        amountDiscount,
      })

      expect(result.applied?.offer.id ?? '-').toBe(vector.applied)
      expect(result.payRate).toBe(vector.payRate)
      expect(result.bonus).toBe(vector.bonus)
    }
  )

  // V24 holds for any time, provider and user: nothing is configured.
  const nothingConfigured = vectors
    .filter((vector) => vector.now === 'any')
    .flatMap((vector) =>
      (['other', 'stripe'] as const).flatMap((provider) =>
        [1500, 5000].map((now) => ({ ...vector, provider, now }))
      )
    )

  it.each(nothingConfigured)(
    '$id: with no activities, provider $provider at $now keeps the permanent discount rate',
    (vector) => {
      const result = selectTopupPromotion({
        activities: [],
        amount: vector.amount,
        provider: vector.provider,
        now: vector.now,
        amountDiscount,
      })

      expect(result).toEqual({
        applied: null,
        payRate: vector.payRate,
        bonus: vector.bonus,
      })
    }
  )
})

describe('top-up promotion selection edge cases', () => {
  it('ignores a permanent discount of 1 or more but keeps it as the pay rate, as today', () => {
    const result = selectTopupPromotion({
      activities: [],
      amount: 100,
      provider: 'other',
      now: 1500,
      amountDiscount: { 100: 1.2 },
    })

    expect(result).toEqual({ applied: null, payRate: 1.2, bonus: 0 })
  })

  it('pays the regular price when the permanent discount is not positive', () => {
    const result = selectTopupPromotion({
      activities: [],
      amount: 100,
      provider: 'other',
      now: 1500,
      amountDiscount: { 100: 0 },
    })

    expect(result.payRate).toBe(1)
  })
})

describe('preset provider', () => {
  const base = {
    enable_online_topup: false,
    enable_stripe_topup: true,
    pay_methods: [],
    min_topup: 1,
    stripe_min_topup: 1,
    amount_options: [],
    discount: {},
  }

  it('labels presets for Stripe when Stripe is the only amount-based method', () => {
    expect(getPresetPromotionProvider(base)).toBe('stripe')
  })

  it.each([
    ['epay', { enable_online_topup: true }],
    ['Waffo', { enable_waffo_topup: true }],
    ['Waffo Pancake', { enable_waffo_pancake_topup: true }],
  ])(
    'labels presets for other providers when %s is enabled too',
    (_name, extra) => {
      expect(getPresetPromotionProvider({ ...base, ...extra })).toBe('other')
    }
  )
})

describe('parsing promotions from the server', () => {
  it('keeps well-formed activities and offers and defaults the user status to available', () => {
    const parsed = parseTopupPromotions([
      {
        id: 'a',
        name: 'Spring',
        enabled: true,
        starts_at: 0,
        ends_at: 10,
        offers: [
          {
            id: 'x',
            kind: 'bonus',
            min_amount: 10,
            max_amount: 0,
            rate: 0,
            bonus: 1,
            once_per_user: true,
            new_users_only: false,
          },
          { id: 'y', kind: 'gift', min_amount: 10 },
        ],
      },
      { id: 'b', name: 'No offers', offers: [] },
      'junk',
    ])

    expect(parsed).toEqual([
      {
        id: 'a',
        name: 'Spring',
        enabled: true,
        starts_at: 0,
        ends_at: 10,
        offers: [
          {
            id: 'x',
            kind: 'bonus',
            min_amount: 10,
            max_amount: 0,
            rate: 0,
            bonus: 1,
            once_per_user: true,
            new_users_only: false,
            user_status: 'available',
          },
        ],
      },
    ])
  })

  it('reads a missing or malformed quote promotion as none', () => {
    expect(parsePromotionQuote(undefined)).toBeNull()
    expect(parsePromotionQuote({ kind: 'bonus' })).toBeNull()
  })
})

describe('discount label parameters', () => {
  it.each([
    [8000, 'en', '20', '8'],
    [8500, 'en', '15', '8.5'],
    [9251, 'en', '7.49', '9.251'],
    [9251, 'fr', '7,49', '9,251'],
  ])(
    'rate %s bp in %s is %s%% off and %s tenths',
    (bp, locale, percent, tenths) => {
      expect(promotionDiscountParams(bp, locale)).toEqual({ percent, tenths })
    }
  )
})
