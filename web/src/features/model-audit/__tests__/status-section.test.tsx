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
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { BULK_BAR_ABOVE_FOOTER } from '../components/bulk-target-actions'
import { StatusSection } from '../components/status-section'
import type { AdminOverview, AuditTarget, BudgetResponse } from '../types'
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

const SWITCH_LABEL = 'Show the model status page to users'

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

type Setup = {
  overview?: AdminOverview
  targets?: AuditTarget[]
  budget?: BudgetResponse
  /** The answer of GET /api/option/ (the stored options by default). */
  options?: () => unknown
  /** More GET routes. */
  get?: Record<string, () => unknown>
}

function serve(setup: Setup = {}) {
  return mockApi({
    get: {
      [`${ADMIN}/status`]: () => ok(setup.overview ?? overview()),
      [`${ADMIN}/audit-targets`]: () => ok(setup.targets ?? [auditTarget()]),
      [`${ADMIN}/budget`]: () => ok(setup.budget ?? budget()),
      ...setup.get,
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

  it('says that root and administrators with model audit access always see the page', async () => {
    serve()
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        'Users see the page only while model audits are enabled. Root and administrators with model audit access always see it.'
      )
    ).toBeVisible()
    expect(
      screen.queryByText(
        'Users see the page only while model audits are enabled. Root always sees it.'
      )
    ).toBeNull()
  })

  it('keeps the switch disabled for an admin without Model audit: Edit', async () => {
    useAuthStore.getState().auth.setUser({
      id: 5,
      username: 'viewer',
      role: ROLE.ADMIN,
      permissions: {
        admin_permissions: { model_audit: { read: true, write: false } },
      },
    })
    serve()
    renderWithClient(<StatusSection />)

    const toggle = await screen.findByRole('switch', { name: SWITCH_LABEL })
    await waitFor(() =>
      expect(screen.getAllByRole('switch').length).toBeGreaterThan(0)
    )
    expect(toggle).toHaveAttribute('aria-disabled', 'true')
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

/** A target as GET /audit-targets lists it, with its quick and public state. */
function listedTarget(overrides: Partial<AuditTarget> = {}): AuditTarget {
  return auditTarget({
    enabled: false,
    quick_check: true,
    vendor: 'gemini',
    quick: {
      reading: {
        id: 31,
        path: 'site',
        channel_id: 0,
        status: 'succeeded',
        verdict: 'consistent',
        detected_family: 'google',
        detected_model: '',
        strength: 'weak',
        finished_at: 1765400000,
        reading: 'consistent',
        trigger_kind: 'daily',
      },
      attempt: null,
      next_at: 0,
      running: false,
      supported: true,
      alias: false,
    },
    public: {
      listed: true,
      paused: false,
      state: 'consistent',
      reason: 'quick_consistent',
      basis: 'quick',
      last_checked_day: '2026-12-10',
      event_day: '',
      clear_passes: 0,
    },
    deep_status: {
      state: '',
      reason: '',
      last_run_at: 0,
      runs_7d: 0,
      pass_7d: 0,
    },
    ...overrides,
  })
}

function rowOf(name: string): HTMLElement {
  const row = screen
    .getAllByRole('row')
    .find((r) => within(r).queryByText(name))
  if (!row) throw new Error(`no row for ${name}`)
  return row
}

describe('site-name table', () => {
  // The sentences name a day of 2026, with its year only in another one.
  beforeEach(() => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 13, 12), toFake: ['Date'] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the public state exactly as users see it, with its sentence', async () => {
    serve({ targets: [listedTarget()] })
    renderWithClient(<StatusSection />)

    await screen.findByText('[Build]gemini-3.8-flash')
    const row = rowOf('[Build]gemini-3.8-flash')
    expect(
      within(row).getByText('No mismatch found (quick check)')
    ).toBeVisible()
    expect(
      within(row).getByText(
        'The latest quick check (Dec 10) found nothing that contradicts its claim.'
      )
    ).toBeVisible()
  })

  it('wraps a long public sentence inside its column instead of running into the quick-check column', async () => {
    serve({ targets: [listedTarget()] })
    renderWithClient(<StatusSection />)

    await screen.findByText('[Build]gemini-3.8-flash')
    const sentence = within(rowOf('[Build]gemini-3.8-flash')).getByText(
      'The latest quick check (Dec 10) found nothing that contradicts its claim.'
    )
    // Table cells are nowrap; the public cell must turn wrapping back on.
    expect(sentence.closest('.whitespace-normal')).not.toBeNull()
  })

  it('says when users do not see a name because no check is on', async () => {
    serve({
      targets: [
        listedTarget({
          quick_check: false,
          public: {
            listed: false,
            paused: false,
            state: '',
            reason: '',
            basis: '',
            last_checked_day: '',
            event_day: '',
            clear_passes: 0,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findAllByText('Not public: no check is on')
    ).not.toHaveLength(0)
  })

  it('tags a name that stays listed only through an accusation as paused', async () => {
    serve({
      targets: [
        listedTarget({
          quick_check: false,
          public: {
            listed: true,
            paused: true,
            state: 'inconsistent',
            reason: 'quick_confirmed',
            basis: 'quick',
            last_checked_day: '2026-12-10',
            event_day: '2026-12-09',
            clear_passes: 2,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)

    expect(await screen.findByText('Paused')).toBeVisible()
    expect(screen.getAllByText('Does not match (confirmed)')).not.toHaveLength(
      0
    )
  })

  it('lists problems first', async () => {
    serve({
      targets: [
        listedTarget({ id: 1, public_name: 'alpha', model_key: 'alpha' }),
        listedTarget({
          id: 2,
          public_name: 'zeta',
          model_key: 'zeta',
          public: {
            listed: true,
            paused: false,
            state: 'pending_review',
            reason: 'quick_unconfirmed',
            basis: 'quick',
            last_checked_day: '2026-12-11',
            event_day: '2026-12-11',
            clear_passes: 0,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('zeta')

    const first = screen
      .getAllByRole('row')
      .map((row) => row.textContent ?? '')
      .find((text) => text.includes('alpha') || text.includes('zeta'))
    expect(first).toContain('zeta')
  })

  it('shows deep comparison off, waiting for a baseline, or on with its audit state', async () => {
    serve({
      targets: [
        listedTarget({ id: 1, public_name: 'off-name', model_key: 'off-name' }),
        listedTarget({
          id: 2,
          public_name: 'waiting-name',
          model_key: 'waiting-name',
          pending_enable: true,
        }),
        listedTarget({
          id: 3,
          public_name: 'on-name',
          model_key: 'on-name',
          enabled: true,
          skip: 'bank_low',
          bank_waiting_anchor: true,
          quick: {
            reading: null,
            attempt: null,
            next_at: 0,
            running: false,
            supported: true,
            alias: false,
          },
          deep_status: {
            state: 'consistent',
            reason: 'passes_in_window',
            last_run_at: 1765400000,
            runs_7d: 4,
            pass_7d: 4,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('on-name')

    expect(within(rowOf('off-name')).getAllByText('Off')).not.toHaveLength(0)
    expect(
      within(rowOf('waiting-name')).getByText('Waiting for baseline')
    ).toBeVisible()
    expect(within(rowOf('on-name')).getByText('Consistent')).toBeVisible()
    expect(
      within(rowOf('on-name')).getByText(
        'Waiting for log anchoring (up to a day)'
      )
    ).toBeVisible()
  })

  it('shows when the next quick check is due, or that the name waits for its turn', async () => {
    serve({
      targets: [
        listedTarget({
          id: 1,
          public_name: 'due-name',
          model_key: 'due-name',
          quick: {
            reading: null,
            attempt: null,
            next_at: 1765420000,
            running: false,
            supported: true,
            alias: false,
          },
        }),
        listedTarget({
          id: 2,
          public_name: 'turn-name',
          model_key: 'turn-name',
          quick: {
            reading: null,
            attempt: null,
            next_at: 0,
            running: false,
            supported: true,
            alias: false,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('turn-name')

    expect(within(rowOf('due-name')).getByText(/^Next check /)).toBeVisible()
    expect(
      within(rowOf('turn-name')).getByText('Waiting for its turn')
    ).toBeVisible()
  })

  it("opens a name's quick reading from its chip, staying on the Overview", async () => {
    const reading = listedTarget().quick?.reading
    const api = serve({
      targets: [listedTarget()],
      get: {
        [`${ADMIN}/quick-checks/31`]: () =>
          ok({
            ...reading,
            target_id: 7,
            public_name: '[Build]gemini-3.8-flash',
            channel_name: '',
            audit_group: 'default',
            check_set: 'lite',
            trigger_kind: 'daily',
            claimed_family: 'google',
            claimed_model: 'gemini-3.8-flash',
            decisive: [],
            abstain: [],
            requests_planned: 12,
            requests_sent: 12,
            tokens_used: 5000,
            cost_usd: 0.6,
            estimate_usd: 0.6,
            price_basis: 'per_call',
            error: null,
            created_at: 1765399900,
            started_at: 1765399910,
          }),
      },
    })
    const onOpenSection = vi.fn()
    renderWithClient(<StatusSection onOpenSection={onOpenSection} />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Consistent' })
    )

    expect(
      await screen.findByRole('dialog', { name: 'Quick check' })
    ).toBeVisible()
    expect(api.get).toHaveBeenCalledWith(`${ADMIN}/quick-checks/31`, {
      params: undefined,
    })
    expect(onOpenSection).not.toHaveBeenCalled()
  })
})

describe('counters and bulk actions', () => {
  it('a public-state counter filters the table', async () => {
    serve({
      overview: overview({
        public_counts: { consistent: 1, pending_review: 1 },
      }),
      targets: [
        listedTarget({ id: 1, public_name: 'alpha', model_key: 'alpha' }),
        listedTarget({
          id: 2,
          public_name: 'zeta',
          model_key: 'zeta',
          public: {
            listed: true,
            paused: false,
            state: 'pending_review',
            reason: 'quick_unconfirmed',
            basis: 'quick',
            last_checked_day: '2026-12-11',
            event_day: '2026-12-11',
            clear_passes: 0,
          },
        }),
      ],
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('alpha')
    // Named like the badges it counts, quick and deep alike.
    expect(
      screen.getByRole('button', { name: 'No mismatch found, 1' })
    ).toBeVisible()

    await userEvent.click(
      screen.getByRole('button', { name: 'Pending review, 1' })
    )

    await waitFor(() =>
      expect(screen.queryByText('alpha')).not.toBeInTheDocument()
    )
    expect(screen.getByText('zeta')).toBeVisible()
  })

  it('turns on quick checks for every name with no check in one bulk update', async () => {
    const unlisted: AuditTarget['public'] = {
      listed: false,
      paused: false,
      state: '',
      reason: '',
      basis: '',
      last_checked_day: '',
      event_day: '',
      clear_passes: 0,
    }
    const api = serve({
      targets: [
        listedTarget({ id: 1, public_name: 'on', model_key: 'on' }),
        listedTarget({
          id: 2,
          public_name: 'off-a',
          model_key: 'off-a',
          quick_check: false,
          public: unlisted,
        }),
        listedTarget({
          id: 3,
          public_name: 'off-b',
          model_key: 'off-b',
          quick_check: false,
          public: unlisted,
        }),
        // Saved by the previous version's one-click setup: waiting for its
        // baseline with quick checks off, so no check runs yet.
        listedTarget({
          id: 4,
          public_name: 'waiting-a',
          model_key: 'waiting-a',
          quick_check: false,
          pending_enable: true,
          public: unlisted,
        }),
        // Every check off, but a live accusation keeps it on the user page:
        // users do see it, so it is not among the names users do not see.
        listedTarget({
          id: 5,
          public_name: 'accused',
          model_key: 'accused',
          quick_check: false,
          public: {
            ...unlisted,
            listed: true,
            paused: true,
            state: 'inconsistent',
            reason: 'quick_confirmed',
            basis: 'quick',
          },
        }),
      ],
    })
    api.post.mockImplementation(async (url, body) => {
      if (url !== `${ADMIN}/audit-targets/bulk-update`) throw new Error(url)
      return {
        data: ok({
          updated: 3,
          deep_enabled: [],
          deep_waiting: [],
          deep_stopped: [],
          annotated: 0,
          annotation_failed: [],
          failed: [],
          body,
        }),
      }
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        '3 site names have no check turned on; users do not see them.'
      )
    ).toBeVisible()
    await userEvent.click(
      screen.getByRole('button', {
        name: 'Turn on quick check for all of them',
      })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/audit-targets/bulk-update`,
        { ids: [2, 3, 4], quick_check: true }
      )
    )
  })

  it('turning deep comparison off for the selection asks first, with the logged count and the accusation note', async () => {
    const api = serve({
      targets: [
        listedTarget({
          id: 1,
          public_name: 'deep-a',
          model_key: 'deep-a',
          enabled: true,
          logged_state: true,
          public: {
            listed: true,
            paused: false,
            state: 'pending_review',
            reason: 'review_pending',
            basis: 'deep',
            last_checked_day: '2026-12-11',
            event_day: '2026-12-11',
            clear_passes: 0,
          },
        }),
        listedTarget({
          id: 2,
          public_name: 'deep-b',
          model_key: 'deep-b',
          enabled: true,
        }),
      ],
    })
    api.post.mockResolvedValue({
      data: ok({
        updated: 2,
        deep_enabled: [],
        deep_waiting: [],
        deep_stopped: [1, 2],
        annotated: 1,
        annotation_failed: [],
        failed: [],
      }),
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('deep-b')

    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }))
    // The floating bar sits above the page footer, where the pagination is.
    expect(
      screen.getByRole('toolbar', { name: /Bulk actions for 2 selected/ })
    ).toHaveClass(BULK_BAR_ABOVE_FOOTER)
    await userEvent.click(
      screen.getByRole('button', { name: 'Turn off deep comparison' })
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent(
      'Turn off deep comparison for 2 names? 1 of them have a state in the transparency log'
    )
    expect(dialog).toHaveTextContent(
      'Some selected names currently show a public mismatch or pending review.'
    )
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/audit-targets/bulk-update`,
        { ids: [1, 2], deep: false }
      )
    )
  })

  it('bulk delete names the count, shows its progress and says how many went when one is refused', async () => {
    const targets = [1, 2, 3].map((id) =>
      listedTarget({ id, public_name: `del-${id}`, model_key: `del-${id}` })
    )
    const api = serve({ targets })
    let releaseFirst: () => void = () => undefined
    api.post.mockImplementation(async (url) => {
      if (url === `${ADMIN}/audit-targets/1/delete`) {
        await new Promise<void>((resolve) => {
          releaseFirst = resolve
        })
      }
      if (url === `${ADMIN}/audit-targets/2/delete`) {
        return {
          data: refused('Audit target {{name}} has unfinished runs', {
            name: 'del-2',
          }),
        }
      }
      return { data: ok({ id: 0 }) }
    })
    const notify = vi.spyOn(toast, 'error').mockReturnValue('toast')
    renderWithClient(<StatusSection />)
    await screen.findByText('del-3')

    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent(
      'Delete 3 site names? Their history stays in the log.'
    )
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    )
    expect(
      await within(dialog).findByText('Deleted 0 of 3')
    ).toBeInTheDocument()
    releaseFirst()

    await waitFor(() => expect(notify).toHaveBeenCalled())
    expect(notify).toHaveBeenCalledWith(
      'Deleted 1 of 3 site names; the others were not deleted',
      { description: 'Audit target del-2 has unfinished runs' }
    )
    expect(api.post.mock.calls.map(([url]) => url)).toEqual([
      `${ADMIN}/audit-targets/1/delete`,
      `${ADMIN}/audit-targets/2/delete`,
    ])
  })

  it('sends deep comparison changes for all matching names in chunks of 200', async () => {
    const targets = Array.from({ length: 250 }, (_, index) =>
      listedTarget({
        id: index + 1,
        public_name: `name-${String(index).padStart(3, '0')}`,
        model_key: `name-${index}`,
      })
    )
    const api = serve({ targets })
    api.post.mockResolvedValue({
      data: ok({
        updated: 1,
        deep_enabled: [],
        deep_waiting: [],
        deep_stopped: [],
        annotated: 0,
        annotation_failed: [],
        failed: [],
      }),
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('name-000')

    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }))
    await userEvent.click(
      screen.getByRole('button', { name: 'Select all 250 matching' })
    )
    await userEvent.click(
      screen.getByRole('button', { name: 'Turn on deep comparison' })
    )

    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(2))
    const sizes = api.post.mock.calls.map(
      ([, body]) => (body as { ids: number[] }).ids.length
    )
    expect(sizes).toEqual([200, 50])
    expect(api.post.mock.calls[0][1]).toMatchObject({ deep: true })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('names what a bulk change could not do, and why', async () => {
    const api = serve({
      targets: [
        listedTarget({ id: 1, public_name: 'ok-name', model_key: 'ok-name' }),
        listedTarget({ id: 2, public_name: 'bad-name', model_key: 'bad-name' }),
      ],
    })
    api.post.mockResolvedValue({
      data: ok({
        updated: 1,
        deep_enabled: [1],
        deep_waiting: [],
        deep_stopped: [],
        annotated: 0,
        annotation_failed: ['stopped-model'],
        failed: [
          {
            id: 2,
            public_name: 'bad-name',
            error: {
              key: 'Reference channel {{id}} must belong only to group {{group}}',
              params: { id: 5, group: 'ref' },
            },
          },
        ],
      }),
    })
    renderWithClient(<StatusSection />)
    await screen.findByText('bad-name')

    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all' }))
    await userEvent.click(
      screen.getByRole('button', { name: 'Turn on deep comparison' })
    )

    const dialog = await screen.findByRole('dialog', {
      name: 'Some changes were not completed',
    })
    expect(
      within(dialog)
        .getAllByRole('listitem')
        .map((item) => item.textContent)
    ).toEqual([
      'bad-name: Reference channel 5 must belong only to group ref',
      'stopped-model: Audits were stopped, but the transparency log annotation failed; add it on the log page',
    ])
  })
})

describe('warnings', () => {
  const FIVE = [
    'log_not_initialized',
    'method_without_audit_suite',
    'e2e_base_url_missing',
    'no_audit_account',
    'root_notice_unreachable',
  ]

  it('lists many warnings in one block, the first three until more are asked for', async () => {
    serve({ overview: overview({ warnings: FIVE }) })
    renderWithClient(<StatusSection />)

    const list = await screen.findByRole('list', { name: 'Warnings' })
    expect(within(list).getAllByRole('listitem')).toHaveLength(3)
    expect(
      within(list).queryByText('Root cannot receive notices')
    ).not.toBeInTheDocument()
    const more = screen.getByRole('button', { name: 'Show 2 more warnings' })
    expect(more).toHaveAttribute('aria-expanded', 'false')

    await userEvent.click(more)

    expect(within(list).getAllByRole('listitem')).toHaveLength(5)
    expect(within(list).getByText('Root cannot receive notices')).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Show fewer warnings' })
    ).toHaveAttribute('aria-expanded', 'true')
  })

  it("says a round is too long with its days, or that no name fits in a day when today's budget picks none", async () => {
    const coverage = {
      eligible: 40,
      unsupported: 0,
      alias: 0,
      never_checked: 40,
      stale: 0,
      checked_7d: 0,
      checks_7d: 0,
      planned_today: 0,
      fresh_days: 14,
    }
    serve({
      overview: overview({
        warnings: ['quick_cycle_too_long'],
        quick_coverage: { ...coverage, cycle_days: 0 },
      }),
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        "With today's budget not a single name of the regular quick checks fits in a day: raise the daily budget"
      )
    ).toBeVisible()
    expect(screen.queryByText(/about 0 days/)).not.toBeInTheDocument()
  })

  it('says a round limited by the audit groups, not the budget, needs results valid longer', async () => {
    serve({
      overview: overview({
        warnings: ['quick_cycle_capacity'],
        quick_coverage: {
          eligible: 3000,
          unsupported: 0,
          alias: 0,
          never_checked: 0,
          stale: 0,
          checked_7d: 0,
          checks_7d: 0,
          planned_today: 0,
          cycle_days: 8,
          fresh_days: 7,
        },
      }),
    })
    renderWithClient(<StatusSection />)

    expect(
      await screen.findByText(
        'A full round of quick checks takes about 8 days, longer than results stay valid (7 days): the budget is enough, but an audit group cannot run more checks a day. Make results valid longer'
      )
    ).toBeVisible()
    expect(screen.queryByText(/raise the daily budget/)).not.toBeInTheDocument()
  })

  it('puts the site-name table before the settings, so warnings and settings do not push it down', async () => {
    serve({ overview: overview({ warnings: FIVE }) })
    renderWithClient(<StatusSection />)

    const heading = await screen.findByRole('heading', {
      level: 2,
      name: 'Site name',
    })
    const settingsSwitch = await screen.findByRole('switch', {
      name: SWITCH_LABEL,
    })
    expect(
      heading.compareDocumentPosition(settingsSwitch) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy()
  })

  it('shows the warnings about a public accusation and the stopped daily quick checks first, whatever order the server sends', async () => {
    serve({
      overview: overview({
        warnings: [
          'baseline_stale',
          'anchor_overdue',
          'root_notice_unreachable',
          'quick_daily_off_master',
          'deep_off_inconsistent',
        ],
      }),
    })
    renderWithClient(<StatusSection />)

    const list = await screen.findByRole('list', { name: 'Warnings' })
    expect(
      within(list)
        .getAllByRole('listitem')
        .map((item) => item.textContent)
    ).toEqual([
      'Some names still show a mismatch confirmed by deep comparison, which is now off: turn deep comparison back on to clear it',
      'Site names wait for quick checks, but the master switch is off: turn on the master switch',
      'A baseline is stale',
    ])
    expect(
      screen.getByRole('button', { name: 'Show 2 more warnings' })
    ).toBeVisible()
  })

  it('shows up to three warnings without a toggle', async () => {
    serve({ overview: overview({ warnings: FIVE.slice(0, 3) }) })
    renderWithClient(<StatusSection />)

    const list = await screen.findByRole('list', { name: 'Warnings' })
    expect(within(list).getAllByRole('listitem')).toHaveLength(3)
    expect(
      screen.queryByRole('button', { name: /more warnings/ })
    ).not.toBeInTheDocument()
  })
})

describe('setup banner', () => {
  const SETUP_LEFT = 'A few setup steps are left: open the "Setup" tab'

  it('points to the Setup tab while the server names a next step', async () => {
    serve({
      overview: overview({
        setup: { next_step: 'enable', quick_ready: true, audit_ready: false },
      }),
    })
    renderWithClient(<StatusSection />)

    expect(await screen.findByText(SETUP_LEFT)).toBeVisible()
  })

  it('shows no setup banner when the server names no next step', async () => {
    serve({
      overview: overview({
        setup: { next_step: '', quick_ready: true, audit_ready: true },
      }),
    })
    renderWithClient(<StatusSection />)

    await screen.findByRole('spinbutton', {
      name: 'Daily end-to-end budget (USD)',
    })
    expect(screen.queryByText(SETUP_LEFT)).not.toBeInTheDocument()
  })
})

describe('first load', () => {
  it('sends exactly the four overview requests whatever the rows need', async () => {
    const api = serve({
      targets: [
        listedTarget({
          id: 7,
          enabled: true,
          skip: 'bank_low',
          bank_waiting_anchor: true,
        }),
        listedTarget({
          id: 8,
          public_name: '[按次]gemini-3.8-flash',
          model_key: '[按次]gemini-3.8-flash',
        }),
        listedTarget({ id: 9, pending_enable: true }),
      ],
    })
    renderWithClient(<StatusSection />)

    await screen.findByText('Waiting for log anchoring (up to a day)')
    await screen.findByRole('spinbutton', {
      name: 'Daily end-to-end budget (USD)',
    })

    expect([...new Set(api.get.mock.calls.map(([url]) => url))].sort()).toEqual(
      [
        `${ADMIN}/audit-targets`,
        `${ADMIN}/budget`,
        `${ADMIN}/status`,
        '/api/option/',
      ].sort()
    )
    expect(api.get).toHaveBeenCalledWith(`${ADMIN}/budget`, {
      params: expect.objectContaining({ days: 1 }),
    })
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
        [`${ADMIN}/budget`]: () => ok(budget()),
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
        [`${ADMIN}/budget`]: () =>
          budgetAnswers++ === 0 ? refused('Internal error') : ok(budget()),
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
