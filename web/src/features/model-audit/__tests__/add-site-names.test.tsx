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
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { AddSiteNamesDialog } from '../components/add-site-names-dialog'
import type {
  BulkTargetsResult,
  QuickCheckEstimate,
  SiteModelList,
  SiteModelName,
} from '../types'
import { ADMIN, mockApi, ok, refused, renderWithClient } from './fixtures'

const DAILY_LABEL = 'Include in regular quick checks'
const DEEP_LABEL = 'Also turn on deep comparison'
const RELAY_LABEL = 'These names go through relays that add hidden prompts'

function siteName(
  name: string,
  overrides: Partial<SiteModelName> = {}
): SiteModelName {
  return {
    name,
    auditable: true,
    not_auditable_reason: '',
    evidence: 'line_tag',
    channel_count: 1,
    channels: [],
    restricted: false,
    target: null,
    ...overrides,
  }
}

function siteModels(names: SiteModelName[], publicLog = false): SiteModelList {
  return {
    audit_group: 'default',
    total: names.length,
    built_at: 1765400000,
    groups: [
      {
        real_model: 'gemini-3.8-flash',
        vendor: 'google',
        baseline: null,
        reference_ids: [],
        names,
      },
    ],
    channel_names: {},
    public_log_enabled: publicLog,
  }
}

const ESTIMATE: QuickCheckEstimate = {
  items: [],
  total_requests_max: 24,
  total_usd: 0.6,
  unknown_price_names: 0,
  budget: {
    unit: 'usd',
    cap_usd: 1,
    cap_tokens: 300000,
    spent_today_usd: 0,
    reserved_today_usd: 0,
  },
  fits_today: true,
}

const NAMES = [
  siteName('[按次]gemini-3.8-flash'),
  siteName('[Build]gemini-3.8-flash'),
]

function serve(
  options: {
    list?: SiteModelList
    bulk?: () => unknown
    estimate?: QuickCheckEstimate
  } = {}
) {
  return mockApi({
    get: {
      [`${ADMIN}/site-models`]: () => ok(options.list ?? siteModels(NAMES)),
      '/api/option/': () => ok([]),
    },
    post: {
      [`${ADMIN}/quick-checks/estimate`]: () =>
        ok(options.estimate ?? ESTIMATE),
      [`${ADMIN}/audit-targets/bulk`]:
        options.bulk ??
        (() =>
          ok({
            created: [],
            skipped: [],
            enabled_count: 0,
            pending_count: 0,
          })),
    },
  })
}

function renderDialog() {
  const onPrepare = vi.fn()
  const onQuickCheck = vi.fn()
  renderWithClient(
    <AddSiteNamesDialog
      open
      onOpenChange={vi.fn()}
      onPrepare={onPrepare}
      onQuickCheck={onQuickCheck}
    />
  )
  return { onPrepare, onQuickCheck }
}

/** Opens Advanced and ticks deep comparison (off by default). */
async function turnOnDeep() {
  await userEvent.click(screen.getByRole('button', { name: 'Advanced' }))
  await userEvent.click(
    await screen.findByRole('checkbox', { name: DEEP_LABEL })
  )
}

async function selectAll() {
  await userEvent.click(
    await screen.findByRole('checkbox', {
      name: 'Select all names of gemini-3.8-flash',
    })
  )
}

let restoreSize: () => void = () => undefined
beforeEach(() => {
  const height = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'offsetHeight'
  )
  Object.defineProperty(HTMLElement.prototype, 'offsetHeight', {
    configurable: true,
    get: () => 400,
  })
  restoreSize = () => {
    if (height) {
      Object.defineProperty(HTMLElement.prototype, 'offsetHeight', height)
    }
  }
})

afterEach(() => {
  restoreSize()
  vi.restoreAllMocks()
})

