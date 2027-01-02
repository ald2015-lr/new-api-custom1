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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState, type ComponentProps } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { PaymentSettingsSection } from '../payment-settings-section'

type PaymentProps = ComponentProps<typeof PaymentSettingsSection>
type PaymentValues = PaymentProps['defaultValues']

const defaults: PaymentValues = {
  PayAddress: 'https://pay.example.com',
  EpayId: '1001',
  EpayKey: '',
  EpaySignType: 'MD5',
  EpayMerchantPrivateKey: '',
  EpayPlatformPublicKey: '',
  EpayAutoCheck: true,
  Price: 7.3,
  MinTopUp: 1,
  CustomCallbackAddress: '',
  PayMethods: '[]',
  AmountOptions: '[]',
  AmountDiscount: '{}',
  OrderPriceMinutes: 5,
  StripeApiSecret: '',
  StripeWebhookSecret: '',
  StripePriceId: '',
  StripeUnitPrice: 8,
  StripeMinTopUp: 1,
  StripePromotionCodesEnabled: false,
  CreemApiKey: '',
  CreemWebhookSecret: '',
  CreemTestMode: false,
  CreemProducts: '[]',
  WaffoPancakeMinTopUp: 50,
  WaffoPancakeFeePassThrough: true,
  WaffoPancakeFeeRate: 0.039,
  WaffoPancakeFeeFixed: 3.6,
}

function PaymentFixture(props: { values: PaymentValues }) {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      <PaymentSettingsSection
        defaultValues={props.values}
        waffoDefaultValues={{
          WaffoEnabled: false,
          WaffoApiKey: '',
          WaffoPrivateKey: '',
          WaffoPublicCert: '',
          WaffoSandboxPublicCert: '',
          WaffoSandboxApiKey: '',
          WaffoSandboxPrivateKey: '',
          WaffoSandbox: false,
          WaffoMerchantId: '',
          WaffoCurrency: 'USD',
          WaffoUnitPrice: 1,
          WaffoMinTopUp: 1,
          WaffoNotifyUrl: '',
          WaffoReturnUrl: '',
          WaffoPayMethods: '[]',
        }}
        waffoPancakeDefaultValues={{
          WaffoPancakeMerchantID: '',
          WaffoPancakePrivateKey: '',
          WaffoPancakeReturnURL: '',
        }}
        complianceDefaults={{
          confirmed: true,
          termsVersion: 'v1',
          confirmedAt: 1,
          confirmedBy: 1,
        }}
      />
    </SettingsPageProvider>
  )
}

function openPage(values: Partial<PaymentValues> = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <PaymentFixture values={{ ...defaults, ...values }} />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

async function openEpayTab(values: Partial<PaymentValues> = {}) {
  const user = openPage(values)
  await user.click(screen.getByRole('tab', { name: 'Epay' }))
  return user
}

afterEach(() => vi.restoreAllMocks())

describe('Epay signature type', () => {
  it('shows only the MD5 secret by default and only the RSA keys after choosing RSA', async () => {
    const user = await openEpayTab()
    expect(
      screen.getByRole('combobox', { name: 'Signature type' })
    ).toHaveTextContent('MD5')
    expect(screen.getByLabelText('Epay secret key')).toHaveAttribute(
      'type',
      'password'
    )
    expect(
      screen.queryByRole('textbox', { name: 'Merchant private key' })
    ).not.toBeInTheDocument()

    await user.click(screen.getByRole('combobox', { name: 'Signature type' }))
    await user.click(screen.getByRole('option', { name: 'RSA' }))

    expect(screen.queryByLabelText('Epay secret key')).not.toBeInTheDocument()
    expect(
      screen.getByRole('textbox', { name: 'Merchant private key' })
    ).toBeVisible()
    expect(
      screen.getByRole('textbox', { name: 'Platform public key' })
    ).toBeVisible()
  })

  it('saves both RSA keys together with the signature type', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = await openEpayTab()
    await user.click(screen.getByRole('combobox', { name: 'Signature type' }))
    await user.click(screen.getByRole('option', { name: 'RSA' }))
    await user.type(
      screen.getByRole('textbox', { name: 'Merchant private key' }),
      ' merchant-private-key\n'
    )
    await user.type(
      screen.getByRole('textbox', { name: 'Platform public key' }),
      'platform-public-key'
    )

    await user.click(screen.getByRole('button', { name: 'Save all settings' }))

    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    expect(request).toHaveBeenCalledWith('/api/option/', {
      options: [
        {
          key: 'payment_setting.epay_merchant_private_key',
          value: 'merchant-private-key',
        },
        {
          key: 'payment_setting.epay_platform_public_key',
          value: 'platform-public-key',
        },
        { key: 'payment_setting.epay_sign_type', value: 'RSA' },
      ],
    })
  })

  it('keeps saved RSA keys when switching back to MD5 with blank key fields', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = await openEpayTab({
      EpaySignType: 'RSA',
      EpayPlatformPublicKey: 'saved-platform-public-key',
    })
    expect(
      screen.getByRole('textbox', { name: 'Merchant private key' })
    ).toHaveValue('')
    expect(
      screen.getByRole('textbox', { name: 'Platform public key' })
    ).toHaveValue('saved-platform-public-key')

    await user.click(screen.getByRole('combobox', { name: 'Signature type' }))
    await user.click(screen.getByRole('option', { name: 'MD5' }))
    await user.click(screen.getByRole('button', { name: 'Save all settings' }))

    await waitFor(() =>
      expect(request).toHaveBeenCalledWith('/api/option/', {
        key: 'payment_setting.epay_sign_type',
        value: 'MD5',
      })
    )
    expect(request).toHaveBeenCalledTimes(1)
  })
})

