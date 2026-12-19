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
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ROLE } from '@/lib/roles'
import { Route as SectionRoute } from '@/routes/_authenticated/model-audit/$section'
import { useAuthStore } from '@/stores/auth-store'

import { QuickCheckCostDialog } from '../components/quick-check-cost-dialog'
import { QuickCheckDetailDialog } from '../components/quick-check-detail-dialog'
import { QuickChecksSection } from '../components/quick-checks-section'
import {
  QUICK_CHECK_POLL_MS,
  quickChecksLatestInterval,
} from '../hooks/use-model-audit'
import type {
  QuickCheckEstimate,
  QuickCheckEstimateItem,
  QuickCheckLatest,
  QuickCheckView,
} from '../types'
import {
  ADMIN,
  auditTarget,
  mockApi,
  ok,
  refused,
  renderWithClient,
} from './fixtures'

// These tests drive the change actions, which follow the viewer's write
// permission; root holds every permission.
beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
})

afterEach(() => {
  useAuthStore.setState(useAuthStore.getInitialState(), true)
})

const ESTIMATE_CHANGED = 'The estimate changed to {{amount}} USD; confirm again'

function item(
  overrides: Partial<QuickCheckEstimateItem> = {}
): QuickCheckEstimateItem {
  return {
    target_id: 5,
    public_name: '[按次]gemini-3.8-flash',
    claimed_family: 'google',
    claimed_model: 'gemini-3.8-flash',
    channels: 1,
    requests_max: 12,
    price_basis: 'per_call',
    per_call_usd: 0.05,
    input_per_m: 0,
    output_per_m: 0,
    estimate_usd: 0.6,
    estimate_known: true,
    skip: '',
    ...overrides,
  }
}

function estimate(
  overrides: Partial<QuickCheckEstimate> = {}
): QuickCheckEstimate {
  return {
    items: [
      item(),
      item({
        target_id: 9,
        public_name: 'gemini-3.8-flash',
        price_basis: 'tokens',
        per_call_usd: 0,
        input_per_m: 0.6,
        output_per_m: 5,
        estimate_usd: 0.6,
      }),
    ],
    total_requests_max: 24,
    total_usd: 1.2,
    unknown_price_names: 0,
    budget: {
      unit: 'usd',
      cap_usd: 5,
      cap_tokens: 300000,
      spent_today_usd: 0.2,
      reserved_today_usd: 0,
    },
    fits_today: true,
    audit_account: { group: 'default', balance_usd: 3.2, covers: true },
    ...overrides,
  }
}

function serve(
  answer: () => unknown,
  start: () => unknown = () => ok({ check_ids: [31, 32], skipped: [] })
) {
  return mockApi({
    post: {
      [`${ADMIN}/quick-checks/estimate`]: answer,
      [`${ADMIN}/quick-checks`]: start,
    },
    put: { '/api/option/': () => ok(null) },
  })
}

