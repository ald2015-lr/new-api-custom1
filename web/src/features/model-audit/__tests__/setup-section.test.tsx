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

import { SetupSection } from '../components/setup-section'
import type { BudgetResponse, SetupStatus } from '../types'
import { ADMIN, mockApi, ok, renderWithClient } from './fixtures'

type StatusOverrides = {
  [K in keyof SetupStatus]?: SetupStatus[K] extends object
    ? Partial<SetupStatus[K]>
    : SetupStatus[K]
}

function setupStatus(overrides: StatusOverrides = {}): SetupStatus {
  const base: SetupStatus = {
    node: 'node-a',
    data_key: {
      ok: true,
      source: 'env',
      error: null,
      vendor_keys_readable: true,
    },
    log_keys: { signer_ok: true, anchor_ok: true, origin: '', errors: null },
    e2e: {
      base_url: '',
      valid: false,
      policy: '',
      lab_override: false,
      suggested: '',
    },
    budgets: {
      unit: 'usd',
      e2e_usd: 5,
      reference_usd: 2,
      quick_usd: 1,
      registration_max_usd: 20,
    },
    audit_account: {
      group: 'default',
      exists: false,
      id: 0,
      user_id: 0,
      username: '',
      quota: 0,
      low_balance_quota: 0,
      last_check_status: '',
    },
    vendor_keys: {
      openrouter: true,
      openai: false,
      anthropic: false,
      google: false,
    },
    method: {
      active_version: '',
      has_audit_suite: false,
      settings_changed: true,
      baselines: 0,
    },
    log: { initialized: false, tree_size: 0 },
    notices_reachable: true,
    enabled: false,
    quick_check_enabled: false,
    quick_ready: false,
    audit_ready: false,
    next_step: 'e2e_base_url',
    // Most cases look at the deep track, which opens when a name needs it.
    deep_needed: true,
    deep_next_step: 'method',
    quick_daily_ready: false,
  }
  const merged = { ...base } as Record<string, unknown>
  for (const [key, value] of Object.entries(overrides)) {
    const current = merged[key]
    merged[key] =
      value &&
      typeof value === 'object' &&
      current &&
      typeof current === 'object'
        ? { ...current, ...value }
        : value
  }
  return merged as SetupStatus
}

const BUDGET: BudgetResponse = {
  today: 1765411200,
  from: 1765411200,
  days: [],
  unit: 'usd',
  caps: {
    e2e_tokens: 500000,
    reference_tokens: 200000,
    e2e_usd: 5,
    reference_usd: 2,
    quick_usd: 1,
  },
  targets: [],
}

function serve(status: SetupStatus, budget: BudgetResponse = BUDGET) {
  return mockApi({
    get: {
      [`${ADMIN}/setup`]: () => ok(status),
      [`${ADMIN}/budget`]: () => ok(budget),
      '/api/option/': () => ok([]),
    },
    post: {
      [`${ADMIN}/methods/activate`]: () => ok({ created: true }),
      [`${ADMIN}/log/init`]: () => ok({}),
    },
    put: { '/api/option/': () => ok(null) },
  })
}

