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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AxiosError, type AxiosResponse } from 'axios'
import i18next from 'i18next'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { ModelStatus } from '../index'
import type { PublicModelSummary } from '../types'

const MODELS_URL = '/api/fingerprints/models'

/** A verified name that passed every recent audit; tests change what matters. */
function summary(overrides: Partial<PublicModelSummary>): PublicModelSummary {
  return {
    name: 'gemini-3.8-flash',
    relay: false,
    state: 'consistent',
    reason: 'passes_in_window',
    reference_source: 'openrouter',
    audits_in_window: 12,
    passes_in_window: 12,
    indistinguishable_from: [],
    last_checked_day: '2026-12-10',
    live_alerts_7d: 0,
    channel_checks_7d: 'none',
    ...overrides,
  }
}

function httpError(status: number) {
  return new AxiosError(
    `Request failed with status code ${status}`,
    status >= 500 ? 'ERR_BAD_RESPONSE' : 'ERR_BAD_REQUEST',
    undefined,
    undefined,
    { status } as AxiosResponse
  )
}

type ModelsAnswer = PublicModelSummary[] | AxiosError

/**
 * Answers GET /api/fingerprints/models with the next of `answers` (the last
 * one repeats) and GET /api/status with `status`.
 */
function serve(answers: ModelsAnswer[], status: Record<string, unknown> = {}) {
  const modelRequests: string[] = []
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/status') return { data: { success: true, data: status } }
    if (url !== MODELS_URL) throw new Error(`unexpected request ${url}`)
    const answer = answers[Math.min(modelRequests.length, answers.length - 1)]
    modelRequests.push(url)
    if (answer instanceof AxiosError) throw answer
    return {
      data: {
        success: true,
        data: { generated_at: 1765440000, items: answer },
      },
    }
  })
  return modelRequests
}

function renderPage(
  options: {
    role?: number
    status?: Record<string, unknown>
    client?: QueryClient
  } = {}
) {
  useAuthStore.getState().auth.setUser({
    id: 2,
    username: 'someone',
    role: options.role ?? ROLE.USER,
  })
  const client =
    options.client ??
    new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['status'], options.status ?? {})
  render(
    <QueryClientProvider client={client}>
      <ModelStatus />
    </QueryClientProvider>
  )
  return client
}

const VERIFIED_LABELS = [
  'Matches the official model',
  'A confirmed audit found it does not match the official model',
  'Under review',
  'Insufficient evidence',
  'Not audited yet',
]

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  useAuthStore.getState().auth.reset()
})

describe('status labels', () => {
  it.each([
    ['consistent', 'passes_in_window', 'Matches the official model'],
    [
      'inconsistent',
      'confirmed_reject',
      'A confirmed audit found it does not match the official model',
    ],
    [
      'inconsistent',
      'awaiting_clear_passes',
      'A confirmed audit found it does not match the official model',
    ],
    [
      'inconsistent',
      'incident_open',
      'A confirmed audit found it does not match the official model',
    ],
    ['pending_review', 'review_pending', 'Under review'],
    [
      'insufficient',
      'baseline_stale',
      'Insufficient evidence: baseline awaiting update',
    ],
    [
      'insufficient',
      'too_few_passes',
      'Insufficient evidence: not enough passing audits recently',
    ],
    [
      'insufficient',
      'review_unconfirmed',
      'Insufficient evidence: an anomaly awaits a confirmation audit',
    ],
    ['insufficient', 'passes_in_window', 'Insufficient evidence'],
    ['not_audited', '', 'Not audited yet'],
  ] as const)(
    'state %s with reason "%s" shows "%s"',
    async (state, reason, label) => {
      serve([[summary({ state, reason })]])
      renderPage()

      expect(await screen.findByText(label)).toBeInTheDocument()
    }
  )

  // The server sends state 'relay' with empty evidence; the page must not
  // show a verdict or audit evidence for a relay name even if it got some.
  it.each(['relay', 'inconsistent', 'consistent'] as const)(
    'a relay name with state %s shows Relay line, its explanation and no verdict or evidence',
    async (state) => {
      serve([
        [
          summary({
            name: '[kiro]claude-opus-4-8',
            relay: true,
            state,
            reason: 'passes_in_window',
            reference_source: 'official',
            audits_in_window: 12,
            passes_in_window: 12,
            indistinguishable_from: ['claude-sonnet-4-8'],
          }),
        ],
      ])
      renderPage()

      expect(await screen.findByText('Relay line')).toBeInTheDocument()
      expect(
        screen.getByText(
          'This line goes through a relay that adds its own instructions, so this page does not show whether it matches the official model.'
        )
      ).toBeInTheDocument()
      for (const label of VERIFIED_LABELS) {
        expect(screen.queryByText(label)).not.toBeInTheDocument()
      }
      expect(
        screen.queryByText(/^Recent audits passed/)
      ).not.toBeInTheDocument()
      expect(screen.queryByText(/^Reference:/)).not.toBeInTheDocument()
      expect(screen.queryByText(/cannot tell it apart/)).not.toBeInTheDocument()
    }
  )
})

