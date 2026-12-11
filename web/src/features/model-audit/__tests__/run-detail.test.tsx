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

import { RunDetailDialog } from '../components/run-detail-dialog'
import type { AuditRecord, Run } from '../types'
import {
  ADMIN,
  auditTarget,
  mockApi,
  ok,
  renderWithClient,
  run,
} from './fixtures'

const RELAY_NOTICE =
  'Reference only: this name goes through a relay that adds its own prompts. The result compares the relay with the official model.'

const AUDIT: AuditRecord = {
  version: 'audit-record-v1',
  protocol: 'openai_chat',
  modes: { l1: 'flag_only', lineup: 'advisory', l0: 'flag_only' },
  requests: {
    planned: 378,
    sent: 378,
    answered: 371,
    invalid: 44,
    failed: 7,
    failure_classes: { upstream_error: 7 },
    invalid_reasons: { format: 40, finish_length: 4 },
  },
  l1: {
    mode: 'flag_only',
    result: {
      outcome: 'hidden_prompt',
      delta: 412,
      compatible: [],
      invalid: 0,
      compared: 18,
    },
  },
  kbf: {
    batch_id: 'k1',
    result: {
      n: 96,
      k: 31,
      invalid: 24,
      invalid_rate: 0.2,
      p: 0.03,
      inconclusive: false,
    },
  },
  fc: {
    batch_id: 'f1',
    result: {
      p: 0.00002,
      questions: 16,
      untested: [],
      notes: {},
      inconclusive: false,
    },
  },
  decision: {
    result: 'REJECT',
    p_audit: 0.0004,
    hard_evidence: [],
    valid_layers: 2,
    reason: 'p_audit_below_alpha',
  },
  skipped: { lineup: 'no_lineup_pool' },
  stop: '',
  notes: [],
}

function serve(shown: Run, relay = false) {
  return mockApi({
    get: {
      [`${ADMIN}/runs/${shown.id}`]: () => ok(shown),
      [`${ADMIN}/audit-targets`]: () => ok([auditTarget({ relay })]),
    },
    post: {
      [`${ADMIN}/runs/${shown.id}/cancel`]: () => ok({ run_id: shown.id }),
      [`${ADMIN}/runs/${shown.id}/resume`]: () => ok({ run_id: shown.id }),
    },
  })
}