function step(name: string) {
  const item = document.querySelector<HTMLElement>(`[data-step="${name}"]`)
  if (!item) throw new Error(`no step ${name}`)
  return item
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('setup tab', () => {
  it('highlights the next step the server names and the node it checked', async () => {
    serve(setupStatus({ next_step: 'audit_account' }))
    renderWithClient(<SetupSection />)

    await screen.findByText(
      'Checked on server node-a; with several servers, the data key and the log key files must be the same on each'
    )

    const current = document.querySelectorAll('[aria-current="step"]')
    expect(current).toHaveLength(1)
    expect(current[0]).toHaveAttribute('data-step', 'audit_account')
  })

  it('says all set when the server names no next step', async () => {
    serve(setupStatus({ next_step: '' }))
    renderWithClient(<SetupSection />)

    expect(await screen.findByText('All set')).toBeVisible()
  })

  it('counts the steps left of each track', async () => {
    serve(setupStatus())
    renderWithClient(<SetupSection />)

    expect(
      await screen.findByText(
        'Quick check (no official key needed): 5 steps left'
      )
    ).toBeVisible()
  })

  it('folds the deep comparison steps away while no name needs them', async () => {
    serve(setupStatus({ deep_needed: false, deep_next_step: '' }))
    renderWithClient(<SetupSection />)

    const trigger = await screen.findByRole('button', {
      name: 'Deep comparison (optional)',
    })
    expect(document.querySelector('[data-step="method"]')).toBeNull()
    expect(document.querySelector('[data-step="quick_daily"]')).not.toBeNull()
    await userEvent.click(trigger)
    expect(document.querySelector('[data-step="method"]')).not.toBeNull()
  })

  it('states only the quick-check cap before turning audits on while no name has deep comparison', async () => {
    serve(setupStatus({ deep_needed: false }))
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('switch', { name: 'Master switch' })
    )

    expect(
      await screen.findByText(
        'Scheduled checks start: quick checks spend at most 1 USD a day.'
      )
    ).toBeVisible()
  })

  it('prefills the site address with the suggested origin', async () => {
    serve(setupStatus({ e2e: { suggested: 'https://api.example.com' } }))
    renderWithClient(<SetupSection />)

    expect(
      await screen.findByRole('textbox', { name: 'Site address' })
    ).toHaveValue('https://api.example.com')
  })

  it('prefills the site address with this page when the server suggests none', async () => {
    serve(setupStatus())
    renderWithClient(<SetupSection />)

    expect(
      await screen.findByRole('textbox', { name: 'Site address' })
    ).toHaveValue(window.location.origin)
  })

  it('keeps a typed site address when another step refreshes the status', async () => {
    let reads = 0
    mockApi({
      get: {
        // Each read differs (the method gets activated), as after a write.
        [`${ADMIN}/setup`]: () =>
          ok(
            setupStatus({
              method:
                reads++ === 0
                  ? {}
                  : {
                      active_version: 'v1',
                      has_audit_suite: true,
                      settings_changed: false,
                    },
            })
          ),
        [`${ADMIN}/budget`]: () => ok(BUDGET),
        '/api/option/': () => ok([]),
      },
      post: { [`${ADMIN}/methods/activate`]: () => ok({ created: true }) },
    })
    renderWithClient(<SetupSection />)
    const field = await screen.findByRole('textbox', { name: 'Site address' })
    await userEvent.clear(field)
    await userEvent.type(field, 'https://api.example.org')

    await userEvent.click(
      screen.getByRole('button', { name: 'Use the current settings' })
    )

    // The refreshed status is on screen: the method step shows its version.
    expect(await screen.findByText('v1')).toBeVisible()
    expect(screen.getByRole('textbox', { name: 'Site address' })).toHaveValue(
      'https://api.example.org'
    )
  })

  it('activates the first method version without asking', async () => {
    const api = serve(setupStatus())
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Use the current settings' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/methods/activate`, {})
    )
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  })

  it('asks before a new method version when baselines exist', async () => {
    const api = serve(
      setupStatus({
        method: {
          active_version: 'v3',
          has_audit_suite: true,
          settings_changed: true,
          baselines: 4,
        },
      })
    )
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Use the current settings' })
    )

    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText(
        'This creates a new method version. The 4 existing baselines must be registered again (which costs money) if they are not compatible with it.'
      )
    ).toBeVisible()
    expect(api.post).not.toHaveBeenCalled()
  })

  it('keeps the log blocked until audits are on, with the switch listed first', async () => {
    serve(setupStatus({ next_step: 'enable' }))
    renderWithClient(<SetupSection />)

    const init = await screen.findByRole('button', {
      name: 'Initialize the transparency log',
    })
    expect(init).toBeDisabled()
    expect(
      within(step('log_init')).getByText('Turn on the master switch first')
    ).toBeVisible()
    const steps = [...document.querySelectorAll('[data-step]')].map((item) =>
      item.getAttribute('data-step')
    )
    expect(steps.indexOf('enable')).toBeLessThan(steps.indexOf('log_init'))
  })

  it('says the log key files come first while they are missing', async () => {
    serve(
      setupStatus({
        enabled: true,
        log_keys: { signer_ok: false, anchor_ok: false },
        next_step: 'log_keys',
      })
    )
    renderWithClient(<SetupSection />)

    await screen.findByRole('button', {
      name: 'Initialize the transparency log',
    })
    expect(
      within(step('log_init')).getByText('Add the log key files first')
    ).toBeVisible()
  })

  it('counts the vendor-key step as done when references bring their own keys', async () => {
    serve(
      setupStatus({
        vendor_keys: { openrouter: false },
        have_source: true,
        next_step: 'method',
      })
    )
    renderWithClient(<SetupSection />)

    expect(
      await screen.findByText(
        'None: the existing references use their own keys or channels'
      )
    ).toBeVisible()
    expect(within(step('vendor_keys')).getByLabelText('Done')).toBeVisible()
  })

  it('initializes the log only after the checklist and the typed origin', async () => {
    const api = serve(
      setupStatus({
        enabled: true,
        next_step: 'log_init',
        log_keys: { origin: 'api.example.com/fingerprint-log' },
      })
    )
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Initialize the transparency log',
      })
    )
    const dialog = await screen.findByRole('alertdialog')
    const confirm = within(dialog).getByRole('button', { name: 'Confirm' })
    for (const box of within(dialog).getAllByRole('checkbox')) {
      await userEvent.click(box)
    }
    expect(confirm).toBeDisabled()
    await userEvent.type(
      within(dialog).getByRole('textbox'),
      'api.example.com/fingerprint-log'
    )
    await userEvent.click(confirm)

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/log/init`, {})
    )
  })

  it('states the daily USD caps before turning audits on', async () => {
    serve(setupStatus())
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('switch', { name: 'Master switch' })
    )

    expect(
      await screen.findByText(
        'Scheduled checks start: quick checks spend at most 1 USD a day. Deep comparison spends at most 5 USD (audits) + 2 USD (references) a day.'
      )
    ).toBeVisible()
  })

  it('states the daily token caps before turning audits on under token budgets', async () => {
    serve(setupStatus({ budgets: { unit: 'tokens' } }), {
      ...BUDGET,
      unit: 'tokens',
    })
    renderWithClient(<SetupSection />)

    await userEvent.click(
      await screen.findByRole('switch', { name: 'Master switch' })
    )

    expect(
      await screen.findByText(
        'Scheduled checks start: quick checks spend at most 1 USD a day. After turning this on, audits run every day and use at most 500,000 tokens (audits) + 200,000 tokens (references) a day.'
      )
    ).toBeVisible()
  })

  it('shows the data-key fix while the data key is missing', async () => {
    serve(
      setupStatus({
        data_key: {
          ok: false,
          source: '',
          error: { key: 'Fingerprint data key is not configured' },
        },
        next_step: 'data_key',
      })
    )
    renderWithClient(<SetupSection />)

    await screen.findByText('openssl rand -hex 32')
    expect(
      within(step('data_key')).getByText(/The data key is not set/)
    ).toBeVisible()
    expect(
      within(step('log_keys')).getByText('Set the data key first')
    ).toBeVisible()
  })
})