describe('fact lines', () => {
  it.each([
    ['none', 'No channel spot check finished in the last 7 days'],
    [
      'no_difference',
      'Channel spot checks in the last 7 days found no differing channel',
    ],
    [
      'difference_found',
      'Channel spot checks in the last 7 days found at least one differing channel',
    ],
    [
      'inconclusive',
      'Channel spot checks in the last 7 days were inconclusive',
    ],
  ] as const)('channel checks %s read "%s"', async (checks, line) => {
    serve([[summary({ channel_checks_7d: checks })]])
    renderPage()

    expect(await screen.findByText(line)).toBeInTheDocument()
  })

  it('a verified name lists its recent passes, reference and live alerts', async () => {
    serve([
      [
        summary({
          audits_in_window: 12,
          passes_in_window: 11,
          reference_source: 'official',
          live_alerts_7d: 2,
        }),
      ],
    ])
    renderPage()

    expect(
      await screen.findByText('Recent audits passed: 11/12')
    ).toBeInTheDocument()
    expect(
      screen.getByText("Reference: the vendor's official API")
    ).toBeInTheDocument()
    expect(
      screen.getByText('Live traffic alerts in the last 7 days: 2')
    ).toBeInTheDocument()
  })

  it('lists the models the checks cannot tell the name apart from', async () => {
    serve([
      [
        summary({
          indistinguishable_from: ['gemini-3.8-flash-lite', 'gemini-3.5-flash'],
        }),
      ],
    ])
    renderPage()

    expect(
      await screen.findByText(
        'Our checks cannot tell it apart from: gemini-3.8-flash-lite, gemini-3.5-flash'
      )
    ).toBeInTheDocument()
  })

  it('an open incident whose audits pass again says the case is being closed', async () => {
    serve([[summary({ state: 'inconsistent', reason: 'incident_open' })]])
    renderPage()

    expect(
      await screen.findByText(
        'Recent audits pass again; the case is still being closed.'
      )
    ).toBeInTheDocument()
  })

  it('a name without audits in the window shows no pass count', async () => {
    serve([
      [
        summary({
          state: 'not_audited',
          reason: '',
          reference_source: '',
          audits_in_window: 0,
          passes_in_window: 0,
          last_checked_day: '',
        }),
      ],
    ])
    renderPage()

    expect(
      await screen.findByText('Live traffic alerts in the last 7 days: 0')
    ).toBeInTheDocument()
    expect(screen.queryByText(/^Recent audits passed/)).not.toBeInTheDocument()
  })

  it('the last checked day is a machine-readable UTC date', async () => {
    serve([[summary({ last_checked_day: '2026-12-10' })]])
    renderPage()

    expect(
      (await screen.findByText('2026-12-10')).closest('time')
    ).toHaveAttribute('datetime', '2026-12-10')
  })

  it('a name never checked says so in the Last checked column', async () => {
    serve([
      [summary({ state: 'not_audited', reason: '', last_checked_day: '' })],
    ])
    renderPage()

    expect(await screen.findByText('Not checked yet')).toBeInTheDocument()
  })

  it('counts follow the interface language', async () => {
    i18next.addResourceBundle('fr', 'translation', { Model: 'Modèle' })
    serve([[summary({ live_alerts_7d: 12345 })]])
    renderPage()
    expect(
      await screen.findByText('Live traffic alerts in the last 7 days: 12,345')
    ).toBeInTheDocument()

    try {
      await act(() => i18next.changeLanguage('fr'))

      // fr groups digits with a narrow no-break space; Testing Library's
      // default normalizer turns it into a plain space before matching.
      expect(
        await screen.findByText(
          'Live traffic alerts in the last 7 days: 12 345'
        )
      ).toBeInTheDocument()
    } finally {
      await act(() => i18next.changeLanguage('en'))
      i18next.removeResourceBundle('fr', 'translation')
    }
  })
})

describe('quick-check line', () => {
  it('shows a strong other-family finding under the name, for reference only', async () => {
    serve([
      [
        summary({
          quick_check: {
            kind: 'other_family',
            family: 'anthropic',
            model: '',
            day: '2026-12-10',
          },
        }),
      ],
    ])
    renderPage()

    expect(
      await screen.findByText(
        '2026-12-10 automatic quick check: answers looked like a Anthropic Claude model (for reference only)'
      )
    ).toBeInTheDocument()
  })

  it('names the model the upstream reported', async () => {
    serve([
      [
        summary({
          quick_check: {
            kind: 'named_other',
            family: 'openai',
            model: 'gpt-5-mini',
            day: '2026-12-09',
          },
        }),
      ],
    ])
    renderPage()

    expect(
      await screen.findByText(
        '2026-12-09 automatic quick check: the upstream reported model gpt-5-mini (for reference only)'
      )
    ).toBeInTheDocument()
  })

  it('shows no quick-check line without a finding', async () => {
    serve([[summary({ quick_check: null })]])
    renderPage()

    await screen.findByText('gemini-3.8-flash')
    expect(screen.queryByText(/automatic quick check/)).not.toBeInTheDocument()
  })
})

