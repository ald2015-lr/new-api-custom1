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
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { StatusSection } from '../components/status-section'
import type {
  AdminOverview,
  AuditTarget,
  BudgetResponse,
  ModelStatusRow,
} from '../types'
import {
  ADMIN,
  auditTarget,
  mockApi,
  ok,
  refused,
  renderWithClient,
} from './fixtures'

const SWITCH_LABEL = 'Show the model status page to users'
const RELAY_EXPLANATION =
  'This name goes through relays that add their own prompts. Its result compares the relay with the official model; users see facts only.'

function overview(overrides: Partial<AdminOverview> = {}): AdminOverview {
  return {
    enabled: true,
    public_log_enabled: false,
    budget_unit: 'usd',
    budget_today: [],
    warnings: [],
    ...overrides,
  }
}

function budget(overrides: Partial<BudgetResponse> = {}): BudgetResponse {
  return {
    today: 1765411200,
    from: 1765411200,
    days: [
      {
        day_start: 1765411200,
        pool: 'e2e',
        reserved_tokens: 0,
        reserved_usd: 0,
        spent_tokens: 120000,
        spent_usd: 1.25,
        requests: 300,
      },
    ],
    unit: 'usd',
    caps: { e2e_tokens: 0, reference_tokens: 0, e2e_usd: 5, reference_usd: 2 },
    targets: [],
    ...overrides,
  }
}

function statusRow(overrides: Partial<ModelStatusRow> = {}): ModelStatusRow {
  return {
    id: 1,
    model_key: '[Build]gemini-3.8-flash',
    path: 'e2e',
    state: 'consistent',
    reason: 'passes_in_window',
    since: 1765400000,
    last_run_at: 1765401000,
    runs_7d: 12,
    pass_7d: 12,
    baseline_id: 9,
    baseline_source: 'openrouter',
    audit_target_id: 7,
    notes: {
      bank: { kbf: { eligible: 3, days: 12 }, fc: { eligible: 1, days: 2 } },
    },
    ...overrides,
  }
}

type Setup = {
  overview?: AdminOverview
  targets?: AuditTarget[]
  budget?: BudgetResponse
  batches?: { layer: string; status: string }[]
  /** The answer of GET /api/option/ (the stored options by default). */
  options?: () => unknown
}

function serve(setup: Setup = {}) {
  return mockApi({
    get: {
      [`${ADMIN}/status`]: () => ok(setup.overview ?? overview()),
      [`${ADMIN}/audit-targets`]: () => ok(setup.targets ?? [auditTarget()]),
      [`${ADMIN}/model-status`]: () => ok([statusRow()]),
      [`${ADMIN}/budget`]: () => ok(setup.budget ?? budget()),
      [`${ADMIN}/batches`]: () =>
        ok({
          page: 1,
          page_size: 100,
          total: setup.batches?.length ?? 0,
          items: (setup.batches ?? []).map((batch, index) => ({
            id: index + 1,
            batch_id: `b${index}`,
            model_key: 'gemini-3.8-flash',
            baseline_id: 9,
            uses: 0,
            ...batch,
          })),
        }),
      [`${ADMIN}/references`]: () => ok([]),
      '/api/channel/models_enabled': () => ok([]),
      '/api/option/':
        setup.options ??
        (() =>
          ok([
            {
              key: 'fingerprint_setting.public_status_enabled',
              value: 'false',
            },
            { key: 'fingerprint_setting.daily_e2e_usd_budget', value: '5' },
            {
              key: 'fingerprint_setting.daily_reference_usd_budget',
              value: '2',
            },
          ])),
    },
    put: { '/api/option/': () => ok(null) },
  })
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('user-page switch', () => {
  it('asks before turning on and stays off when cancelled, returning focus to the switch', async () => {
    const api = serve()
    renderWithClient(<StatusSection />)
    const toggle = await screen.findByRole('switch', { name: SWITCH_LABEL })
    await waitFor(() =>
      expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
    )

    await userEvent.click(toggle)
    const dialog = await screen.findByRole('alertdialog', {
      name: 'Turn on the model status page for users?',
    })
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel' })
    )

    await waitFor(() =>
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    )
    expect(toggle).not.toBeChecked()
    expect(api.put).not.toHaveBeenCalled()
    await waitFor(() => expect(toggle).toHaveFocus())
  })

  it('saves the option as true after confirmation', async () => {
    const api = serve()
    renderWithClient(<StatusSection />)
    const toggle = await screen.findByRole('switch', { name: SWITCH_LABEL })
    await waitFor(() =>
      expect(toggle).not.toHaveAttribute('aria-disabled', 'true')
    )

    await userEvent.click(toggle)
    const dialog = await screen.findByRole('alertdialog')
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/api/option/', {
        key: 'fingerprint_setting.public_status_enabled',
        value: 'true',
      })
    )
  })

  it('keeps the switch disabled while the stored setting cannot be read', async () => {
    const api = serve({ options: () => refused('Internal error') })
    renderWithClient(<StatusSection />)
    const toggle = await screen.findByRole('switch', { name: SWITCH_LABEL })
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/api/option/'))
    await screen.findByText('Model audits: on')

    expect(toggle).toHaveAttribute('aria-disabled', 'true')
  })
})

