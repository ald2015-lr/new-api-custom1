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

import { QuickSetupDialog } from '../components/quick-setup-dialog'
import { RegistrationQueue } from '../components/registration-queue'
import type {
  ApplySetupResult,
  ProposeResult,
  RegistrationPlan,
  RegistrationQueueEntry,
  SetupProposal,
} from '../types'
import {
  ADMIN,
  mockApi,
  ok,
  plan,
  reference,
  refused,
  renderWithClient,
} from './fixtures'

function proposal(overrides: Partial<SetupProposal> = {}): SetupProposal {
  return {
    model_key: 'gemini-3.8-flash',
    vendor: 'google',
    names: ['[按次]gemini-3.8-flash', '[Build]gemini-3.8-flash'],
    evidence: ['line_tag'],
    source_type: 'openrouter',
    source_reason: 'no_official_key',
    key_configured: true,
    upstream_model: 'google/gemini-3.8-flash',
    provider_only: ['google-ai-studio'],
    provider_ok: true,
    prices: { input_per_m: 0.3, output_per_m: 2.5, known: true },
    reference: { id: 0, exists: false, key_source: 'vendor' },
    discriminator: {
      model_key: 'gemini-3.5-flash-lite',
      upstream_model: 'google/gemini-3.5-flash-lite',
      prices: { input_per_m: 0.1, output_per_m: 0.4, known: true },
      reference_id: 0,
      exists: false,
      rule: 'flash_to_flash_lite',
    },
    baseline: null,
    blockers: [],
    notes: [],
    ...overrides,
  }
}

function proposed(proposals: SetupProposal[]): ProposeResult {
  return {
    catalog: { available: true, fetched_at: 1765400000, error: null },
    data_key_ok: true,
    proposals,
    skipped: [],
  }
}

function applied(
  applyPlan: RegistrationPlan | null,
  overrides: Partial<ApplySetupResult> = {}
): ApplySetupResult {
  return {
    reference: { ...reference(), created: true, changed: false },
    discriminator: { ...reference({ id: 4 }), created: true },
    targets: [],
    skipped_names: [],
    baseline: null,
    plan: applyPlan,
    plan_error: null,
    ...overrides,
  }
}

type Routes = Parameters<typeof mockApi>[0]

function serve(result: ProposeResult, post: NonNullable<Routes['post']> = {}) {
  return mockApi({
    post: {
      [`${ADMIN}/quick-setup/propose`]: () => ok(result),
      ...post,
    },
  })
}

