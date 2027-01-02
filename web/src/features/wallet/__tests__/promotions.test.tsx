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
import { render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import { PaymentConfirmDialog } from '../components/dialogs/payment-confirm-dialog'
import { RechargeFormCard } from '../components/recharge-form-card'
import type {
  PresetAmount,
  TopupInfo,
  TopupPromotionActivity,
  TopupPromotionQuote,
} from '../types'

// Amounts are in the top-up amount unit; the display is USD with a price
// ratio of 1, so a preset of 200 pays 200 without an offer.

const DOUBLE_12: TopupPromotionActivity = {
  id: '3f2a9c1e7b6d4a10',
  name: 'Double 12',
  enabled: true,
  starts_at: 0,
  ends_at: 4102444000,
  offers: [
    {
      id: 'o1',
      kind: 'bonus',
      min_amount: 10,
      max_amount: 0,
      rate: 0,
      bonus: 1,
      once_per_user: false,
      new_users_only: false,
      user_status: 'available',
    },
    {
      id: 'o2',
      kind: 'bonus',
      min_amount: 50,
      max_amount: 0,
      rate: 0,
      bonus: 5,
      once_per_user: false,
      new_users_only: false,
      user_status: 'available',
    },
    {
      id: 'o3',
      kind: 'bonus',
      min_amount: 100,
      max_amount: 0,
      rate: 0,
      bonus: 12,
      once_per_user: false,
      new_users_only: false,
      user_status: 'available',
    },
  ],
}

function tierOnce(userStatus: 'available' | 'used'): TopupPromotionActivity {
  return {
    id: '0a1b2c3d4e5f6a7b',
    name: 'Tier 200 once',
    enabled: true,
    starts_at: 0,
    ends_at: 0,
    offers: [
      {
        id: 'o6',
        kind: 'discount',
        min_amount: 200,
        max_amount: 200,
        rate: 0.85,
        bonus: 0,
        once_per_user: true,
        new_users_only: false,
        user_status: userStatus,
      },
    ],
  }
}

const FIRST_TOP_UP: TopupPromotionActivity = {
  id: '1a2b3c4d5e6f7a8b',
  name: 'First top-up',
  enabled: true,
  starts_at: 0,
  ends_at: 0,
  offers: [
    {
      id: 'o5',
      kind: 'discount',
      min_amount: 10,
      max_amount: 0,
      rate: 0.8,
      bonus: 0,
      once_per_user: false,
      new_users_only: true,
      user_status: 'not_new',
    },
  ],
}

const AMOUNT_DISCOUNT = { 100: 0.88, 300: 0.9 }

function topupInfo(promotions?: TopupPromotionActivity[]): TopupInfo {
  return {
    enable_online_topup: true,
    enable_stripe_topup: false,
    pay_methods: [{ name: 'Alipay', type: 'alipay', min_topup: 0 }],
    min_topup: 1,
    stripe_min_topup: 1,
    amount_options: [10, 50, 100, 200, 300],
    discount: AMOUNT_DISCOUNT,
    enable_redemption: true,
    ...(promotions ? { promotions } : {}),
  }
}

const PRESETS: PresetAmount[] = [10, 50, 100, 200, 300].map((value) => ({
  value,
  discount: AMOUNT_DISCOUNT[value as keyof typeof AMOUNT_DISCOUNT] || 1,
}))

const BONUS_QUOTE: TopupPromotionQuote = {
  activity_id: DOUBLE_12.id,
  activity_name: 'Double 12',
  offer_id: 'o2',
  kind: 'bonus',
  rate: 0,
  bonus: 5,
  bonus_quota: 2500000,
  once_per_user: false,
  new_users_only: false,
  ends_at: DOUBLE_12.ends_at,
  regular_money: '60.00',
}

const DISCOUNT_QUOTE: TopupPromotionQuote = {
  activity_id: '0a1b2c3d4e5f6a7b',
  activity_name: 'Tier 200 once',
  offer_id: 'o6',
  kind: 'discount',
  rate: 0.85,
  bonus: 0,
  bonus_quota: 0,
  once_per_user: true,
  new_users_only: false,
  ends_at: 0,
  regular_money: '200.00',
}

function renderCard(props: {
  info: TopupInfo
  topupAmount?: number
  paymentAmount?: number
  paymentPromotion?: TopupPromotionQuote | null
  calculating?: boolean
}) {
  render(
    <RechargeFormCard
      topupInfo={props.info}
      presetAmounts={PRESETS}
      selectedPreset={null}
      onSelectPreset={vi.fn()}
      topupAmount={props.topupAmount ?? 10}
      onTopupAmountChange={vi.fn()}
      paymentAmount={props.paymentAmount ?? 10}
      paymentPromotion={props.paymentPromotion}
      calculating={props.calculating ?? false}
      onPaymentMethodSelect={vi.fn()}
      paymentLoading={null}
      redemptionCode=''
      onRedemptionCodeChange={vi.fn()}
      onRedeem={vi.fn()}
      redeeming={false}
    />
  )
}

/** The preset button whose amount reads `amount`. */
function presetButton(amount: string): HTMLElement {
  const button = screen.getByText(amount, { selector: 'div' }).closest('button')
  if (!button) throw new Error(`No preset button for ${amount}`)
  return button
}

describe('preset amounts during a promotion', () => {
  it('a preset shows the bonus of the highest tier it reaches', () => {
    renderCard({ info: topupInfo([DOUBLE_12, tierOnce('available')]) })

    expect(within(presetButton('10')).getByText('Promo +1')).toBeVisible()
    expect(within(presetButton('50')).getByText('Promo +5')).toBeVisible()
    expect(within(presetButton('50')).getByText('Pay 50')).toBeVisible()
  })

  it('a bonus worth as much as the permanent discount is shown instead of it', () => {
    renderCard({ info: topupInfo([DOUBLE_12]) })

    const button = presetButton('100')
    expect(within(button).getByText('Promo +12')).toBeVisible()
    expect(within(button).queryByText('12% OFF')).not.toBeInTheDocument()
    expect(within(button).getByText('Pay 100')).toBeVisible()
  })

  it('a once-only tier discount shows its percent, the discounted price and its restriction', () => {
    renderCard({ info: topupInfo([DOUBLE_12, tierOnce('available')]) })

    const button = presetButton('200')
    expect(within(button).getByText('Promo 15% off')).toBeVisible()
    expect(button).toHaveTextContent('Pay 170')
    expect(within(button).getByText('Once per user')).toBeVisible()
  })

  it('after the once-only offer was used the preset falls back to the next best offer', () => {
    renderCard({ info: topupInfo([DOUBLE_12, tierOnce('used')]) })

    expect(within(presetButton('200')).getByText('Promo +12')).toBeVisible()
  })

  it('a permanent discount worth more than every offer keeps today’s label', () => {
    renderCard({ info: topupInfo([DOUBLE_12]) })

    const button = presetButton('300')
    expect(within(button).getByText('10% OFF')).toBeVisible()
    expect(button).toHaveTextContent('Pay 270')
  })

  it('without promotions the presets show only the permanent discount', () => {
    renderCard({ info: topupInfo() })

    expect(within(presetButton('100')).getByText('12% OFF')).toBeVisible()
    expect(
      within(presetButton('50')).queryByText(/Promo/)
    ).not.toBeInTheDocument()
    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })
})

describe('promotion banner', () => {
  it('lists each live promotion with its end time and offers', () => {
    renderCard({ info: topupInfo([DOUBLE_12, tierOnce('used'), FIRST_TOP_UP]) })

    const banner = screen.getByRole('note', { name: 'Double 12' })
    expect(within(banner).getByText(/^Ends /)).toBeVisible()
    expect(within(banner).getByText(/^Ends /)).toHaveTextContent(
      /\d{2}:\d{2}:\d{2} UTC[+-]\d{2}:\d{2}$/
    )
    expect(within(banner).getByText('Top up 50 or more')).toBeVisible()
    expect(within(banner).getByText('Promo +5')).toBeVisible()

    const tier = screen.getByRole('note', { name: 'Tier 200 once' })
    expect(within(tier).getByText('Top up 200')).toBeVisible()
    expect(within(tier).getByText('Already used')).toBeVisible()

    const firstTopUp = screen.getByRole('note', { name: 'First top-up' })
    expect(within(firstTopUp).getByText('New users only')).toBeVisible()
    expect(within(firstTopUp).queryByText(/^Ends /)).not.toBeInTheDocument()
  })

  it('on a site where Stripe is the only top-up lists discounts too', () => {
    const forNewUser: TopupPromotionActivity = {
      ...FIRST_TOP_UP,
      offers: [{ ...FIRST_TOP_UP.offers[0], user_status: 'available' }],
    }
    renderCard({
      info: {
        ...topupInfo([DOUBLE_12, forNewUser]),
        enable_online_topup: false,
        enable_stripe_topup: true,
        pay_methods: [{ name: 'Stripe', type: 'stripe', min_topup: 0 }],
      },
    })

    const firstTopUp = screen.getByRole('note', { name: 'First top-up' })
    expect(within(firstTopUp).getByText('Promo 20% off')).toBeVisible()
    expect(within(presetButton('200')).getByText('Promo 20% off')).toBeVisible()
  })

  it('does not list a promotion that has been switched off', () => {
    renderCard({
      info: topupInfo([{ ...DOUBLE_12, enabled: false }, FIRST_TOP_UP]),
    })

    expect(
      screen.queryByRole('note', { name: 'Double 12' })
    ).not.toBeInTheDocument()
    expect(screen.getByRole('note', { name: 'First top-up' })).toBeVisible()
  })
})

describe('order summary with a promotion quote', () => {
  it('shows the offer, the credited amount and the bonus in it', () => {
    renderCard({
      info: topupInfo([DOUBLE_12]),
      topupAmount: 60,
      paymentAmount: 60,
      paymentPromotion: BONUS_QUOTE,
    })

    const details = screen.getByText('Credited').closest('dl')
    if (!details) throw new Error('No promotion details')
    expect(within(details).getByText('Double 12')).toBeVisible()
    expect(within(details).getByText('Promo +5')).toBeVisible()
    expect(within(details).getByText('$65')).toBeVisible()
    expect(within(details).getByText('$5')).toBeVisible()
  })

  it('keeps the summary in place, marked busy, while the next quote is asked for', () => {
    renderCard({
      info: topupInfo([DOUBLE_12]),
      topupAmount: 100,
      paymentAmount: 60,
      paymentPromotion: BONUS_QUOTE,
      calculating: true,
    })

    const details = screen.getByText('Credited').closest('dl')
    if (!details) throw new Error('No promotion details')
    expect(details).toHaveAttribute('aria-busy', 'true')
    expect(within(details).getByText('Includes bonus')).toBeInTheDocument()
    // No figures of the previous quote next to the new amount.
    expect(within(details).queryByText('$65')).not.toBeInTheDocument()
    expect(within(details).queryByText('$105')).not.toBeInTheDocument()
  })

  it('shows no summary when the quote applies no activity offer', () => {
    renderCard({ info: topupInfo([DOUBLE_12]), paymentPromotion: null })

    expect(screen.queryByText('Credited')).not.toBeInTheDocument()
  })
})

describe('payment confirmation with a promotion quote', () => {
  function renderDialog(props: {
    promotion: TopupPromotionQuote | null
    topupAmount: number
    paymentAmount: number
    discountRate?: number
    orderPriceMinutes?: number
  }) {
    render(
      <PaymentConfirmDialog
        open
        onOpenChange={vi.fn()}
        onConfirm={vi.fn()}
        topupAmount={props.topupAmount}
        paymentAmount={props.paymentAmount}
        paymentMethod={{ name: 'Alipay', type: 'alipay' }}
        calculating={false}
        processing={false}
        discountRate={props.discountRate}
        promotion={props.promotion}
        orderPriceMinutes={props.orderPriceMinutes}
      />
    )
    return screen.getByRole('alertdialog')
  }

  it('a bonus quote shows what is credited and hides the permanent discount of the amount', () => {
    const dialog = renderDialog({
      promotion: {
        ...BONUS_QUOTE,
        offer_id: 'o3',
        bonus: 12,
        regular_money: '100.00',
      },
      topupAmount: 100,
      paymentAmount: 100,
      discountRate: 0.88,
    })

    expect(within(dialog).queryByText('You save')).not.toBeInTheDocument()
    expect(within(dialog).getByText('Credited')).toBeVisible()
    expect(within(dialog).getByText('$112')).toBeVisible()
    expect(within(dialog).getByText('Includes bonus')).toBeVisible()
    expect(within(dialog).getByText('$12')).toBeVisible()
  })

  it('a discount quote shows the regular price and the saving from the quote', () => {
    const dialog = renderDialog({
      promotion: DISCOUNT_QUOTE,
      topupAmount: 200,
      paymentAmount: 170,
    })

    expect(within(dialog).getByText('200')).toHaveClass('line-through')
    expect(within(dialog).getByText('You save')).toBeVisible()
    expect(within(dialog).getByText('30')).toBeVisible()
    expect(within(dialog).getByText('Promo 15% off')).toBeVisible()
    expect(within(dialog).getByText('Once per user')).toBeVisible()
    expect(within(dialog).queryByText('Includes bonus')).not.toBeInTheDocument()
  })

  it('without a promotion the permanent discount is shown as today', () => {
    const dialog = renderDialog({
      promotion: null,
      topupAmount: 100,
      paymentAmount: 88,
      discountRate: 0.88,
    })

    expect(within(dialog).getByText('You save')).toBeVisible()
    expect(within(dialog).queryByText('Credited')).not.toBeInTheDocument()
  })

  it.each([
    [5, /^Pay within 5 minutes\./],
    [0, /^If the price goes up or an offer ends before you pay/],
  ])(
    'says before the payment that an order keeps its price for %i minutes',
    (orderPriceMinutes, notice) => {
      const dialog = renderDialog({
        promotion: null,
        topupAmount: 100,
        paymentAmount: 88,
        orderPriceMinutes,
      })

      expect(within(dialog).getByText(notice)).toBeVisible()
    }
  )

  it('promises nothing when the server does not say how long the price holds', () => {
    const dialog = renderDialog({
      promotion: null,
      topupAmount: 100,
      paymentAmount: 88,
    })

    expect(within(dialog).queryByText(/price at payment/)).toBeNull()
  })
})
