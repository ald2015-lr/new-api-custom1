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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, it } from 'vitest'

import { USD_PRICING_CURRENCY, type PricingCurrency } from '../currency'
import { PricingAmountInput } from '../pricing-amount-input'

function Field(props: { currency: PricingCurrency }) {
  const [usd, setUsd] = useState('')
  return (
    <>
      <PricingAmountInput
        aria-label='Price'
        value={usd}
        currency={props.currency}
        onChange={setUsd}
      />
      <output>{usd}</output>
    </>
  )
}

it.each([
  ['3.3', USD_PRICING_CURRENCY, '3.3'],
  ['0', USD_PRICING_CURRENCY, '0'],
  ['0.0000000000001', USD_PRICING_CURRENCY, '1e-13'],
  ['4', { label: 'CNY', symbol: '¥', exchangeRate: 7.3 }, '0.547945205479452'],
  [
    '0.0000001',
    { label: 'CNY', symbol: '¥', exchangeRate: 7.3 },
    '1.36986301369863e-8',
  ],
])(
  'passes %s on in USD without losing digits or turning it into 0',
  async (typed, currency, usd) => {
    const user = userEvent.setup()
    render(<Field currency={currency} />)

    await user.type(screen.getByLabelText('Price'), typed)

    expect(screen.getByRole('status')).toHaveTextContent(usd)
    expect(screen.getByLabelText('Price')).toHaveValue(typed)
  }
)
