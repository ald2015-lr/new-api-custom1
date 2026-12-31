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
import { afterEach, describe, expect, it, vi } from 'vitest'

import { QuickSetupDialog } from '../components/quick-setup-dialog'
import { RegistrationQueue } from '../components/registration-queue'
import { EMPTY_EDITS, proposalBlocked } from '../lib/quick-setup'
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

  it('announces a single started registration without a queue count', async () => {
    const success = vi.spyOn(toast, 'success')
    serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(applied(plan({ fc_batches_max: 3 }))),
      [`${ADMIN}/quick-setup/register`]: () =>
        ok({ started: { reference_id: 5, run_id: 900 }, queued: [] }),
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

    await waitFor(() =>
      expect(success).toHaveBeenCalledWith('Registration started')
    )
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

describe('one-click setup at scale and after changes', () => {
  it('prepares a model whose blocker was fixed after the first preparation', async () => {
    const api = serve(
      proposed([
        proposal(),
        proposal({
          model_key: 'gemini-3.8-pro',
          names: ['[按次]gemini-3.8-pro'],
          blockers: ['price_unknown'],
          prices: { input_per_m: 0, output_per_m: 0, known: false },
        }),
      ]),
      {
        [`${ADMIN}/quick-setup/apply`]: () =>
          ok(applied(plan({ fc_batches_max: 3 }))),
      }
    )
    renderDialog()
    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare all and estimate the cost',
      })
    )
    await screen.findByRole('button', { name: 'Start registration' })

    const blocker = screen.getByText('The price is unknown', {
      selector: 'span',
    })
    await userEvent.click(
      within(blocker.parentElement as HTMLElement).getByRole('button', {
        name: 'Enter by hand',
      })
    )
    for (const [name, value] of [
      ['Input price per million tokens (USD)', '1.25'],
      ['Output price per million tokens (USD)', '10'],
    ]) {
      const field = screen.getByRole('spinbutton', { name })
      await userEvent.clear(field)
      await userEvent.type(field, value)
    }
    await userEvent.click(
      screen.getByRole('button', { name: 'Prepare and estimate the cost' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-setup/apply`,
        expect.objectContaining({
          model_key: 'gemini-3.8-pro',
          price_input_per_m: 1.25,
          price_output_per_m: 10,
        })
      )
    )
    // The model prepared first is not applied twice.
    expect(
      api.post.mock.calls.filter(
        ([url, body]) =>
          url === `${ADMIN}/quick-setup/apply` &&
          (body as { model_key: string }).model_key === 'gemini-3.8-flash'
      )
    ).toHaveLength(1)
  })

  it('puts the names it creates into the regular quick checks, the default audit', async () => {
    const api = serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () => ok(applied(plan())),
    })
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare and estimate the cost',
      })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/quick-setup/apply`,
        expect.objectContaining({ quick_check: true })
      )
    )
  })

  it('says every model waits its turn when another registration is running', async () => {
    serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(applied(plan({ fc_batches_max: 3 }))),
      [`${ADMIN}/quick-setup/register`]: () =>
        ok({ started: null, queued: [4] }),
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
      await screen.findByText(
        'Another registration is running, so these 1 models are queued and start one after another. When they finish, come back to the overview and click "Enable all".'
      )
    ).toBeVisible()
    expect(screen.queryByText(/The first registration started/)).toBeNull()
  })

  it('shows the new plans when the server reports a higher total', async () => {
    serve(proposed([proposal()]), {
      [`${ADMIN}/quick-setup/apply`]: () =>
        ok(applied(plan({ fc_batches_max: 3 }))),
      [`${ADMIN}/quick-setup/register`]: () =>
        refused(
          'The estimate changed to {{amount}} USD; confirm again',
          { amount: '6.50' },
          { plans: [plan({ cost_usd: 6.5, fc_batches_max: 3 })] }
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
  })

  it('proposes more than 50 names in requests of 50 and joins the names of one model', async () => {
    const names = Array.from(
      { length: 60 },
      (_, index) => `[线路${index}]gemini-3.8-flash`
    )
    const api = mockApi({
      post: {
        [`${ADMIN}/quick-setup/propose`]: ({ body }) =>
          ok(
            proposed([proposal({ names: (body as { names: string[] }).names })])
          ),
      },
    })
    renderWithClient(<QuickSetupDialog names={names} onOpenChange={vi.fn()} />)

    expect(
      await screen.findByText(names.join(', '), { selector: 'p' })
    ).toBeVisible()
    expect(
      api.post.mock.calls.map(
        ([, body]) => (body as { names: string[] }).names.length
      )
    ).toEqual([50, 10])
    expect(
      screen.getAllByText('Real model: gemini-3.8-flash (Google)')
    ).toHaveLength(1)
  })

  it('registers more than 20 models in requests of 20 after one confirmation', async () => {
    const keys = Array.from({ length: 21 }, (_, index) => `gemini-3.${index}`)
    const api = serve(
      proposed(keys.map((key) => proposal({ model_key: key, names: [key] }))),
      {
        [`${ADMIN}/quick-setup/apply`]: ({ body }) => {
          const key = (body as { model_key: string }).model_key
          return ok(
            applied(
              plan({
                reference_id: 100 + keys.indexOf(key),
                model_key: key,
                cost_usd: 1,
                fc_batches_max: 3,
              })
            )
          )
        },
        [`${ADMIN}/quick-setup/register`]: ({ body }) => {
          const items = (body as { items: unknown[] }).items
          return ok({
            started:
              items.length === 20 ? { reference_id: 100, run_id: 9 } : null,
            queued: items.slice(items.length === 20 ? 1 : 0).map((_, i) => i),
          })
        },
      }
    )
    renderDialog()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Prepare all and estimate the cost',
      })
    )
    await screen.findByText('Estimated total: $21.00')
    await userEvent.click(
      screen.getByRole('button', { name: 'Start registration' })
    )
    await userEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )

    await waitFor(() =>
      expect(
        api.post.mock.calls
          .filter(([url]) => url === `${ADMIN}/quick-setup/register`)
          .map(
            ([, body]) =>
              body as { items: unknown[]; confirm_total_usd: number }
          )
          .map((body) => [body.items.length, body.confirm_total_usd])
      ).toEqual([
        [20, 20],
        [1, 1],
      ])
    )
    expect(
      await screen.findByText(/The first registration started; 20 more/)
    ).toBeVisible()
  })
})

