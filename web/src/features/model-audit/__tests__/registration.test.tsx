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

import { RegistrationDialog } from '../components/registration-dialog'
import type { RegistrationOptions, RegistrationPlan } from '../types'
import {
  ADMIN,
  auditTarget,
  mockApi,
  ok,
  plan,
  reference,
  refused,
  renderWithClient,
  run,
} from './fixtures'

const PLAN_URL = `${ADMIN}/references/5/plan`
const REGISTER_URL = `${ADMIN}/references/5/register`
const QUESTIONS_PER_BATCH = 16

type ServeOptions = {
  /** The estimate of a plan for these options (cost 5 by default). */
  costFor?: (options: RegistrationOptions) => number
  register?: () => unknown
  /** The answer of GET /runs/900 instead of the running registration. */
  readRun?: () => unknown
}

// A run names its steps per question and round, so it completes more steps
// than the plan lists: 15 of the plan's 60 requests are done.
const RUNNING = run({
  id: 900,
  kind: 'baseline',
  status: 'running',
  result: '',
  decision_reason: '',
  progress: {
    current: 'fc_q004',
    completed: ['fc_generate', 'fc_q001', 'fc_q002', 'fc_q003'],
    requests: 15,
  },
})

/**
 * A fake server: the defaults plan (empty options) answers the method's FC
 * batch size and cap; any other plan echoes its options with the FC
 * batches they yield.
 */
function serve(serveOptions: ServeOptions = {}) {
  return mockApi({
    get: {
      [`${ADMIN}/baselines`]: () =>
        ok({ page: 1, page_size: 100, total: 0, items: [] }),
      [`${ADMIN}/runs/900`]: serveOptions.readRun ?? (() => ok(RUNNING)),
    },
    post: {
      [PLAN_URL]: ({ body }) => {
        const options = (body as { options: RegistrationOptions }).options
        if (!options.fc_questions) return ok(plan())
        return ok(
          plan({
            options,
            max_usd: options.max_usd ?? 20,
            cost_usd: serveOptions.costFor?.(options) ?? 5,
            fc_batches_max: Math.floor(
              options.fc_questions / QUESTIONS_PER_BATCH
            ),
            hash: `${options.fc_questions}`.padStart(64, '0'),
          })
        )
      },
      [REGISTER_URL]:
        serveOptions.register ??
        (() => ok({ run_id: 900, task_id: 't', status: 'queued' })),
    },
  })
}

function renderDialog(names = 0) {
  const targets = Array.from({ length: names }, (_, index) =>
    auditTarget({ id: index + 1, public_name: `[L${index}]gemini-3.8-flash` })
  )
  renderWithClient(
    <RegistrationDialog
      reference={reference()}
      targets={targets}
      onOpenChange={vi.fn()}
    />
  )
}