describe('site-name table', () => {
  it('explains a relay name through a keyboard-reachable badge', async () => {
    serve({ targets: [auditTarget({ relay: true })] })
    renderWithClient(<StatusSection />)

    const badge = await screen.findByRole('button', { name: 'Reference only' })
    badge.focus()

    expect(badge).toHaveFocus()
    expect(badge).toHaveAccessibleDescription(RELAY_EXPLANATION)
  })

  it('shows a low bank with committed batches as waiting for anchoring', async () => {
    serve({
      targets: [auditTarget({ skip: 'bank_low' })],
      batches: [
        { layer: 'kbf', status: 'active' },
        { layer: 'fc', status: 'committed' },
      ],
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText('Waiting for log anchoring (up to a day)')
    ).toBeVisible()
    expect(screen.queryByText('Bank low')).not.toBeInTheDocument()
  })

  it('shows a low bank without committed batches as bank low', async () => {
    serve({
      targets: [auditTarget({ skip: 'bank_low' })],
      batches: [{ layer: 'kbf', status: 'active' }],
    })
    renderWithClient(<StatusSection />)

    expect(await screen.findByText('Bank low')).toBeVisible()
  })
})

describe('budget and log state', () => {
  it('shows token caps read-only without USD inputs', async () => {
    serve({
      overview: overview({ budget_unit: 'tokens' }),
      budget: budget({
        unit: 'tokens',
        caps: {
          e2e_tokens: 500000,
          reference_tokens: 200000,
          e2e_usd: 0,
          reference_usd: 0,
        },
      }),
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        'Caps are set in tokens (budget_unit). This page edits USD caps only.'
      )
    ).toBeVisible()
    expect(
      screen.queryByRole('spinbutton', {
        name: 'Daily end-to-end budget (USD)',
      })
    ).not.toBeInTheDocument()
  })

  it('offers the USD caps with the stored values', async () => {
    serve()
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByRole('spinbutton', {
        name: 'Daily end-to-end budget (USD)',
      })
    ).toHaveValue(5)
    expect(
      screen.getByRole('spinbutton', { name: 'Daily reference budget (USD)' })
    ).toHaveValue(2)
  })

  it('shows no audit or log state while the overview cannot be read', async () => {
    mockApi({
      get: {
        [`${ADMIN}/status`]: () => refused('Internal error'),
        [`${ADMIN}/audit-targets`]: () => ok([auditTarget()]),
        [`${ADMIN}/model-status`]: () => ok([statusRow()]),
        [`${ADMIN}/budget`]: () => ok(budget()),
        [`${ADMIN}/references`]: () => ok([]),
        '/api/channel/models_enabled': () => ok([]),
        '/api/option/': () => ok([]),
      },
    })
    renderWithClient(<StatusSection />)

    expect(await screen.findByRole('button', { name: 'Retry' })).toBeVisible()
    expect(screen.queryByText('Model audits: off')).not.toBeInTheDocument()
    expect(
      screen.queryByText('Public transparency log: off')
    ).not.toBeInTheDocument()
  })

  it('offers a retry when the budget cannot be read, and shows the caps once it can', async () => {
    let budgetAnswers = 0
    const api = mockApi({
      get: {
        [`${ADMIN}/status`]: () => ok(overview()),
        [`${ADMIN}/audit-targets`]: () => ok([auditTarget()]),
        [`${ADMIN}/model-status`]: () => ok([statusRow()]),
        [`${ADMIN}/budget`]: () =>
          budgetAnswers++ === 0 ? refused('Internal error') : ok(budget()),
        [`${ADMIN}/references`]: () => ok([]),
        '/api/channel/models_enabled': () => ok([]),
        '/api/option/': () => ok([]),
      },
    })
    renderWithClient(<StatusSection />)

    await userEvent.click(await screen.findByRole('button', { name: 'Retry' }))

    expect(
      await screen.findByRole('spinbutton', {
        name: 'Daily end-to-end budget (USD)',
      })
    ).toBeVisible()
    expect(
      api.get.mock.calls.filter(([url]) => url === `${ADMIN}/budget`)
    ).toHaveLength(2)
  })

  it('notes that a public log names every audited model', async () => {
    serve({ overview: overview({ public_log_enabled: true }) })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        'The public log names every audited model and its verdicts, whatever the user page shows.'
      )
    ).toBeVisible()
  })

  it('warns when the public log is on and a relay name is enabled', async () => {
    serve({
      overview: overview({ public_log_enabled: true }),
      targets: [auditTarget({ relay: true })],
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        'The public log publishes the verdicts of relay names'
      )
    ).toBeVisible()
  })
})