describe('proposal blockers', () => {
  it('keeps an unknown price blocked until the comparison model has a price too', () => {
    const unpriced = proposal({
      blockers: ['price_unknown'],
      prices: { input_per_m: 0, output_per_m: 0, known: false },
      discriminator: {
        model_key: 'gemini-3.5-flash-lite',
        upstream_model: 'google/gemini-3.5-flash-lite',
        prices: { input_per_m: 0, output_per_m: 0, known: false },
        reference_id: 0,
        exists: false,
        rule: 'flash_to_flash_lite',
      },
    })
    const modelPriced = { ...EMPTY_EDITS, priceInput: 0.3, priceOutput: 2.5 }

    expect(proposalBlocked(unpriced, modelPriced)).toEqual(['price_unknown'])
    expect(
      proposalBlocked(unpriced, {
        ...modelPriced,
        discriminatorModelKey: 'gemini-3.5-flash-lite',
        discriminatorUpstream: 'google/gemini-3.5-flash-lite',
        discriminatorPriceInput: 0.1,
        discriminatorPriceOutput: 0.4,
      })
    ).toEqual([])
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

  it('removes a dropped registration too, so it stops asking to be confirmed again', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/registration-queue`]: () =>
          ok([queueEntry({ id: 2, status: 'dropped' })]),
      },
      post: { [`${ADMIN}/registration-queue/2/delete`]: () => ok(null) },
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
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/registration-queue/2/delete`,
        {}
      )
    )
  })

  it('removes a queued registration after confirmation', async () => {
    const api = mockApi({
      get: { [`${ADMIN}/registration-queue`]: () => ok([queueEntry()]) },
      post: { [`${ADMIN}/registration-queue/1/delete`]: () => ok(null) },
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
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/registration-queue/1/delete`,
        {}
      )
    )
  })
})
