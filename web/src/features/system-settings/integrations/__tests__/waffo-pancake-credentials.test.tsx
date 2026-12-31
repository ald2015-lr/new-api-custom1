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
import { act, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import {
  WaffoPancakeSettingsSection,
  type WaffoPancakeBinding,
  type WaffoPancakeSettingsValues,
} from '../waffo-pancake-settings-section'

const merchantID = 'MER_0000000000000000000001'
const privateKey =
  '-----BEGIN PRIVATE KEY-----\nMIISECRET+/=\n-----END PRIVATE KEY-----'

function Fixture(props: { savedMerchantID: string }) {
  const defaults: WaffoPancakeSettingsValues = {
    WaffoPancakeMerchantID: props.savedMerchantID,
    WaffoPancakePrivateKey: '',
    WaffoPancakeReturnURL: '',
  }
  const [values, setValues] = useState(defaults)
  const [binding, setBinding] = useState<WaffoPancakeBinding>({
    storeID: '',
    productID: '',
  })
  return (
    <WaffoPancakeSettingsSection
      defaultValues={defaults}
      values={values}
      onValueChange={(key, value) =>
        setValues((current) => ({ ...current, [key]: value }))
      }
      selectedBinding={binding}
      savedBinding={{ storeID: '', productID: '' }}
      onSelectedBindingChange={setBinding}
      pricingValues={{
        WaffoPancakeMinTopUp: 50,
        WaffoPancakeFeePassThrough: true,
        WaffoPancakeFeeRate: 0.039,
        WaffoPancakeFeeFixed: 3.6,
      }}
      onPricingValueChange={() => {}}
    />
  )
}

const adapter = api.defaults.adapter

type SentRequest = { method?: string; url: string; body: unknown }

let sent: SentRequest[] = []

beforeEach(() => {
  vi.useFakeTimers()
  sent = []
  // Below axios, so that the assertions see the URL as it goes out.
  api.defaults.adapter = async (config) => {
    sent.push({
      method: config.method,
      url: api.getUri(config),
      body: config.data ? JSON.parse(config.data) : undefined,
    })
    return {
      data: { message: 'success', data: { stores: [] } },
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
    }
  }
})

afterEach(() => {
  api.defaults.adapter = adapter
  vi.useRealTimers()
})

test('checking a pasted private key sends it in the request body, not in the URL', async () => {
  render(<Fixture savedMerchantID='' />)

  fireEvent.change(screen.getByPlaceholderText('MER_xxx'), {
    target: { value: merchantID },
  })
  fireEvent.change(
    screen.getByPlaceholderText('Leave blank to keep the existing key'),
    { target: { value: privateKey } }
  )
  await act(() => vi.advanceTimersByTimeAsync(1000))

  expect(sent).toEqual([
    {
      method: 'post',
      url: '/api/option/waffo-pancake/catalog',
      body: { merchant_id: merchantID, private_key: privateKey },
    },
  ])
})

test('opening the page with a saved merchant asks for the catalog of the saved credentials', async () => {
  render(<Fixture savedMerchantID={merchantID} />)
  await act(() => vi.advanceTimersByTimeAsync(1000))

  expect(sent).toEqual([
    {
      method: 'post',
      url: '/api/option/waffo-pancake/catalog',
      body: { merchant_id: '', private_key: '' },
    },
  ])
})