function renderCost() {
  const onOpenChange = vi.fn()
  renderWithClient(
    <QuickCheckCostDialog
      request={{
        target_ids: [5, 9],
        path: 'site',
        check_set: 'lite',
        daily: false,
      }}
      onOpenChange={onOpenChange}
    />
  )
  return onOpenChange
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('quick-check cost', () => {
  it('shows per-call and token prices with the total before queueing the checks', async () => {
    const api = serve(() => ok(estimate()))
    const onOpenChange = renderCost()

    expect(await screen.findByText('$0.05 per request')).toBeVisible()
    expect(screen.getByText('Priced by tokens')).toBeVisible()
    expect(screen.getByText('Estimated total: $1.20')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/quick-checks`, {
        target_ids: [5, 9],
        path: 'site',
        check_set: 'lite',
        confirm_usd: 1.2,
        confirm_unknown_price: false,
      })
    )
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })

  it('opens wider than a plain confirmation so the price column fits', async () => {
    serve(() => ok(estimate()))
    renderCost()

    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveClass('data-[size=default]:sm:max-w-3xl')
  })

  it("blocks the confirmation when today's budget is short and offers to raise the daily cap, saying it stays raised", async () => {
    const api = serve(() =>
      ok(estimate({ fits_today: false, raise_cap_to_usd: 2 }))
    )
    renderCost()

    expect(await screen.findByText('Not enough budget today')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled()
    expect(
      screen.getByText(
        'The cap stays raised on the following days too, daily checks included, until you lower it under Budgets.'
      )
    ).toBeVisible()
    await userEvent.click(
      screen.getByRole('button', {
        name: 'Raise the daily quick-check cap to $2.00',
      })
    )

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/api/option/', {
        key: 'fingerprint_setting.quick_check_daily_usd_budget',
        value: '2',
      })
    )
  })

  it('needs an explicit acknowledgement for names whose cost cannot be estimated', async () => {
    const api = serve(() =>
      ok(
        estimate({
          unknown_price_names: 1,
          items: [
            item({
              price_basis: 'unknown',
              estimate_known: false,
              estimate_usd: 0,
            }),
          ],
          total_usd: 0,
        })
      )
    )
    renderCost()

    const confirm = await screen.findByRole('button', { name: 'Continue' })
    await screen.findByText('Cost cannot be estimated')
    expect(confirm).toBeDisabled()
    await userEvent.click(
      screen.getByRole('checkbox', {
        name: '1 names have no price estimate; I accept they may cost more (limited by the daily token cap)',
      })
    )
    await userEvent.click(confirm)

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-checks`,
        expect.objectContaining({ confirm_unknown_price: true })
      )
    )
  })

  it('shows a changed estimate and asks again instead of starting', async () => {
    let estimates = 0
    serve(
      () => ok(estimates++ === 0 ? estimate() : estimate({ total_usd: 1.5 })),
      () =>
        refused(
          ESTIMATE_CHANGED,
          { amount: '1.50' },
          estimate({ total_usd: 1.5 })
        )
    )
    const onOpenChange = renderCost()

    await userEvent.click(
      await screen.findByRole('button', { name: 'Continue' })
    )

    expect(await screen.findByText('Estimated total: $1.50')).toBeVisible()
    expect(onOpenChange).not.toHaveBeenCalled()
  })

  it("shows the server's estimate when a start is refused for today's budget", async () => {
    serve(
      () => ok(estimate()),
      () =>
        refused(
          'Not enough quick-check budget today: {{left}} USD left, {{needed}} USD needed',
          { left: '0.10', needed: '1.20' },
          estimate({ fits_today: false, raise_cap_to_usd: 2 })
        )
    )
    const onOpenChange = renderCost()

    await screen.findByText('Estimated total: $1.20')
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))

    expect(await screen.findByText('Not enough budget today')).toBeVisible()
    expect(
      screen.getByRole('button', {
        name: 'Raise the daily quick-check cap to $2.00',
      })
    ).toBeVisible()
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled()
    expect(onOpenChange).not.toHaveBeenCalled()
  })

  it('checks more than 50 selected names in turns: after the first 50 are queued, the next ones are estimated and confirmed', async () => {
    const ids = Array.from({ length: 60 }, (_, index) => index + 1)
    const api = serve(() => ok(estimate()))
    const onOpenChange = vi.fn()
    const onStarted = vi.fn()
    renderWithClient(
      <QuickCheckCostDialog
        request={{
          target_ids: ids,
          path: 'site',
          check_set: 'lite',
          daily: false,
        }}
        onOpenChange={onOpenChange}
        onStarted={onStarted}
      />
    )

    expect(
      screen.getByText(
        'One check takes at most 50 names: names 1 to 50 of 60 are estimated here. Once you confirm them, the next ones are estimated here.'
      )
    ).toBeVisible()
    await screen.findByText('Estimated total: $1.20')
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))
    await waitFor(() =>
      expect(onStarted).toHaveBeenCalledWith(ids.slice(0, 50))
    )
    expect(api.post).toHaveBeenCalledWith(
      `${ADMIN}/quick-checks`,
      expect.objectContaining({ target_ids: ids.slice(0, 50) })
    )

    expect(
      await screen.findByText(
        'One check takes at most 50 names: names 51 to 60 of 60 are estimated here. Once you confirm them, the next ones are estimated here.'
      )
    ).toBeVisible()
    expect(onOpenChange).not.toHaveBeenCalled()
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-checks/estimate`,
        expect.objectContaining({ target_ids: ids.slice(50) })
      )
    )
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Continue' })).toBeEnabled()
    )
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))

    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
    expect(onStarted).toHaveBeenLastCalledWith(ids.slice(50))
    expect(api.post).toHaveBeenCalledWith(
      `${ADMIN}/quick-checks`,
      expect.objectContaining({ target_ids: ids.slice(50) })
    )
  })

  it('warns when the audit account cannot pay for the checks', async () => {
    serve(() =>
      ok(
        estimate({
          audit_account: { group: 'default', balance_usd: 0.5, covers: false },
        })
      )
    )
    renderCost()

    expect(
      await screen.findByText("The audit account's balance does not cover this")
    ).toBeVisible()
  })
})

function view(overrides: Partial<QuickCheckView> = {}): QuickCheckView {
  return {
    id: 31,
    path: 'channel',
    channel_id: 7,
    channel_name: 'kiro-a',
    status: 'succeeded',
    verdict: 'no_reading',
    detected_family: 'google',
    detected_model: 'gemini_3x',
    strength: 'none',
    finished_at: 1765400000,
    target_id: 5,
    public_name: '[按次]gemini-3.8-flash',
    audit_group: 'default',
    check_set: 'lite',
    trigger_kind: 'manual',
    claimed_family: 'google',
    claimed_model: 'gemini-3.8-flash',
    decisive: [],
    abstain: ['usage_counted_locally', 'inflated'],
    requests_planned: 12,
    requests_sent: 12,
    tokens_used: 52310,
    cost_usd: 0.6,
    estimate_usd: 0.6,
    price_basis: 'per_call',
    error: null,
    created_at: 1765399900,
    started_at: 1765399910,
    signals: {
      engine: 'llmprobe-engine c9af112 identity-signals v0.12 (Go port)',
      tokenizer: { ref_tokens: 4321, d: { cap_letter_count: -22 } },
    },
    ...overrides,
  }
}

describe('quick-check detail', () => {
  it('lists the claim, the reading and why no stronger reading was possible', async () => {
    mockApi({ get: { [`${ADMIN}/quick-checks/31`]: () => ok(view()) } })
    renderWithClient(
      <QuickCheckDetailDialog checkId={31} onOpenChange={vi.fn()} />
    )

    const dialog = await screen.findByRole('dialog')
    expect(
      await within(dialog).findByText('The name says gemini-3.8-flash')
    ).toBeVisible()
    expect(
      within(dialog).getByText(
        'Token counts seem counted by the relay itself, not the model; check each channel; The relay adds a long hidden prompt'
      )
    ).toBeVisible()
    expect(
      within(dialog).getByText(
        'Detected: Gemini 3.x (3.5–3.8 Flash, Flash-Lite and 3.1 Pro cannot be told apart)'
      )
    ).toBeVisible()
  })
})

describe('stopping a running quick check', () => {
  it('asks before stopping, and only then cancels the check', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/quick-checks/31`]: () =>
          ok(view({ status: 'running', finished_at: 0 })),
      },
      post: { [`${ADMIN}/quick-checks/31/cancel`]: () => ok(null) },
    })
    renderWithClient(
      <QuickCheckDetailDialog checkId={31} onOpenChange={vi.fn()} />
    )

    await userEvent.click(
      await screen.findByRole('button', { name: 'Stop this check' })
    )
    const confirm = await screen.findByRole('alertdialog')
    expect(
      within(confirm).getByText(
        'Stop this quick check? The requests it already sent are still charged.'
      )
    ).toBeVisible()
    expect(api.post).not.toHaveBeenCalled()
    await userEvent.click(
      within(confirm).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-checks/31/cancel`,
        {}
      )
    )
  })
})

describe('quick-check detail of a consistent reading', () => {
  it('says that no problem found is not proof', async () => {
    mockApi({
      get: {
        [`${ADMIN}/quick-checks/31`]: () =>
          ok(view({ verdict: 'consistent', abstain: [] })),
      },
    })
    renderWithClient(
      <QuickCheckDetailDialog checkId={31} onOpenChange={vi.fn()} />
    )

    expect(
      await screen.findByText(
        '"No problem found" is not proof: the test questions are public, so a relay that recognises them can answer them honestly and still serve another model otherwise.'
      )
    ).toBeVisible()
  })

  it('does not add the note to other readings', async () => {
    mockApi({ get: { [`${ADMIN}/quick-checks/31`]: () => ok(view()) } })
    renderWithClient(
      <QuickCheckDetailDialog checkId={31} onOpenChange={vi.fn()} />
    )

    await screen.findByText('The name says gemini-3.8-flash')
    expect(screen.queryByText(/is not proof/)).not.toBeInTheDocument()
  })
})

function latest(active: QuickCheckLatest['active']): QuickCheckLatest[] {
  return [
    {
      target_id: 5,
      public_name: '[按次]gemini-3.8-flash',
      site: null,
      channels: [],
      active,
    },
  ]
}

describe('quick-check polling', () => {
  it('polls every 10 seconds while a check is pending or running', () => {
    expect(
      quickChecksLatestInterval({
        state: {
          status: 'success',
          data: latest([
            { id: 31, path: 'site', channel_id: 0, status: 'running' },
          ]),
        },
      })
    ).toBe(QUICK_CHECK_POLL_MS)
    expect(QUICK_CHECK_POLL_MS).toBe(10_000)
  })

  it('polls while a check root queued by hand waits', () => {
    expect(
      quickChecksLatestInterval({
        state: {
          status: 'success',
          data: latest([
            {
              id: 31,
              path: 'site',
              channel_id: 0,
              status: 'pending',
              trigger_kind: 'manual',
            },
          ]),
        },
      })
    ).toBe(QUICK_CHECK_POLL_MS)
  })

  it('does not poll for the scheduled checks the daily plan queued', () => {
    expect(
      quickChecksLatestInterval({
        state: {
          status: 'success',
          data: latest([
            {
              id: 31,
              path: 'site',
              channel_id: 0,
              status: 'pending',
              trigger_kind: 'daily',
            },
            {
              id: 32,
              path: 'site',
              channel_id: 0,
              status: 'pending',
              trigger_kind: 'confirm',
            },
          ]),
        },
      })
    ).toBe(false)
  })

  it('stops polling once no check is pending or running, or after a failed read', () => {
    expect(
      quickChecksLatestInterval({
        state: { status: 'success', data: latest([]) },
      })
    ).toBe(false)
    expect(
      quickChecksLatestInterval({
        state: {
          status: 'error',
          data: latest([
            { id: 31, path: 'site', channel_id: 0, status: 'running' },
          ]),
        },
      })
    ).toBe(false)
  })
})

/** The quick-check tab under the real section route's id and search schema. */
function renderSection() {
  const root = createRootRoute()
  const layout = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const section = createRoute({
    getParentRoute: () => layout,
    path: 'model-audit/$section',
    validateSearch: SectionRoute.options.validateSearch,
    component: QuickChecksSection,
  })
  const router = createRouter({
    routeTree: root.addChildren([layout.addChildren([section])]),
    history: createMemoryHistory({
      initialEntries: ['/model-audit/quick-checks'],
    }),
  })
  return renderWithClient(<RouterProvider router={router as never} />)
}

describe('quick-check tab', () => {
  it('does not estimate the daily cost on a visit', async () => {
    const api = serveSection()
    renderSection()
    await screen.findByText('[线路]x-model')

    expect(
      screen.getByRole('switch', {
        name: 'Schedule daily quick checks automatically',
      })
    ).toBeInTheDocument()
    expect(api.post).not.toHaveBeenCalled()
  })

  it('summarizes each name through the site and per channel, and estimates a per-channel check before it runs', async () => {
    const brief = {
      path: 'channel' as const,
      status: 'succeeded',
      detected_model: '',
      strength: 'weak',
      finished_at: 1765400000,
    }
    const api = mockApi({
      get: {
        [`${ADMIN}/audit-targets`]: () =>
          ok([auditTarget({ id: 5, public_name: '[按次]gemini-3.8-flash' })]),
        [`${ADMIN}/quick-checks/latest`]: () =>
          ok([
            {
              target_id: 5,
              public_name: '[按次]gemini-3.8-flash',
              site: {
                ...brief,
                id: 30,
                path: 'site',
                channel_id: 0,
                verdict: 'consistent',
                detected_family: 'google',
                strength: 'none',
              },
              channels: [
                {
                  ...brief,
                  id: 31,
                  channel_id: 7,
                  verdict: 'consistent',
                  detected_family: 'google',
                },
                {
                  ...brief,
                  id: 32,
                  channel_id: 8,
                  verdict: 'consistent',
                  detected_family: 'google',
                },
                {
                  ...brief,
                  id: 33,
                  channel_id: 9,
                  verdict: 'other_family',
                  detected_family: 'anthropic',
                },
              ],
              active: [],
            },
          ]),
        '/api/option/': () => ok([]),
        [`${ADMIN}/budget`]: () =>
          ok({
            today: 0,
            from: 0,
            days: [],
            unit: 'usd',
            caps: {
              e2e_tokens: 0,
              reference_tokens: 0,
              e2e_usd: 5,
              reference_usd: 2,
            },
            targets: [],
          }),
      },
      post: {
        [`${ADMIN}/quick-checks/estimate`]: () => ok(estimate()),
      },
    })
    renderSection()

    expect(
      await screen.findByText(
        "3 channels: 2 No problem found, 1 Looks like another vendor's model"
      )
    ).toBeVisible()
    await userEvent.click(
      screen.getByRole('button', { name: 'Actions for [按次]gemini-3.8-flash' })
    )
    await userEvent.click(
      await screen.findByRole('menuitem', { name: 'Check each channel' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/quick-checks/estimate`, {
        target_ids: [5],
        path: 'channels',
        check_set: 'lite',
        daily: false,
      })
    )
    expect(await screen.findByRole('alertdialog')).toBeVisible()
  })
})

