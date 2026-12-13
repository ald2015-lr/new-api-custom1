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
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { PendingEnableBanner } from '../components/pending-enable-banner'
import type { AdminOverview, AuditTarget } from '../types'
import { ADMIN, auditTarget, mockApi, ok, renderWithClient } from './fixtures'

function overview(
  counts: {
    pending?: number
    ready?: number
    queued?: number
    dropped?: number
  },
  enabled = false
): AdminOverview {
  return {
    enabled,
    public_log_enabled: false,
    budget_unit: 'usd',
    budget_today: [],
    warnings: [],
    targets: {
      enabled: 3,
      without_active_account: 0,
      pending_enable: counts.pending ?? 0,
      ready_to_enable: counts.ready ?? 0,
    },
    registration_queue: {
      queued: counts.queued ?? 0,
      dropped_recently: counts.dropped ?? 0,
    },
  }
}

function renderBanner(
  value: AdminOverview,
  targets: AuditTarget[] = [],
  onPrepare = vi.fn()
) {
  renderWithClient(
    <PendingEnableBanner
      overview={value}
      targets={targets}
      onPrepare={onPrepare}
    />
  )
  return onPrepare
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('names waiting to be enabled', () => {
  it('counts the deep comparison names that are ready and the ones still waiting', () => {
    mockApi({})
    renderBanner(overview({ pending: 5, ready: 2 }))

    expect(
      screen.getByText('Deep comparison: 2 names are ready to start')
    ).toBeVisible()
    expect(
      screen.getByText(
        '3 names with deep comparison are waiting for a baseline'
      )
    ).toBeVisible()
  })

  it('enables every ready name with one request and lists the failures', async () => {
    const api = mockApi({
      post: {
        [`${ADMIN}/audit-targets/enable-ready`]: () =>
          ok({
            enabled: [5],
            failed: [
              {
                id: 9,
                public_name: '[Build]gemini-3.8-flash',
                error: {
                  key: 'Model {{model}} has no baseline that can be audited',
                  params: { model: 'gemini-3.8-flash' },
                },
              },
            ],
          }),
      },
    })
    renderBanner(overview({ pending: 2, ready: 2 }))

    await userEvent.click(screen.getByRole('button', { name: 'Enable all' }))

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/audit-targets/enable-ready`,
        {}
      )
    )
    expect(
      await screen.findByText(
        /Model gemini-3\.8-flash has no baseline that can be audited/
      )
    ).toHaveTextContent(
      '[Build]gemini-3.8-flash: Model gemini-3.8-flash has no baseline that can be audited'
    )
  })

  it('says that daily audits start when audits are on', () => {
    mockApi({})
    renderBanner(overview({ pending: 1, ready: 1 }, true))

    expect(
      screen.getByText(
        'Daily audits start after enabling, within the daily audit cap'
      )
    ).toBeVisible()
  })

  it('shows nothing when no name waits and nothing is queued', () => {
    mockApi({})
    const { container } = renderWithClient(
      <PendingEnableBanner
        overview={overview({})}
        targets={[]}
        onPrepare={vi.fn()}
      />
    )

    expect(container).toBeEmptyDOMElement()
  })

  it('offers one-click setup for the names still waiting for their baseline', async () => {
    mockApi({})
    const onPrepare = renderBanner(overview({ pending: 2, ready: 1 }), [
      auditTarget({
        id: 8,
        public_name: '[按次]gemini-3.8-flash',
        enabled: false,
        pending_enable: true,
        ready: true,
      }),
      auditTarget({
        id: 9,
        public_name: '[Build]gemini-3.8-flash',
        enabled: false,
        pending_enable: true,
        ready: false,
      }),
      auditTarget({ id: 10, public_name: 'gemini-3.8-flash' }),
    ])

    await userEvent.click(
      screen.getByRole('button', { name: 'Prepare baselines in one click' })
    )

    expect(onPrepare).toHaveBeenCalledWith({
      names: ['[Build]gemini-3.8-flash'],
      auditGroup: '',
    })
  })

  it('offers one-click setup per audit group when the waiting names are in several groups', async () => {
    mockApi({})
    const waiting = { enabled: false, pending_enable: true, ready: false }
    const onPrepare = renderBanner(overview({ pending: 3 }), [
      auditTarget({ id: 8, public_name: '[按次]gemini-3.8-flash', ...waiting }),
      auditTarget({
        id: 9,
        public_name: '[vip]gemini-3.8-flash',
        audit_group: 'vip',
        ...waiting,
      }),
      auditTarget({
        id: 10,
        public_name: '[Build]gemini-3.8-flash',
        ...waiting,
      }),
    ])

    await userEvent.click(
      screen.getByRole('button', {
        name: 'Prepare baselines in one click: group vip',
      })
    )

    expect(onPrepare).toHaveBeenCalledWith({
      names: ['[vip]gemini-3.8-flash'],
      auditGroup: 'vip',
    })
    expect(
      screen.getByRole('button', {
        name: 'Prepare baselines in one click: group default',
      })
    ).toBeVisible()
  })

  it('reports queued registrations and reads the queue only when asked to estimate dropped ones again', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/registration-queue`]: () =>
          ok([
            {
              id: 3,
              reference_id: 12,
              model_key: 'gemini-3.8-flash',
              source_type: 'openrouter',
              plan_hash: 'h',
              confirmed_usd: 4,
              status: 'dropped',
              queued_at: 1765400000,
              run_id: 0,
              error: {
                key: 'The estimate has changed, please review it again',
              },
              updated_at: 1765400000,
            },
          ]),
      },
    })
    const onPrepare = renderBanner(overview({ queued: 2, dropped: 1 }), [
      auditTarget({ public_name: '[Build]gemini-3.8-flash' }),
    ])

    expect(
      screen.getByText(
        '2 models are queued for registration and start one after another'
      )
    ).toBeVisible()
    // The Overview's first load stays at its own requests: no queue read.
    expect(api.get).not.toHaveBeenCalled()
    await userEvent.click(
      screen.getByRole('button', { name: 'Estimate again' })
    )

    await waitFor(() =>
      expect(onPrepare).toHaveBeenCalledWith({
        names: ['[Build]gemini-3.8-flash'],
        auditGroup: '',
      })
    )
    expect(api.get).toHaveBeenCalledWith(`${ADMIN}/registration-queue`, {
      params: { fresh: 1 },
    })
  })
})