function renderDialog(onOpenSection = vi.fn()) {
  renderWithClient(
    <QuickSetupDialog
      names={['[按次]gemini-3.8-flash', '[Build]gemini-3.8-flash']}
      onOpenChange={vi.fn()}
      onOpenSection={onOpenSection}
    />
  )
  return onOpenSection
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('one-click setup', () => {
  it('proposes the real model, its source and the comparison model', async () => {
    serve(proposed([proposal()]))
    renderDialog()

    expect(
      await screen.findByText('Real model: gemini-3.8-flash (Google)')
    ).toBeVisible()
    expect(
      screen.getByText(
        'Uses OpenRouter, because there is no Google official key'
      )
    ).toBeVisible()
    expect(screen.getByText('gemini-3.5-flash-lite')).toBeVisible()
  })

  it('offers to add a key when the source has none', async () => {
    serve(proposed([proposal({ blockers: ['no_key'] })]))
    const onOpenSection = renderDialog()

    await userEvent.click(
      await screen.findByRole('button', { name: 'Go to Vendor keys' })
    )

    expect(onOpenSection).toHaveBeenCalledWith('keys')
    expect(
      screen.getByRole('button', { name: 'Prepare and estimate the cost' })
    ).toBeDisabled()
  })

  it('unblocks a model with an unknown price once prices are entered by hand', async () => {
    const api = serve(
      proposed([
        proposal({
          blockers: ['price_unknown'],
          prices: { input_per_m: 0, output_per_m: 0, known: false },
        }),
      ]),
      { [`${ADMIN}/quick-setup/apply`]: () => ok(applied(plan())) }
    )
    renderDialog()
    const blocker = await screen.findByText('The price is unknown', {
      selector: 'span',
    })
    const prepare = screen.getByRole('button', {
      name: 'Prepare and estimate the cost',
    })
    expect(prepare).toBeDisabled()

    await userEvent.click(
      within(blocker.parentElement as HTMLElement).getByRole('button', {
        name: 'Enter by hand',
      })
    )
    for (const [name, value] of [
      ['Input price per million tokens (USD)', '0.3'],
      ['Output price per million tokens (USD)', '2.5'],
    ]) {
      const field = screen.getByRole('spinbutton', { name })
      await userEvent.clear(field)
      await userEvent.type(field, value)
    }
    await userEvent.click(prepare)

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-setup/apply`,
        expect.objectContaining({
          model_key: 'gemini-3.8-flash',
          price_input_per_m: 0.3,
          price_output_per_m: 2.5,
          names: ['[按次]gemini-3.8-flash', '[Build]gemini-3.8-flash'],
        })
      )
    )
  })

  it('fills the model id and prices from an OpenRouter catalog search', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/catalog/models`]: () =>
          ok({
            available: true,
            fetched_at: 1765400000,
            error: null,
            items: [
              {
                id: 'google/gemini-3.8-flash-001',
                name: 'Google: Gemini 3.8 Flash',
                vendor: 'google',
                input_per_m: 0.3,
                output_per_m: 2.5,
                request_usd: 0,
                context_length: 1048576,
                created: 1764000000,
              },
            ],
          }),
      },
      post: {
        [`${ADMIN}/quick-setup/propose`]: () =>
          ok(proposed([proposal({ blockers: ['model_not_found'] })])),
        [`${ADMIN}/quick-setup/apply`]: () => ok(applied(plan())),
      },
    })
    renderDialog()
    await screen.findByText('Real model: gemini-3.8-flash (Google)')

    await userEvent.click(
      screen.getAllByRole('button', { name: 'Enter by hand' })[0]
    )
    await userEvent.type(
      screen.getByRole('textbox', { name: 'Search OpenRouter models' }),
      'flash'
    )
    await userEvent.click(
      await screen.findByRole('button', { name: 'Use for this model' })
    )
    expect(api.get).toHaveBeenCalledWith(`${ADMIN}/catalog/models`, {
      params: { limit: 20, q: 'flash', vendor: 'google' },
    })
    expect(screen.getByRole('textbox', { name: 'Model id' })).toHaveValue(
      'google/gemini-3.8-flash-001'
    )
    await userEvent.click(
      screen.getByRole('button', { name: 'Prepare and estimate the cost' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-setup/apply`,
        expect.objectContaining({
          upstream_model: 'google/gemini-3.8-flash-001',
          price_input_per_m: 0.3,
          price_output_per_m: 2.5,
        })
      )
    )
  })

  it('raises the cap of a plan over it and plans again', async () => {
    const api = serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(applied(plan({ cost_usd: 30, max_usd: 20, fc_batches_max: 3 }))),
      [`${ADMIN}/references/5/plan`]: () =>
        ok(plan({ cost_usd: 30, max_usd: 39, fc_batches_max: 3 })),
    })
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare and estimate the cost',
      })
    )
    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Raise the cap to $39.00 and plan again',
      })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/references/5/plan`, {
        options: { max_usd: 39, fc_questions: 16 },
      })
    )
    expect(
      await screen.findByText('Registration costs about $30.00 (cap $39.00)')
    ).toBeVisible()
  })

  it('needs no registration for a model with a usable baseline', async () => {
    serve(proposed([proposal({ notes: ['baseline_fresh'] })]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(
          applied(null, { baseline: { id: 41, status: 'active', fresh: true } })
        ),
    })
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare and estimate the cost',
      })
    )

    expect(
      await screen.findByText(
        'This model already has a usable baseline; no registration is needed'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Start registration' })
    ).toBeDisabled()
  })

  it('confirms two models once with their total and registers them in one request', async () => {
    const flashPlan = plan({ fc_batches_max: 3 })
    const proPlan = plan({
      reference_id: 6,
      model_key: 'gemini-3.8-pro',
      cost_usd: 7,
      hash: 'b'.repeat(64),
      fc_batches_max: 3,
    })
    const api = serve(
      proposed([
        proposal(),
        proposal({
          model_key: 'gemini-3.8-pro',
          names: ['[按次]gemini-3.8-pro'],
        }),
      ]),
      {
        [`${ADMIN}/quick-setup/apply`]: ({ body }) =>
          ok(
            applied(
              (body as { model_key: string }).model_key === 'gemini-3.8-pro'
                ? proPlan
                : flashPlan
            )
          ),
        [`${ADMIN}/quick-setup/register`]: () =>
          ok({ started: { reference_id: 5, run_id: 900 }, queued: [1] }),
      }
    )
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare all and estimate the cost',
      })
    )
    await screen.findByText('Estimated total: $12.00')
    await userEvent.click(
      screen.getByRole('button', { name: 'Start registration' })
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText('Register 2 models, about $12.00 in total')
    ).toBeVisible()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/quick-setup/register`, {
        items: [
          {
            reference_id: 5,
            plan_hash: flashPlan.hash,
            options: flashPlan.options,
          },
          {
            reference_id: 6,
            plan_hash: proPlan.hash,
            options: proPlan.options,
          },
        ],
        confirm_total_usd: 12,
      })
    )
    expect(
      await screen.findByText(
        'The first registration started; 1 more are queued and start one after another. When they finish, come back to the overview and click "Enable all".'
      )
    ).toBeVisible()
  })

  it('shows the new plans when the estimate changed and asks again', async () => {
    serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(applied(plan({ fc_batches_max: 3 }))),
      [`${ADMIN}/quick-setup/register`]: () =>
        refused(
          'The estimate has changed, please review it again',
          {},
          {
            plans: [
              plan({ cost_usd: 6.5, hash: 'c'.repeat(64), fc_batches_max: 3 }),
            ],
          }
        ),
    })
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare and estimate the cost',
      })
    )
    await userEvent.click(
      await screen.findByRole('button', { name: 'Start registration' })
    )
    await userEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )

    expect(
      await screen.findByText('Registration costs about $6.50 (cap $20.00)')
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Start registration' })
    ).toBeEnabled()
  })
})

function queueEntry(
  overrides: Partial<RegistrationQueueEntry> = {}
): RegistrationQueueEntry {
  return {
    id: 1,
    reference_id: 6,
    model_key: 'gemini-3.8-pro',
    source_type: 'openrouter',
    plan_hash: 'b'.repeat(64),
    confirmed_usd: 7,
    status: 'queued',
    queued_at: 1765400000,
    run_id: 0,
    error: null,
    updated_at: 1765400000,
    ...overrides,
  }
}

describe('registration queue', () => {
  it('lists queued and dropped registrations with the reason of a dropped one', async () => {
    mockApi({
      get: {
        [`${ADMIN}/registration-queue`]: () =>
          ok([
            queueEntry(),
            queueEntry({
              id: 2,
              model_key: 'claude-opus-4.7',
              status: 'dropped',
              error: {
                key: 'The estimate has changed, please review it again',
              },
            }),
          ]),
      },
    })
    const onEstimateAgain = vi.fn()
    renderWithClient(<RegistrationQueue onEstimateAgain={onEstimateAgain} />)

    expect(await screen.findByText('gemini-3.8-pro')).toBeVisible()
    expect(
      screen.getByText('The estimate has changed, please review it again')
    ).toBeVisible()
    await userEvent.click(
      screen.getByRole('button', { name: 'Estimate again' })
    )
    expect(onEstimateAgain).toHaveBeenCalledWith(
      expect.objectContaining({ id: 2 })
    )
  })

  it('removes a queued registration after confirmation', async () => {
    const api = mockApi({
      get: { [`${ADMIN}/registration-queue`]: () => ok([queueEntry()]) },
      delete: { [`${ADMIN}/registration-queue/1`]: () => ok(null) },
    })
    renderWithClient(<RegistrationQueue onEstimateAgain={vi.fn()} />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Remove from the queue' })
    )
    const dialog = await screen.findByRole('alertdialog')
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.delete).toHaveBeenCalledWith(`${ADMIN}/registration-queue/1`)
    )
  })
})
