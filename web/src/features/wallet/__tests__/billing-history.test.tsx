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
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import { BillingHistoryDialog } from '../components/dialogs/billing-history-dialog'

// The admin kind and the capabilities vary independently: root can untick
// recharge permissions on a full admin, and the page follows the capabilities.
function viewer(
  adminRole: 'admin' | 'deputy',
  billing: { read: boolean; write: boolean }
): AuthUser {
  return {
    id: 5,
    username: 'operator',
    role: ROLE.ADMIN,
    admin_role: adminRole,
    permissions: { admin_permissions: { billing } },
  }
}

const deputy = viewer('deputy', { read: false, write: false })
const customAdmin = viewer('admin', { read: false, write: false })
const admin = viewer('admin', { read: true, write: true })

const PENDING_ORDER = {
  id: 1,
  user_id: 9,
  status: 'pending',
  amount: 10,
  money: 10,
  trade_no: 'order-pending',
  payment_method: 'stripe',
  create_time: 1,
}

function renderHistory(
  user: AuthUser,
  items: Array<Record<string, unknown>> = [PENDING_ORDER]
) {
  useAuthStore.getState().auth.setUser(user)
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { total: items.length, items },
    },
  })
  render(<BillingHistoryDialog open onOpenChange={vi.fn()} />)
  return get
}

/** The billing history dialog once the order `tradeNo` is listed. */
async function historyWith(tradeNo: string) {
  await screen.findByText(tradeNo)
  return screen.getByRole('dialog')
}

function requestedUrls(get: ReturnType<typeof renderHistory>) {
  return get.mock.calls.map(([url]) => url)
}

afterEach(() => {
  useAuthStore.getState().auth.reset()
})

it.each([
  ['a deputy admin', deputy],
  ['an admin whose recharge permissions root removed', customAdmin],
])(
  '%s lists only their own orders, without user IDs or Complete Order on a pending order',
  async (_kind, user) => {
    const get = renderHistory(user)

    await screen.findByText('order-pending')
    expect(requestedUrls(get)).toEqual([
      '/api/user/topup/self?p=1&page_size=10',
    ])
    expect(screen.getByText('Pending')).toBeVisible()
    expect(screen.queryByText(/User ID/)).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Complete Order' })
    ).not.toBeInTheDocument()
  }
)

it('an admin lists every order with user IDs and completes a pending order after confirming', async () => {
  const get = renderHistory(admin)
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })

  await screen.findByText('order-pending')
  expect(requestedUrls(get)).toEqual(['/api/user/topup?p=1&page_size=10'])
  expect(screen.getByText('User ID: 9')).toBeVisible()

  await userEvent.click(screen.getByRole('button', { name: 'Complete Order' }))
  await userEvent.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Confirm',
    })
  )

  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/user/topup/complete', {
      trade_no: 'order-pending',
    })
  )
})

it('an admin who may view but not complete orders sees every order without Complete Order', async () => {
  const get = renderHistory(viewer('admin', { read: true, write: false }))

  await screen.findByText('order-pending')
  expect(requestedUrls(get)).toEqual(['/api/user/topup?p=1&page_size=10'])
  expect(screen.getByText('User ID: 9')).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Complete Order' })
  ).not.toBeInTheDocument()
})

describe('orders with a top-up promotion', () => {
  it('a paid bonus order shows the promotion name, its bonus and Applied', async () => {
    renderHistory(deputy, [
      {
        ...PENDING_ORDER,
        status: 'success',
        amount: 50,
        money: 50,
        trade_no: 'order-bonus',
        promotion_name: 'Double 12',
        promotion_kind: 'bonus',
        promotion_bonus_quota: 2500000,
        promotion_status: 'applied',
      },
    ])

    const dialog = await historyWith('order-bonus')
    expect(within(dialog).getByText('Promotion')).toBeVisible()
    expect(within(dialog).getByText('Double 12')).toBeVisible()
    expect(within(dialog).getByText('Promo +$5')).toBeVisible()
    expect(within(dialog).getByText('Applied')).toBeVisible()
  })

  it('a discount order whose offer was already used shows the percent off and why it was not applied', async () => {
    renderHistory(deputy, [
      {
        ...PENDING_ORDER,
        status: 'success',
        trade_no: 'order-discount',
        promotion_name: 'Tier 200 once',
        promotion_kind: 'discount',
        promotion_rate_bp: 8500,
        promotion_status: 'forfeited_used',
      },
    ])

    const dialog = await historyWith('order-discount')
    expect(within(dialog).getByText('Promo 15% off')).toBeVisible()
    expect(within(dialog).getByText('Not applied: already used')).toBeVisible()
  })

  it('an expired order with an unchecked promotion shows no promotion status', async () => {
    renderHistory(deputy, [
      {
        ...PENDING_ORDER,
        status: 'expired',
        trade_no: 'order-expired',
        promotion_name: 'Double 12',
        promotion_kind: 'bonus',
        promotion_bonus_quota: 500000,
        promotion_status: 'pending',
      },
    ])

    const dialog = await historyWith('order-expired')
    expect(within(dialog).getByText('Double 12')).toBeVisible()
    expect(
      within(dialog).queryByText('Checked when paid')
    ).not.toBeInTheDocument()
  })

  it('an order without a promotion shows no promotion row', async () => {
    renderHistory(deputy)

    const dialog = await historyWith('order-pending')
    expect(within(dialog).queryByText('Promotion')).not.toBeInTheDocument()
  })
})
