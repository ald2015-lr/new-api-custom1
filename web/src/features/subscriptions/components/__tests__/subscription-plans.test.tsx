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
import { fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { SubscriptionPlansCard } from '@/features/wallet/components/subscription-plans-card'
import type { TopupInfo } from '@/features/wallet/types'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import type { PlanRecord, UserSubscription } from '../../types'
import { AssignPlanDialog } from '../dialogs/assign-plan-dialog'
import { SubscriptionPurchaseDialog } from '../dialogs/subscription-purchase-dialog'
import {
  SubscriptionsProvider,
  useSubscriptions,
} from '../subscriptions-provider'

const plan: PlanRecord = {
  plan: {
    id: 3,
    title: 'Monthly',
    price_amount: 2,
    currency: 'USD',
    duration_unit: 'month',
    duration_value: 1,
    enabled: true,
    allow_balance_pay: true,
    total_amount: 500000,
  } as PlanRecord['plan'],
}

const later = Math.floor(Date.now() / 1000) + 3600

function subscription(changed: Partial<UserSubscription>) {
  return {
    subscription: {
      id: 1,
      user_id: 5,
      plan_id: 3,
      status: 'active',
      start_time: 1,
      end_time: later,
      amount_total: 500000,
      amount_used: 0,
      ...changed,
    },
  }
}

const success = (data: unknown) => ({ data: { success: true, data } })

const client = createAppQueryClient()

afterEach(() => client.clear())

describe('assigning a plan', () => {
  function OpenAssign() {
    const { setOpen, setCurrentRow } = useSubscriptions()
    return (
      <button
        type='button'
        onClick={() => {
          setCurrentRow(plan)
          setOpen('assign')
        }}
      >
        open
      </button>
    )
  }

  const previousUser = useAuthStore.getState().auth.user

  async function searchFor(text: string) {
    render(
      <QueryClientProvider client={client}>
        <SubscriptionsProvider>
          <OpenAssign />
          <AssignPlanDialog />
        </SubscriptionsProvider>
      </QueryClientProvider>
    )
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'open' }))
    await user.type(
      screen.getByRole('textbox', { name: 'Username, email or user ID' }),
      `${text}{enter}`
    )
    return user
  }

  async function openConfirmation() {
    const user = await searchFor(' reader ')
    await user.click(await screen.findByRole('button', { name: 'Assign' }))
    return screen.findByRole('alertdialog', {
      name: 'Assign Monthly to reader?',
    })
  }

  beforeEach(() => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/option/') return success([])
      if (url === '/api/subscription/admin/users/5/subscriptions') {
        return success([
          subscription({}),
          subscription({ id: 2, status: 'cancelled' }),
          subscription({ id: 3, end_time: 10 }),
          subscription({ id: 4, plan_id: 9 }),
        ])
      }
      if (url.startsWith('/api/user/search?keyword=reader&')) {
        return success({
          items: [{ id: 5, username: 'reader', group: 'default' }],
          total: 1,
        })
      }
      throw new Error(`Unexpected GET ${url}`)
    })
  })

  afterEach(() => {
    useAuthStore.getState().auth.setUser(previousUser)
  })

  it('gives the found user the plan once, after a confirmation that names what they have', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue(success(null))
    const toasted = vi.spyOn(toast, 'success')
    const dialog = await openConfirmation()

    expect(
      await within(dialog).findByText(
        'This user already has 1 active subscriptions of this plan.'
      )
    ).toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
    const confirm = within(dialog).getByRole('button', { name: 'Assign' })
    fireEvent.click(confirm)
    fireEvent.click(confirm)

    await vi.waitFor(() =>
      expect(toasted).toHaveBeenCalledWith(
        'Assigned Monthly to reader',
        expect.anything()
      )
    )
    expect(post.mock.calls).toEqual([
      ['/api/subscription/admin/users/5/subscriptions', { plan_id: 3 }],
    ])
    await vi.waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
  })

  it('finds the lowest IDs first for a number, says when more users match and offers no deleted one', async () => {
    const get = vi.spyOn(api, 'get').mockImplementation(async (url) =>
      url === '/api/option/'
        ? success([])
        : success({
            items: [
              { id: 12, username: 'old', group: 'default' },
              {
                id: 30,
                username: 'user12',
                group: 'default',
                DeletedAt: '2026-01-01T00:00:00Z',
              },
            ],
            total: 21,
          })
    )
    const user = await searchFor('12')

    expect(
      await screen.findByText(
        'Only the first 20 matching users are shown. Enter more of the name or the user ID.'
      )
    ).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Assign' })).toHaveLength(1)
    expect(screen.getByText('Deleted')).toBeInTheDocument()
    const searches = () =>
      get.mock.calls.filter(([url]) => url.startsWith('/api/user/search'))
    expect(searches()[0][0]).toMatch(/sort_by=id&sort_order=asc/)
    // The same text again reads again.
    await user.click(screen.getByRole('button', { name: 'Search' }))
    await vi.waitFor(() => expect(searches()).toHaveLength(2))
  })

  it('says why a plan could not be assigned and keeps the confirmation open', async () => {
    vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: false, message: 'refused' },
    })
    const toasted = vi.spyOn(toast, 'error')
    const dialog = await openConfirmation()
    const confirm = within(dialog).getByRole('button', { name: 'Assign' })
    await vi.waitFor(() => expect(confirm).toBeEnabled())
    fireEvent.click(confirm)

    await vi.waitFor(() => expect(toasted).toHaveBeenCalledWith('refused'))
    expect(dialog).toBeInTheDocument()
  })
})