describe('phone layout', () => {
  it('gives every field a labelled full-width row whose text wraps', async () => {
    const original = window.matchMedia
    vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
      ...original(query),
      matches: query === '(max-width: 640px)',
    }))
    serve([
      [
        summary({
          state: 'inconsistent',
          reason: 'confirmed_reject',
          channel_checks_7d: 'difference_found',
        }),
      ],
    ])
    renderPage()

    const label = await screen.findByText(
      'A confirmed audit found it does not match the official model'
    )
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    for (const field of ['Model', 'Status', 'Last checked', 'Details']) {
      expect(screen.getByText(field)).toBeInTheDocument()
    }
    // A 60-character label and sentence-long details wrap in their row
    // instead of a nowrap badge or a minimum width overflowing the card.
    expect(label.closest('[data-slot=status-badge]')).toHaveClass(
      'max-sm:whitespace-normal'
    )
    const details = screen
      .getByText(
        'Channel spot checks in the last 7 days found at least one differing channel'
      )
      .closest('ul')
    expect(details).not.toHaveClass('min-w-64')
  })
})

describe('page states', () => {
  it('shows an empty state when no name is audited', async () => {
    serve([[]])
    renderPage()

    expect(
      await screen.findByText('No model is being audited yet')
    ).toBeInTheDocument()
  })

  it('a server error shows the error state in place, without the error page or a toast', async () => {
    const openErrorPage = vi.fn<() => void>()
    const notify = vi.spyOn(toast, 'error').mockReturnValue('toast')
    serve([httpError(500)])
    renderPage({ client: createAppQueryClient(openErrorPage) })

    expect(
      await screen.findByText('Model status could not be loaded')
    ).toBeInTheDocument()
    expect(openErrorPage).not.toHaveBeenCalled()
    expect(notify).not.toHaveBeenCalled()
  })

  it('Retry reads the list again', async () => {
    const requests = serve([httpError(500), [summary({})]])
    renderPage()
    await screen.findByText('Model status could not be loaded')

    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))

    expect(await screen.findByText('gemini-3.8-flash')).toBeInTheDocument()
    expect(requests).toHaveLength(2)
  })

  it('reads the list again every minute', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const requests = serve([[summary({})]])
    renderPage()
    await screen.findByText('gemini-3.8-flash')

    await act(() => vi.advanceTimersByTimeAsync(61_000))

    await waitFor(() => expect(requests).toHaveLength(2))
  })
})

describe('a 403 after the page was turned off', () => {
  it('says the page is not available, without a toast', async () => {
    const notify = vi.spyOn(toast, 'error').mockReturnValue('toast')
    serve([httpError(403)])
    renderPage({ client: createAppQueryClient() })

    expect(
      await screen.findByText('The model status page is not available')
    ).toBeInTheDocument()
    expect(
      screen.queryByText('Model status could not be loaded')
    ).not.toBeInTheDocument()
    expect(notify).not.toHaveBeenCalled()
  })

  it('drops the cached status so that the sidebar and the guard read it again', async () => {
    window.localStorage.setItem(
      'status',
      JSON.stringify({ fingerprint_public_status_enabled: true })
    )
    serve([httpError(403)])
    const client = renderPage({
      status: { fingerprint_public_status_enabled: true },
    })
    await screen.findByText('The model status page is not available')

    await waitFor(() =>
      expect(client.getQueryState(['status'])?.isInvalidated).toBe(true)
    )
    expect(window.localStorage.getItem('status')).toBeNull()
  })

  it('stops the minute refresh', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const requests = serve([httpError(403)])
    renderPage()
    await screen.findByText('The model status page is not available')

    await act(() => vi.advanceTimersByTimeAsync(3 * 61_000))

    expect(requests).toHaveLength(1)
  })
})

describe('page scope', () => {
  it('says that each model is audited through one user group', async () => {
    serve([[summary({})]])
    renderPage()

    expect(
      await screen.findByText(
        'Each model is audited through one user group; requests through other groups may be served by other channels.'
      )
    ).toBeVisible()
  })
})

describe('root visibility banner', () => {
  it.each([
    [true, 'Users can see this page.'],
    [false, 'Only root can see this page now.'],
  ])('with the user page switch %s root reads "%s"', async (enabled, text) => {
    const status = { fingerprint_public_status_enabled: enabled }
    serve([[summary({})]], status)
    renderPage({ role: ROLE.SUPER_ADMIN, status })

    // A note, read in place: not an alert announced on every visit.
    expect(await screen.findByRole('note')).toHaveTextContent(text)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('a user sees no visibility banner', async () => {
    const status = { fingerprint_public_status_enabled: true }
    serve([[summary({})]], status)
    renderPage({ status })
    await screen.findByText('gemini-3.8-flash')

    expect(
      screen.queryByText('Users can see this page.')
    ).not.toBeInTheDocument()
  })
})