describe('Stripe webhook events', () => {
  it('names the event that plan renewals need beside those of the checkout', async () => {
    const user = await openEpayTab()

    await user.click(screen.getByRole('tab', { name: 'Stripe' }))

    expect(
      screen.getAllByRole('listitem').map((item) => item.textContent)
    ).toEqual([
      'Webhook URL: <ServerAddress>/api/stripe/webhook',
      'Required events: checkout.session.completed and checkout.session.expired',
      'Also required to credit plan renewals, which Stripe charges automatically: invoice.paid',
      'Configure at: Stripe Dashboard',
    ])
  })
})

describe('Top-up amounts', () => {
  const save = { name: 'Save all settings' }

  it('refuses a decimal amount with an error at the field and adds a whole one', async () => {
    const user = openPage({ AmountOptions: '[5,30]' })
    const amount = screen.getByRole('spinbutton', { name: 'Add new amount' })

    await user.type(amount, '9.9{Enter}')

    expect(amount).toHaveAttribute('aria-invalid', 'true')
    expect(amount).toHaveAccessibleDescription('Amount must be a whole number')
    expect(screen.getByRole('button', { name: 'Add' })).toBeDisabled()
    expect(
      screen.queryByRole('button', { name: 'Remove $9.9' })
    ).not.toBeInTheDocument()

    await user.clear(amount)
    await user.type(amount, '9')
    expect(amount).toHaveAttribute('aria-invalid', 'false')
    await user.click(screen.getByRole('button', { name: 'Add' }))
    expect(screen.getByRole('button', { name: 'Remove $9' })).toBeVisible()
  })

  it('saves the page although an older version stored a decimal amount', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = openPage({ AmountOptions: '[5,9.9,30]' })

    await user.type(
      screen.getByRole('spinbutton', { name: 'Add new amount' }),
      '50{Enter}'
    )
    await user.click(screen.getByRole('button', save))

    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    const sent = request.mock.calls[0][1] as { key: string; value: string }
    expect(sent.key).toBe('payment_setting.amount_options')
    expect(JSON.parse(sent.value)).toEqual([5, 9.9, 30, 50])
  })

  it('refuses a decimal amount that was added in the JSON editor', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = openPage({ AmountOptions: '[5,9.9,30]' })
    const [, amountsEditor] = screen.getAllByRole('button', {
      name: 'JSON Editor',
    })
    await user.click(amountsEditor)

    fireEvent.input(screen.getByPlaceholderText('[10, 20, 50, 100]'), {
      target: { value: '[5,9.9,30,0.5]' },
    })
    await user.click(screen.getByRole('button', save))

    expect(
      await screen.findByText('Amount must be a whole number')
    ).toBeVisible()
    expect(request).not.toHaveBeenCalled()
  })
})

describe('automatic check of unpaid orders', () => {
  it('is saved as off when the administrator turns it off', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = await openEpayTab()
    const toggle = screen.getByRole('switch', {
      name: 'Check unpaid orders automatically',
    })
    expect(toggle).toBeChecked()

    await user.click(toggle)
    await user.click(screen.getByRole('button', { name: 'Save all settings' }))

    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    const saved = request.mock.calls[0]?.[1] as { key: string; value: unknown }
    expect([saved.key, String(saved.value)]).toEqual([
      'payment_setting.epay_auto_check',
      'false',
    ])
  })
})

describe('how long an unpaid order keeps its price', () => {
  it('saves 0, which applies a new price to every unpaid order', async () => {
    const request = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = openPage()
    const field = screen.getByRole('spinbutton', {
      name: 'Minutes an unpaid order keeps its price',
    })
    expect(field).toHaveValue(5)

    await user.clear(field)
    await user.type(field, '0')
    await user.click(screen.getByRole('button', { name: 'Save all settings' }))

    await waitFor(() => expect(request).toHaveBeenCalledTimes(1))
    const saved = request.mock.calls[0]?.[1] as { key: string; value: unknown }
    expect([saved.key, String(saved.value)]).toEqual([
      'payment_setting.order_price_minutes',
      '0',
    ])
  })
})