const EMPTY_BUDGET = {
  today: 0,
  from: 0,
  days: [],
  unit: 'usd',
  caps: { e2e_tokens: 0, reference_tokens: 0, e2e_usd: 5, reference_usd: 2 },
  targets: [],
}

/** The quick-check tab's reads, two names, and the given extra routes. */
function serveSection(
  extra: {
    get?: Record<string, () => unknown>
    post?: Record<string, () => unknown>
    put?: Record<string, () => unknown>
  } = {}
) {
  return mockApi({
    get: {
      [`${ADMIN}/audit-targets`]: () =>
        ok([
          auditTarget({ id: 5, public_name: '[按次]gemini-3.8-flash' }),
          auditTarget({ id: 9, public_name: '[线路]x-model' }),
        ]),
      [`${ADMIN}/quick-checks/latest`]: () => ok([]),
      '/api/option/': () => ok([]),
      [`${ADMIN}/budget`]: () => ok(EMPTY_BUDGET),
      ...extra.get,
    },
    post: {
      [`${ADMIN}/quick-checks/estimate`]: () => ok(estimate()),
      ...extra.post,
    },
    put: extra.put,
  })
}

describe('quick-check tab actions', () => {
  it('leaves only the names still to check selected after a check of the selection is queued', async () => {
    serveSection({
      post: {
        [`${ADMIN}/quick-checks`]: () => ok({ check_ids: [31], skipped: [] }),
      },
    })
    renderSection()

    const box = await screen.findByRole('checkbox', {
      name: 'Select [按次]gemini-3.8-flash',
    })
    await userEvent.click(box)
    await userEvent.click(
      screen.getByRole('button', { name: 'Check selected names' })
    )
    await screen.findByText('Estimated total: $1.20')
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))

    await waitFor(() => expect(box).not.toBeChecked())
    expect(
      screen.getByRole('button', { name: 'Check selected names' })
    ).toBeDisabled()
  })

  it("opens a name's history in a dialog, paged on the server, and closes it", async () => {
    const api = serveSection({
      get: {
        [`${ADMIN}/quick-checks`]: () =>
          ok({ page: 1, page_size: 20, total: 1, items: [view()] }),
      },
    })
    renderSection()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Actions for [按次]gemini-3.8-flash',
      })
    )
    await userEvent.click(
      await screen.findByRole('menuitem', { name: 'History' })
    )

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('[按次]gemini-3.8-flash')).toBeVisible()
    expect(await within(dialog).findByText('kiro-a')).toBeVisible()
    expect(api.get).toHaveBeenCalledWith(`${ADMIN}/quick-checks`, {
      params: { p: 1, page_size: 20, target_id: 5 },
    })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
  })

  it("saves a name's daily quick check from its row", async () => {
    const api = serveSection({
      put: {
        [`${ADMIN}/audit-targets/5`]: () =>
          ok(auditTarget({ id: 5, quick_check: true })),
      },
    })
    renderSection()

    await userEvent.click(
      await screen.findByRole('checkbox', {
        name: 'Check [按次]gemini-3.8-flash every day',
      })
    )

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/audit-targets/5`, {
        quick_check: true,
      })
    )
  })

  it('estimates the daily plan only when the daily switch is turned on, with the plan figures', async () => {
    const api = serveSection({
      post: {
        [`${ADMIN}/quick-checks/estimate`]: () =>
          ok(estimate({ planned_names: 3, recheck_names: 1, cycle_days: 9 })),
      },
    })
    renderSection()
    const toggle = await screen.findByRole('switch', {
      name: 'Schedule daily quick checks automatically',
    })
    await waitFor(() =>
      expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
    )
    expect(api.post).not.toHaveBeenCalled()

    await userEvent.click(toggle)

    expect(
      await screen.findByText(
        "Planned today: 3 names (1 re-checks) With today's budget each name is checked about every 9 days."
      )
    ).toBeVisible()
    expect(api.post).toHaveBeenCalledWith(
      `${ADMIN}/quick-checks/estimate`,
      expect.objectContaining({ daily: true })
    )
  })

  it('names why the daily plan leaves out a name over the daily cap or mapped to another model', async () => {
    serveSection({
      post: {
        [`${ADMIN}/quick-checks/estimate`]: () =>
          ok(
            estimate({
              items: [
                item({ skip: 'over_daily_cap', estimate_usd: 1.65 }),
                item({
                  target_id: 9,
                  public_name: 'gpt-5.5-vip',
                  skip: 'mapping_differs',
                }),
              ],
              planned_names: 0,
            })
          ),
      },
    })
    renderSection()
    const toggle = await screen.findByRole('switch', {
      name: 'Schedule daily quick checks automatically',
    })
    await waitFor(() =>
      expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
    )

    await userEvent.click(toggle)

    expect(
      await screen.findByText(
        'Costs more than the daily cap in the worst case, so it is not checked automatically'
      )
    ).toBeVisible()
    expect(
      screen.getByText('The channels map this name to a different model')
    ).toBeVisible()
    expect(screen.queryByText('over_daily_cap')).not.toBeInTheDocument()
    expect(screen.queryByText('mapping_differs')).not.toBeInTheDocument()
  })

  it('has no user-page switch for quick findings: they always count on the user page', async () => {
    serveSection()
    renderSection()
    await screen.findByText('[线路]x-model')

    expect(
      screen.queryByRole('switch', {
        name: 'Show strong findings on the user page',
      })
    ).not.toBeInTheDocument()
  })

  it('checks a name with the configured check set', async () => {
    const api = serveSection({
      get: {
        '/api/option/': () =>
          ok([
            { key: 'fingerprint_setting.quick_check_set', value: 'standard' },
          ]),
      },
    })
    renderSection()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Actions for [按次]gemini-3.8-flash',
      })
    )
    await userEvent.click(
      await screen.findByRole('menuitem', { name: 'Check now' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-checks/estimate`,
        expect.objectContaining({ target_ids: [5], check_set: 'standard' })
      )
    )
  })
})