describe('adding site names', () => {
  it('sends the selected and pasted names with the options in one bulk request', async () => {
    const api = serve()
    renderDialog()
    await selectAll()
    await userEvent.type(
      screen.getByRole('textbox', {
        name: 'Paste several names (one per line, or separated by commas)',
      }),
      'gpt-5, gpt-5'
    )
    await userEvent.click(
      screen.getByRole('button', { name: 'Add to selection' })
    )
    expect(
      screen.getByText('These names are not served by this site')
    ).toBeVisible()

    await userEvent.click(screen.getByRole('button', { name: 'Add 3' }))

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/audit-targets/bulk`, {
        names: ['[按次]gemini-3.8-flash', '[Build]gemini-3.8-flash', 'gpt-5'],
        audit_group: '',
        relay: false,
        quick_check: true,
        deep: false,
      })
    )
  })

  it('offers deep comparison only under Advanced, off by default, and relay only with it', async () => {
    serve()
    renderDialog()
    await selectAll()

    expect(screen.queryByRole('checkbox', { name: RELAY_LABEL })).toBeNull()
    await turnOnDeep()

    expect(screen.getByRole('checkbox', { name: DEEP_LABEL })).toBeChecked()
    expect(
      screen.getByRole('checkbox', { name: RELAY_LABEL })
    ).not.toBeChecked()
  })

  it('sends deep and relay when deep comparison is ticked', async () => {
    const api = serve()
    renderDialog()
    await selectAll()
    await turnOnDeep()
    await userEvent.click(screen.getByRole('checkbox', { name: RELAY_LABEL }))

    await userEvent.click(screen.getByRole('button', { name: 'Add 2' }))

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/audit-targets/bulk`,
        expect.objectContaining({ deep: true, relay: true, quick_check: true })
      )
    )
  })

  it('says which pasted names were left out because they are added already', async () => {
    serve({
      list: siteModels([
        siteName('[按次]gemini-3.8-flash', {
          target: {
            id: 5,
            enabled: true,
            pending_enable: false,
            quick_check: false,
          },
        }),
        siteName('[Build]gemini-3.8-flash'),
      ]),
    })
    renderDialog()
    await screen.findByText('[Build]gemini-3.8-flash')

    await userEvent.click(
      screen.getByRole('textbox', {
        name: 'Paste several names (one per line, or separated by commas)',
      })
    )
    await userEvent.paste('[按次]gemini-3.8-flash,[Build]gemini-3.8-flash')
    await userEvent.click(
      screen.getByRole('button', { name: 'Add to selection' })
    )

    expect(
      screen.getByText(
        '1 pasted names were left out: they are added already or cannot be audited'
      )
    ).toBeVisible()
    expect(screen.getByRole('button', { name: 'Add 1' })).toBeEnabled()
  })

  it('states the daily cost of the selection while daily quick checks are on', async () => {
    const api = serve()
    renderDialog()
    await selectAll()

    expect(
      await screen.findByText(
        "About $0.60 more per day (estimated at this site's prices; daily cap $1.00, names over the cap are skipped that day)"
      )
    ).toBeVisible()
    expect(api.post).toHaveBeenCalledWith(
      `${ADMIN}/quick-checks/estimate`,
      expect.objectContaining({
        names: ['[按次]gemini-3.8-flash', '[Build]gemini-3.8-flash'],
        path: 'site',
        daily: false,
      })
    )

    await userEvent.click(screen.getByRole('checkbox', { name: DAILY_LABEL }))

    expect(screen.queryByText(/more per day/)).not.toBeInTheDocument()
  })

  it('says that names without a price are left out of the daily cost', async () => {
    serve({ estimate: { ...ESTIMATE, total_usd: 0, unknown_price_names: 2 } })
    renderDialog()
    await selectAll()

    expect(
      await screen.findByText(
        /2 names have no price estimate, so they are not checked automatically/
      )
    ).toBeVisible()
  })

  it('warns about restricted names only while the public log is on', async () => {
    serve({
      list: siteModels(
        [siteName('[按次]gemini-3.8-flash', { restricted: true })],
        true
      ),
    })
    renderDialog()
    await selectAll()
    await turnOnDeep()

    expect(
      screen.getByText(
        'These names are open to some groups only; once audited they appear in the public log for good'
      )
    ).toBeVisible()
  })

  it('does not warn about restricted names without deep comparison: quick checks are never logged', async () => {
    serve({
      list: siteModels(
        [siteName('[按次]gemini-3.8-flash', { restricted: true })],
        true
      ),
    })
    renderDialog()
    await selectAll()

    expect(
      screen.queryByText(
        'These names are open to some groups only; once audited they appear in the public log for good'
      )
    ).not.toBeInTheDocument()
  })

  it('knows a name found by a server search past the list bound: served, and warned about when restricted', async () => {
    const base = { ...siteModels(NAMES, true), total: 6000 }
    const found = siteModels(
      [siteName('[far]gemini-3.8-flash', { restricted: true })],
      true
    )
    mockApi({
      get: {
        [`${ADMIN}/site-models`]: (request) =>
          ok((request.params as { q?: string } | undefined)?.q ? found : base),
        '/api/option/': () => ok([]),
      },
      post: { [`${ADMIN}/quick-checks/estimate`]: () => ok(ESTIMATE) },
    })
    renderDialog()
    await screen.findByRole('checkbox', {
      name: 'Select all names of gemini-3.8-flash',
    })

    await userEvent.type(
      screen.getByRole('textbox', { name: 'Search names or models' }),
      'far'
    )
    await userEvent.click(
      await screen.findByRole(
        'checkbox',
        { name: '[far]gemini-3.8-flash' },
        { timeout: 3000 }
      )
    )
    await turnOnDeep()

    expect(
      screen.getByText(
        'These names are open to some groups only; once audited they appear in the public log for good'
      )
    ).toBeVisible()
    expect(
      screen.queryByText('These names are not served by this site')
    ).not.toBeInTheDocument()
  })

  it('says that relay names start at one audit a day once the relay box is ticked', async () => {
    serve()
    renderDialog()
    const note =
      'Relay names start at one audit a day (each failed audit adds confirm audits); you can change it per name later.'
    await selectAll()
    await turnOnDeep()

    expect(screen.queryByText(note)).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('checkbox', { name: RELAY_LABEL }))
    expect(screen.getByText(note)).toBeVisible()
  })

  it('does not warn about restricted names while the public log is off', async () => {
    serve({
      list: siteModels([
        siteName('[按次]gemini-3.8-flash', { restricted: true }),
      ]),
    })
    renderDialog()
    await selectAll()

    expect(
      screen.queryByText(
        'These names are open to some groups only; once audited they appear in the public log for good'
      )
    ).not.toBeInTheDocument()
  })

  it('lists fifty added names and counts the rest after a large add', async () => {
    const created = Array.from({ length: 60 }, (_, i) => ({
      id: 100 + i,
      public_name: `[线路${i}]gemini-3.8-flash`,
      enabled: false,
      pending_enable: true,
      baseline_model_key: 'gemini-3.8-flash',
    }))
    serve({
      bulk: () =>
        ok({ created, skipped: [], enabled_count: 0, pending_count: 60 }),
    })
    renderDialog()
    await selectAll()
    await userEvent.click(screen.getByRole('button', { name: 'Add 2' }))

    expect(await screen.findByText('and 10 more')).toBeVisible()
    expect(screen.getByText('[线路49]gemini-3.8-flash')).toBeVisible()
    expect(
      screen.queryByText('[线路50]gemini-3.8-flash')
    ).not.toBeInTheDocument()
  })

  it('lists the outcome and offers the next steps for the waiting names', async () => {
    const result: BulkTargetsResult = {
      created: [
        {
          id: 9,
          public_name: '[按次]gemini-3.8-flash',
          enabled: false,
          pending_enable: true,
          baseline_model_key: 'gemini-3.8-flash',
          not_ready: null,
        },
        {
          id: 10,
          public_name: '[Build]gemini-3.8-flash',
          enabled: true,
          pending_enable: false,
          baseline_model_key: 'gemini-3.8-flash',
        },
      ],
      skipped: [{ name: 'gemini-3.8-flash', reason: 'exists' }],
      enabled_count: 1,
      pending_count: 1,
      audits_start: 1,
    }
    serve({ bulk: () => ok(result) })
    const { onPrepare, onQuickCheck } = renderDialog()
    await selectAll()
    await userEvent.click(screen.getByRole('button', { name: 'Add 2' }))

    expect(
      await screen.findByText(
        '1 of them started daily audits (within the daily audit cap)'
      )
    ).toBeVisible()
    expect(screen.getByText(/Already added/)).toBeVisible()

    await userEvent.click(
      screen.getByRole('button', { name: 'Prepare baselines in one click' })
    )
    expect(onPrepare).toHaveBeenCalledWith({
      names: ['[按次]gemini-3.8-flash'],
      auditGroup: '',
    })
    expect(onQuickCheck).not.toHaveBeenCalled()
  })

  it('offers a quick check of the created names', async () => {
    serve({
      bulk: () =>
        ok({
          created: [
            {
              id: 9,
              public_name: '[按次]gemini-3.8-flash',
              enabled: true,
              pending_enable: false,
              baseline_model_key: 'gemini-3.8-flash',
            },
          ],
          skipped: [],
          enabled_count: 1,
          pending_count: 0,
        }),
    })
    const { onQuickCheck } = renderDialog()
    await selectAll()
    await userEvent.click(screen.getByRole('button', { name: 'Add 2' }))

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Quick check now (no official key needed)',
      })
    )

    expect(onQuickCheck).toHaveBeenCalledWith([9])
    expect(
      screen.queryByRole('button', { name: 'Prepare baselines in one click' })
    ).not.toBeInTheDocument()
  })

  it('adds more names than one request takes in requests of 500 and reports them together', async () => {
    const many = Array.from({ length: 501 }, (_, index) =>
      siteName(`gemini-3.8-flash-${index}`)
    )
    const api = mockApi({
      get: {
        [`${ADMIN}/site-models`]: () => ok(siteModels(many)),
        '/api/option/': () => ok([]),
      },
      post: {
        [`${ADMIN}/quick-checks/estimate`]: () => ok(ESTIMATE),
        [`${ADMIN}/audit-targets/bulk`]: ({ body }) => {
          const names = (body as { names: string[] }).names
          return ok({
            created: names.map((name, index) => ({
              id: index + 1,
              public_name: name,
              enabled: false,
              pending_enable: true,
              baseline_model_key: 'gemini-3.8-flash',
            })),
            skipped: [],
            enabled_count: 0,
            pending_count: names.length,
          })
        },
      },
    })
    renderDialog()
    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Select all not yet added (501)',
      })
    )

    // The daily cost covers every selected name, estimated 500 at a time.
    expect(
      await screen.findByText(
        "About $1.20 more per day (estimated at this site's prices; daily cap $1.00, names over the cap are skipped that day)"
      )
    ).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: 'Add 501' }))

    await waitFor(() =>
      expect(
        api.post.mock.calls
          .filter(([url]) => url === `${ADMIN}/audit-targets/bulk`)
          .map(([, body]) => (body as { names: string[] }).names.length)
      ).toEqual([500, 1])
    )
    // Both requests' names are in the one outcome: 50 listed, 451 counted.
    expect(await screen.findByText('and 451 more')).toBeVisible()
  })

  it('says that flagged names wait until daily quick checks are turned on', async () => {
    serve()
    renderDialog()
    await selectAll()

    expect(
      await screen.findByText(
        'Daily quick checks are off for now: these names are checked every day once you turn them on in the Quick checks tab.'
      )
    ).toBeVisible()
  })

  it('does not say so while daily quick checks are on', async () => {
    mockApi({
      get: {
        [`${ADMIN}/site-models`]: () => ok(siteModels(NAMES)),
        '/api/option/': () =>
          ok([
            { key: 'fingerprint_setting.quick_check_enabled', value: 'true' },
          ]),
      },
      post: { [`${ADMIN}/quick-checks/estimate`]: () => ok(ESTIMATE) },
    })
    renderDialog()
    await selectAll()

    await screen.findByText(/more per day/)
    expect(
      screen.queryByText(/Daily quick checks are off for now/)
    ).not.toBeInTheDocument()
  })

  it('shows a refused bulk add and keeps the selection', async () => {
    const notify = vi.spyOn(toast, 'error').mockReturnValue('toast')
    serve({ bulk: () => refused('Fingerprint data key is not configured') })
    renderDialog()
    await selectAll()

    await userEvent.click(screen.getByRole('button', { name: 'Add 2' }))

    await waitFor(() => expect(notify).toHaveBeenCalled())
    expect(notify.mock.calls[0][0]).toBe(
      'Fingerprint data key is not configured'
    )
    expect(screen.getByRole('button', { name: 'Add 2' })).toBeVisible()
  })
})