function planCalls(api: ReturnType<typeof serve>) {
  return api.post.mock.calls
    .filter(([url]) => url === PLAN_URL)
    .map(([, body]) => (body as { options: RegistrationOptions }).options)
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('registration options', () => {
  it('plans two FC batches for one site name and three for two', async () => {
    const api = serve()
    renderDialog()
    const names = await screen.findByRole('spinbutton', {
      name: 'How many site names will use this model?',
    })
    expect(names).toHaveValue(1)
    await waitFor(() =>
      expect(planCalls(api)).toContainEqual({ fc_questions: 32, max_usd: 20 })
    )

    await userEvent.clear(names)
    await userEvent.type(names, '2')

    await waitFor(() =>
      expect(planCalls(api)).toContainEqual({ fc_questions: 48, max_usd: 20 })
    )
  })

  it('defaults the names count to the site names already sharing the model', async () => {
    serve()
    renderDialog(3)

    expect(
      await screen.findByRole('spinbutton', {
        name: 'How many site names will use this model?',
      })
    ).toHaveValue(3)
  })
})

describe('starting a registration', () => {
  it('refuses a names count below one without planning it', async () => {
    const api = serve()
    renderDialog()
    const names = await screen.findByRole('spinbutton', {
      name: 'How many site names will use this model?',
    })
    expect(await screen.findByText('Expected FC batches: 2')).toBeVisible()

    await userEvent.clear(names)
    await userEvent.type(names, '0')

    expect(
      await screen.findByText('Enter a whole number of at least 1')
    ).toBeVisible()
    expect(planCalls(api).map((options) => options.fc_questions)).not.toContain(
      0
    )
  })

  it('blocks a plan with one FC batch and says why', async () => {
    mockApi({
      get: {
        [`${ADMIN}/baselines`]: () =>
          ok({ page: 1, page_size: 100, total: 0, items: [] }),
      },
      post: { [PLAN_URL]: () => ok(plan({ fc_batches_max: 1 })) },
    })
    renderDialog()

    expect(
      await screen.findByText(
        'Audits need at least two FC batches. Raise FC questions.'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Start registration' })
    ).toBeDisabled()
  })

  it('blocks an estimate above the cap and plans again with a raised cap', async () => {
    const api = serve({
      costFor: (options) => ((options.max_usd ?? 0) < 30 ? 30 : 31),
    })
    renderDialog()

    expect(
      await screen.findByText('The estimate exceeds the spending cap.')
    ).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Start registration' })
    ).toBeDisabled()

    await userEvent.click(
      screen.getByRole('button', {
        name: 'Raise the cap to $39.00 and plan again',
      })
    )

    await waitFor(() =>
      expect(planCalls(api)).toContainEqual({ fc_questions: 32, max_usd: 39 })
    )
    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: 'Start registration' })
      ).toBeEnabled()
    )
  })

  it('keeps the options when a plan is refused, so the option can be corrected', async () => {
    const refusal =
      'Registration option kbf_target_items must be between 20 and 5000'
    mockApi({
      get: {
        [`${ADMIN}/baselines`]: () =>
          ok({ page: 1, page_size: 100, total: 0, items: [] }),
      },
      post: {
        [PLAN_URL]: ({ body }) => {
          const options = (body as { options: RegistrationOptions }).options
          if (!options.fc_questions) return ok(plan())
          if ((options.kbf_target_items ?? 20) < 20) {
            return refused(
              'Registration option {{name}} must be between {{min}} and {{max}}',
              { name: 'kbf_target_items', min: 20, max: 5000 }
            )
          }
          return ok(plan({ options, fc_batches_max: 2 }))
        },
      },
    })
    renderDialog()
    const items = await screen.findByRole('spinbutton', {
      name: 'KBF target items',
    })

    await userEvent.type(items, '5')

    expect(await screen.findByText(refusal)).toBeVisible()
    expect(screen.getByRole('spinbutton', { name: 'KBF target items' })).toBe(
      items
    )

    await userEvent.type(items, '0')

    await waitFor(() =>
      expect(screen.queryByText(refusal)).not.toBeInTheDocument()
    )
    expect(items).toHaveValue(50)
    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: 'Start registration' })
      ).toBeEnabled()
    )
  })

  it('confirms, registers the shown plan and follows its progress', async () => {
    const api = serve()
    renderDialog()
    const start = await screen.findByRole('button', {
      name: 'Start registration',
    })
    await waitFor(() => expect(start).toBeEnabled())

    await userEvent.click(start)
    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText('Start registration? It spends up to $20.00.')
    ).toBeVisible()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(REGISTER_URL, {
        plan_hash: '32'.padStart(64, '0'),
        options: { fc_questions: 32, max_usd: 20 },
      })
    )
    const progress = await screen.findByRole('progressbar', {
      name: 'Registration progress',
    })
    expect(progress).toHaveAttribute('aria-valuenow', '25')
  })

  it('offers a retry when the progress cannot be read, and reads it again', async () => {
    const readRun = vi
      .fn()
      .mockReturnValueOnce(
        refused('Fingerprint run {{id}} was not found', { id: 900 })
      )
      .mockReturnValue(ok(RUNNING))
    serve({ readRun })
    renderDialog()
    const start = await screen.findByRole('button', {
      name: 'Start registration',
    })
    await waitFor(() => expect(start).toBeEnabled())
    await userEvent.click(start)
    await userEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )

    await userEvent.click(await screen.findByRole('button', { name: 'Retry' }))

    expect(
      await screen.findByRole('progressbar', { name: 'Registration progress' })
    ).toHaveAttribute('aria-valuenow', '25')
  })

  it('shows the new plan when the estimate changed and asks again', async () => {
    const changed: RegistrationPlan = plan({
      options: { fc_questions: 32, max_usd: 20 },
      cost_usd: 7.5,
      fc_batches_max: 2,
      hash: 'b'.repeat(64),
    })
    const register = vi
      .fn()
      .mockReturnValueOnce(
        refused('The estimate has changed, please review it again', {}, changed)
      )
      .mockReturnValue(ok({ run_id: 900, task_id: 't', status: 'queued' }))
    const api = serve({ register })
    renderDialog()
    const start = await screen.findByRole('button', {
      name: 'Start registration',
    })
    await waitFor(() => expect(start).toBeEnabled())

    await userEvent.click(start)
    await userEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )

    expect(await screen.findByText('$7.50 / $20.00')).toBeVisible()
    expect(register).toHaveBeenCalledTimes(1)
    await waitFor(() =>
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    )

    await userEvent.click(
      screen.getByRole('button', { name: 'Start registration' })
    )
    await userEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenLastCalledWith(REGISTER_URL, {
        plan_hash: 'b'.repeat(64),
        options: { fc_questions: 32, max_usd: 20 },
      })
    )
  })
})