describe('buying a plan', () => {
  function renderPurchase(allowBalancePay: boolean, online: boolean) {
    render(
      <QueryClientProvider client={client}>
        <SubscriptionPurchaseDialog
          open
          onOpenChange={vi.fn()}
          plan={{ plan: { ...plan.plan, allow_balance_pay: allowBalancePay } }}
          enableOnlineTopUp={online}
          epayMethods={online ? [{ name: 'Card', type: 'card' }] : []}
          userQuota={5000000}
        />
      </QueryClientProvider>
    )
  }
  const contact =
    'This plan cannot be bought online. Contact the administrator.'

  it('offers the balance when the plan allows it', () => {
    renderPurchase(true, false)
    expect(
      screen.getByRole('button', { name: 'Pay with Balance' })
    ).toBeEnabled()
    expect(screen.queryByText(contact)).toBeNull()
  })

  it('offers only the online payment when the balance is not accepted', () => {
    renderPurchase(false, true)
    expect(
      screen.queryByRole('button', { name: 'Pay with Balance' })
    ).toBeNull()
    expect(screen.getByRole('button', { name: 'Pay' })).toBeInTheDocument()
    expect(screen.queryByText(contact)).toBeNull()
  })

  it('sends the user to the administrator when nothing can pay for the plan', () => {
    renderPurchase(false, false)
    expect(screen.getByText(contact)).toBeInTheDocument()
  })

  it('offers only Epay methods in the Epay list of the wallet', async () => {
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/subscription/plans') return success([plan])
      if (url === '/api/subscription/self') {
        return success({ subscriptions: [], all_subscriptions: [] })
      }
      throw new Error(`Unexpected GET ${url}`)
    })
    render(
      <QueryClientProvider client={client}>
        <SubscriptionPlansCard
          topupInfo={
            {
              enable_online_topup: true,
              enable_waffo_pancake_topup: true,
              pay_methods: [
                { name: 'Alipay', type: 'alipay' },
                { name: 'Stripe', type: 'stripe' },
                { name: 'Waffo Pancake', type: 'waffo_pancake' },
                { name: 'Waffo (Global Payment)', type: 'waffo' },
                { name: 'WeChat', type: 'wxpay' },
              ],
            } as TopupInfo
          }
        />
      </QueryClientProvider>
    )
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: /Subscribe/ }))
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('combobox')
    )

    expect(
      (await screen.findAllByRole('option')).map((option) => option.textContent)
    ).toEqual(['Alipay', 'WeChat'])
  })
})

