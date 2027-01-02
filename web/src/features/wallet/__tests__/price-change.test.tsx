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
import { QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'

import { Wallet } from '..'

/** The price of an amount unit on the server. */
let price = 0.88

const success = (data: unknown) => ({ data: { success: true, data } })

/** The wallet of a server whose price can change while the page is open. */
function openWallet() {
  const orders: unknown[] = []
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    switch (url) {
      case '/api/user/topup/info':
        return success({
          enable_online_topup: true,
          enable_stripe_topup: false,
          pay_methods: [{ name: 'Alipay', type: 'alipay' }],
          min_topup: 1,
          stripe_min_topup: 1,
          amount_options: [100],
          discount: {},
          price,
          order_price_minutes: 5,
        })
      case '/api/user/self':
        return success({ id: 1, username: 'a', quota: 0, used_quota: 0 })
      case '/api/user/bonus':
        return { data: { success: false, message: 'not part of this test' } }
      case '/api/subscription/self':
        return success({ subscriptions: [], all_subscriptions: [] })
      // The status a page reads once, with the price of then.
      case '/api/status':
        return success({ price: 0.88, quota_display_type: 'USD' })
      default:
        return success([])
    }
  })
  vi.spyOn(api, 'post').mockImplementation(async (url, body) => {
    const request = body as { amount: number; quoted_money?: number }
    const money = request.amount * price
    if (url === '/api/user/amount') {
      return { data: { message: 'success', data: money.toFixed(2) } }
    }
    if (url !== '/api/user/pay') throw new Error(`Unexpected POST ${url}`)
    orders.push(body)
    const key =
      'The price or the offer has changed. Check the new amount and confirm again.'
    return request.quoted_money === money
      ? { data: { message: 'error', data: 'accepted by the test' } }
      : { data: { message: 'error', data: key, message_key: key } }
  })
  const client = createAppQueryClient()
  render(
    <QueryClientProvider client={client}>
      <Wallet />
    </QueryClientProvider>
  )
  return orders
}

afterEach(() => {
  price = 0.88
  vi.restoreAllMocks()
})

describe('a price change while the wallet is open', () => {
  it('shows the new amount to confirm instead of placing the order', async () => {
    const orders = openWallet()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: /^100/ }))
    await user.click(screen.getByRole('button', { name: /Alipay/ }))
    const dialog = await screen.findByRole('alertdialog')
    expect(within(dialog).getByText('88')).toBeVisible()

    price = 1
    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm Payment' })
    )

    expect(await within(dialog).findByText('100')).toBeVisible()
    expect(orders).toEqual([
      {
        amount: 100,
        payment_method: 'alipay',
        quoted_money: 88,
        quoted_bonus_quota: 0,
      },
    ])
    await waitFor(() =>
      expect(
        within(dialog).getByRole('button', { name: 'Confirm Payment' })
      ).toBeEnabled()
    )

    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm Payment' })
    )
    await waitFor(() => expect(orders).toHaveLength(2))
    expect(orders[1]).toMatchObject({ quoted_money: 100 })
  })

  it('opens the confirmation when a method is clicked right after coming back', async () => {
    openWallet()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: /^100/ }))
    // The info of the refresh arrives only after the click.
    const answer = vi.mocked(api.get).getMockImplementation()
    let arrive: () => void = () => undefined
    const arrived = new Promise<void>((resolve) => {
      arrive = resolve
    })
    vi.mocked(api.get).mockImplementation(async (url, config) => {
      if (url === '/api/user/topup/info') await arrived
      return answer?.(url, config)
    })
    const quote = vi.mocked(api.post).getMockImplementation()
    vi.mocked(api.post).mockImplementation(async (url, body, config) => {
      arrive()
      await Promise.resolve()
      return quote?.(url, body, config)
    })

    act(() => {
      window.dispatchEvent(new Event('focus'))
    })
    await user.click(screen.getByRole('button', { name: /Alipay/ }))

    expect(await screen.findByRole('alertdialog')).toBeVisible()
  })

  it('keeps the confirmation open when a refresh asks for the new amount first', async () => {
    openWallet()
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: /^100/ }))
    await user.click(screen.getByRole('button', { name: /Alipay/ }))
    const dialog = await screen.findByRole('alertdialog')

    // The quote after the refusal is still on its way when the page is focused.
    price = 1
    const answer = vi.mocked(api.post).getMockImplementation()
    let focused = false
    vi.mocked(api.post).mockImplementation(async (url, body, config) => {
      if (url === '/api/user/amount' && !focused) {
        focused = true
        window.dispatchEvent(new Event('focus'))
        await new Promise((resolve) => setTimeout(resolve, 100))
      }
      return answer?.(url, body, config)
    })
    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm Payment' })
    )

    expect(await within(dialog).findByText('100')).toBeVisible()
    await new Promise((resolve) => setTimeout(resolve, 200))
    expect(screen.getByRole('alertdialog')).toBeVisible()
  })

  it('shows the new price of the amounts when the user comes back to the page', async () => {
    openWallet()
    const preset = await screen.findByRole('button', { name: /^100/ })
    expect(preset).toHaveTextContent('88')

    price = 1
    act(() => {
      window.dispatchEvent(new Event('focus'))
    })

    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: /^100/ })
      ).not.toHaveTextContent('88')
    )
  })
})