function renderDetail(id: number) {
  renderWithClient(<RunDetailDialog runId={id} onOpenChange={vi.fn()} />)
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('audit runs', () => {
  it('shows the layers, purity flags and the channel runs of an audit', async () => {
    serve(
      run({
        audit: AUDIT,
        purity_flags: [{ name: 'hidden_prompt', value: 412, source: 'audit' }],
        channel_runs: [
          {
            channel_id: 12,
            channel_name: 'kiro-a',
            run_id: 815,
            trigger: 'reject',
            status: 'succeeded',
            result: 'REJECT',
            decision_reason: 'p_audit_below_alpha',
            p_audit: 0.001,
            kbf_p: 0.2,
            fc_p: 0.0003,
            l1_outcome: 'hidden_prompt',
            purity_flags: ['hidden_prompt'],
            scheduled_at: 1765400100,
            finished_at: 1765401300,
          },
        ],
      })
    )
    renderDetail(812)

    const layers = await screen.findByRole('row', { name: /^L1/ })
    expect(within(layers).getByText('Hidden prompt')).toBeVisible()
    expect(screen.getByRole('row', { name: /^KBF/ })).toBeVisible()
    expect(screen.getByRole('row', { name: /^FC/ })).toBeVisible()
    expect(screen.getByText('Hidden prompt (412)')).toBeVisible()
    expect(screen.getByText('LINEUP: No LINEUP pool')).toBeVisible()
    expect(screen.getByText('Upstream error: 7')).toBeVisible()
    expect(screen.getByRole('cell', { name: 'kiro-a #12' })).toBeVisible()
  })

  it('shows the substitution range of an unattributed run without marking it invalid', async () => {
    serve(
      run({
        audit: AUDIT,
        mix_estimate: {
          eps_min: 0.1,
          eps_max: 0.4,
          lo: 0.05,
          hi: 0.6,
          g1_source: 'envelope',
          n: 96,
          r_bar: 0.3,
        },
      })
    )
    renderDetail(812)

    expect(await screen.findByText('0.1–0.4 (0.05–0.6)')).toBeVisible()
  })

  it('shows the substitution estimate of an attributed run with its model', async () => {
    serve(
      run({
        audit: AUDIT,
        mix_estimate: {
          eps: 0.42,
          lo: 0.18,
          hi: 0.66,
          g1_source: 'attributed',
          model: 'gemini-3.8-flash-lite',
          n: 96,
          r_bar: 0.31,
        },
      })
    )
    renderDetail(812)

    expect(
      await screen.findByText('0.42 (0.18–0.66) · gemini-3.8-flash-lite')
    ).toBeVisible()
  })

  it('labels the failure classes the runner records for its own failures', async () => {
    serve(
      run({
        audit: {
          ...AUDIT,
          requests: {
            ...AUDIT.requests,
            failure_classes: { interrupted: 2, internal: 1 },
          },
        },
        progress: { stopped: 'internal_error', stop_class: 'internal' },
      })
    )
    renderDetail(812)

    expect(
      await screen.findByText('Interrupted: 2, Internal error: 1')
    ).toBeVisible()
    expect(screen.getByText('Stop class: Internal error')).toBeVisible()
  })

  it('marks the run of a relay name as reference only', async () => {
    serve(run({ audit: AUDIT }), true)
    renderDetail(812)

    expect(await screen.findByText(RELAY_NOTICE)).toBeVisible()
  })

  it('explains a stopped run with its stop, failure class and HTTP status', async () => {
    serve(
      run({
        status: 'failed',
        result: '',
        decision_reason: 'audit_stopped',
        error: 'upstream answered 403 Forbidden',
        progress: {
          stopped: 'audit_stopped',
          stop_class: 'account_forbidden',
          stop_status: 403,
        },
        audit: { ...AUDIT, stop: 'audit_stopped' },
      })
    )
    renderDetail(812)

    expect(
      await screen.findByRole('heading', { name: 'Why it ended' })
    ).toBeVisible()
    expect(screen.getByText('Stopped: Audit stopped')).toBeVisible()
    expect(screen.getByText('Stop class: Forbidden (403)')).toBeVisible()
    expect(screen.getByText('HTTP status: 403')).toBeVisible()
    expect(screen.getByText('upstream answered 403 Forbidden')).toBeVisible()
  })

  it('asks before cancelling a running audit', async () => {
    const api = serve(
      run({ status: 'running', result: '', decision_reason: '' })
    )
    renderDetail(812)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Cancel run' })
    )
    const dialog = await screen.findByRole('alertdialog', {
      name: 'Cancel run',
    })
    expect(within(dialog).getByText('Cancel this run?')).toBeVisible()
    expect(api.post).not.toHaveBeenCalled()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/runs/812/cancel`, {})
    )
  })
})

describe('registration runs', () => {
  const failed = run({
    id: 900,
    kind: 'baseline',
    status: 'failed',
    result: '',
    decision_reason: '',
    audit_target_id: 0,
    progress: {
      current: '',
      completed: ['l1'],
      requests: 20,
      steps: [
        {
          name: 'l1',
          requests: 20,
          input_tokens: 1000,
          output_tokens: 100,
          cost_usd: 0.5,
        },
      ],
      error_message: {
        key: 'The registration budget of {{max}} USD is exhausted',
        params: { max: 20 },
      },
    },
  })

  it('shows the translated error message of a failed registration', async () => {
    serve(failed)
    renderDetail(900)

    expect(
      await screen.findByText('The registration budget of 20 USD is exhausted')
    ).toBeVisible()
    expect(screen.getByRole('cell', { name: 'L1 token counts' })).toBeVisible()
  })

  it('labels the numbered steps of a running registration and shows an unknown step code as is', async () => {
    const step = (name: string) => ({
      name,
      requests: 1,
      input_tokens: 10,
      output_tokens: 1,
      cost_usd: 0.01,
    })
    serve(
      run({
        id: 901,
        kind: 'baseline',
        status: 'running',
        result: '',
        decision_reason: '',
        audit_target_id: 0,
        progress: {
          current: 'kbf_r02_stability',
          requests: 5,
          steps: [
            step('l1_disc_12'),
            step('kbf_r01_generate'),
            step('kbf_subst_disc_12_3'),
            step('fc_q004'),
            step('step_from_a_newer_server'),
          ],
        },
      })
    )
    renderDetail(901)

    expect(await screen.findByText('KBF round 2: stability')).toBeVisible()
    for (const label of [
      'L1 token counts: discriminator 12',
      'KBF round 1: question generation',
      'KBF substitution: discriminator 12, pass 3',
      'FC question 4',
      'step_from_a_newer_server',
    ]) {
      expect(screen.getByRole('cell', { name: label })).toBeVisible()
    }
  })

  it('asks before resuming a failed registration', async () => {
    const api = serve(failed)
    renderDetail(900)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Resume registration' })
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText(
        'Resume this registration? It continues to spend the registration budget.'
      )
    ).toBeVisible()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Continue' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/runs/900/resume`, {})
    )
  })
})