describe('a plan that is no longer for sale', () => {
  const stopped: PlanRecord = {
    plan: { ...plan.plan, id: 7, title: 'Trial', enabled: false },
  }
  const mine = subscription({ id: 9, plan_id: 7 })
  const ended = subscription({
    id: 9,
    plan_id: 7,
    status: 'expired',
    end_time: 1000,
  })

  function renderCard(answers: { plans: () => PlanRecord[]; self: unknown }) {
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/subscription/plans') return success(answers.plans())
      if (url === '/api/subscription/self') return success(answers.self)
      throw new Error(`Unexpected GET ${url}`)
    })
    return render(
      <QueryClientProvider client={client}>
        <SubscriptionPlansCard topupInfo={null} />
      </QueryClientProvider>
    )
  }

  it('stays visible to its subscriber, who cannot buy it again', async () => {
    renderCard({
      plans: () => [plan],
      self: {
        subscriptions: [mine],
        all_subscriptions: [mine],
        plans: [stopped],
      },
    })

    expect(await screen.findByText(/^Trial · Subscription #9$/)).toBeVisible()
    expect(screen.getByRole('heading', { name: 'Trial' })).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'No longer for sale' })
    ).toBeDisabled()
    // The plan on sale is still the only one to buy.
    expect(
      screen.getAllByRole('button', { name: 'Subscribe Now' })
    ).toHaveLength(1)
  })

  it('is offered no more once the subscription ended, but keeps its name there', async () => {
    renderCard({
      plans: () => [],
      self: { subscriptions: [], all_subscriptions: [ended], plans: [stopped] },
    })

    expect(await screen.findByText(/^Trial · Subscription #9$/)).toBeVisible()
    expect(screen.queryByRole('heading', { name: 'Trial' })).toBeNull()
    expect(screen.getByText('No plans available')).toBeVisible()
  })

  it('shows nothing to a user who never had it', async () => {
    const { container } = renderCard({
      plans: () => [],
      self: { subscriptions: [], all_subscriptions: [], plans: [] },
    })

    await vi.waitFor(() => expect(container).toBeEmptyDOMElement())
  })

  it('shows a plan on sale once when its subscriber looks at it', async () => {
    const current = subscription({ id: 9, plan_id: 3 })
    renderCard({
      plans: () => [plan],
      self: {
        subscriptions: [current],
        all_subscriptions: [current],
        plans: [plan],
      },
    })

    expect(
      await screen.findAllByRole('heading', { name: 'Monthly' })
    ).toHaveLength(1)
    expect(screen.getByRole('button', { name: 'Subscribe Now' })).toBeEnabled()
  })

  it('works with a server that does not send the plans of subscriptions', async () => {
    renderCard({
      plans: () => [plan],
      self: { subscriptions: [mine], all_subscriptions: [mine] },
    })

    expect(await screen.findByText(/^Subscription #9$/)).toBeVisible()
  })

  it.each([
    ['disabled', [plan], []],
    ['enabled again', [], [plan]],
  ])(
    'keeps its card for the subscriber when it was just %s and one answer fails',
    async (_, before, after) => {
      const current = subscription({ id: 9, plan_id: 3 })
      const first = { ...plan.plan, enabled: before.length > 0 }
      let refreshed = false
      vi.spyOn(api, 'get').mockImplementation(async (url) => {
        const failing =
          after.length > 0
            ? '/api/subscription/plans'
            : '/api/subscription/self'
        if (refreshed && url === failing) throw new Error('offline')
        if (url === '/api/subscription/plans') {
          return success(refreshed ? after : before)
        }
        return success({
          subscriptions: [current],
          all_subscriptions: [current],
          plans: [{ plan: refreshed ? plan.plan : first }],
        })
      })
      render(
        <QueryClientProvider client={client}>
          <SubscriptionPlansCard topupInfo={null} />
        </QueryClientProvider>
      )
      await screen.findByRole('heading', { name: 'Monthly' })

      refreshed = true
      const refresh = screen.getByRole('button', { name: 'Refresh' })
      await userEvent.setup().click(refresh)
      await vi.waitFor(() => expect(refresh).toBeEnabled())

      expect(screen.getByRole('heading', { name: 'Monthly' })).toBeVisible()
      expect(
        screen.getByRole('button', { name: 'No longer for sale' })
      ).toBeDisabled()
    }
  )

  it('goes away when the user refreshes after it was taken off sale', async () => {
    let onSale = [plan]
    renderCard({
      plans: () => onSale,
      self: { subscriptions: [], all_subscriptions: [ended], plans: [stopped] },
    })
    await screen.findByRole('heading', { name: 'Monthly' })

    onSale = []
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: 'Refresh' }))

    await vi.waitFor(() =>
      expect(screen.queryByRole('heading', { name: 'Monthly' })).toBeNull()
    )
  })
})
