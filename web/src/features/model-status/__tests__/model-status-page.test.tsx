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
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AxiosError, type AxiosResponse } from 'axios'
import { useState } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { AdminPermissionMatrix } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { Route as ModelStatusRoute } from '@/routes/_authenticated/model-status/index'
import { useAuthStore } from '@/stores/auth-store'

import { ModelStatusPage } from '../components/model-status-page'
import { PRESSED_TONE } from '../constants'
import type {
  ModelStatusSearch,
  PublicModelStatus,
  PublicModelSummary,
} from '../types'
import { manySummaries, modelStatus, summary } from './fixtures'

const MODELS_URL = '/api/fingerprints/models'

function httpError(status: number) {
  return new AxiosError(
    `Request failed with status code ${status}`,
    status >= 500 ? 'ERR_BAD_RESPONSE' : 'ERR_BAD_REQUEST',
    undefined,
    undefined,
    { status } as AxiosResponse
  )
}

type ModelsAnswer = PublicModelStatus | AxiosError | 'never'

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
    if (answer === 'never') return new Promise(() => undefined)
    if (answer instanceof AxiosError) throw answer
    return { data: { success: true, data: answer } }
  })
  return modelRequests
}

function signIn(role: number, adminPermissions?: AdminPermissionMatrix) {
  useAuthStore.getState().auth.setUser({
    id: 2,
    username: 'someone',
    role,
    permissions: { admin_permissions: adminPermissions },
  })
}

function newClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

/** Holds the URL search like the route does and records every write. */
function SearchHarness(props: {
  initial: ModelStatusSearch
  onWrite: (next: ModelStatusSearch) => void
}) {
  const [search, setSearch] = useState(props.initial)
  return (
    <ModelStatusPage
      search={search}
      onSearchChange={(next) => {
        props.onWrite(next)
        setSearch(next)
      }}
    />
  )
}

function renderPage(
  options: {
    role?: number
    adminPermissions?: AdminPermissionMatrix
    status?: Record<string, unknown>
    client?: QueryClient
    search?: ModelStatusSearch
  } = {}
) {
  signIn(options.role ?? ROLE.USER, options.adminPermissions)
  const client = options.client ?? newClient()
  client.setQueryData(['status'], options.status ?? {})
  const onWrite = vi.fn<(next: ModelStatusSearch) => void>()
  render(
    <QueryClientProvider client={client}>
      <SearchHarness initial={options.search ?? {}} onWrite={onWrite} />
    </QueryClientProvider>
  )
  return { client, onWrite }
}

/** The real route (search schema and component) behind a memory router. */
async function renderRoute(path: string, role: number) {
  signIn(role)
  const client = newClient()
  client.setQueryData(['status'], {})
  const root = createRootRouteWithContext<{ queryClient: QueryClient }>()({
    component: Outlet,
  })
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({
        getParentRoute: () => root,
        path: '/model-status',
        validateSearch: ModelStatusRoute.options.validateSearch,
        component: ModelStatusRoute.options.component,
      }),
      createRoute({
        getParentRoute: () => root,
        path: '/model-audit/$section',
      }),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
    context: { queryClient: client },
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await act(() => router.load())
  return router
}

function cardNames() {
  return screen.getAllByRole('article').map((card) => card.dataset.name)
}

const MIXED: PublicModelSummary[] = [
  summary({
    name: 'claude-opus-4-7',
    vendor: 'claude',
    state: 'pending_review',
    reason: 'quick_unconfirmed',
    event_day: '2026-12-11',
  }),
  summary({ name: 'claude-sonnet-4-5', vendor: 'claude' }),
  summary({ name: 'claude-haiku-4-5', vendor: 'claude' }),
  summary({ name: 'gpt-5.5', vendor: 'gpt' }),
  summary({
    name: 'gpt-5.5-pro',
    vendor: 'gpt',
    state: 'insufficient',
    reason: 'quick_inconclusive',
  }),
  summary({
    name: 'gemini-3.1-pro-preview',
    vendor: 'gemini',
    state: 'inconsistent',
    reason: 'quick_confirmed',
  }),
  summary({ name: 'deepseek-v4', vendor: 'deepseek' }),
  summary({
    name: 'best-coder',
    vendor: 'other',
    state: 'insufficient',
    reason: 'quick_alias',
  }),
]

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

describe('loading and errors', () => {
  it('shows card placeholders while the list loads', async () => {
    serve(['never'])
    renderPage()

    const loading = await screen.findByRole('status', { name: 'Loading...' })
    expect(
      loading.querySelectorAll('[data-slot="skeleton"]').length
    ).toBeGreaterThanOrEqual(6)
  })

  it('a failed first load shows the error in place, without the error page or a toast', async () => {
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
    const requests = serve([httpError(500), modelStatus([summary()])])
    renderPage()
    await screen.findByText('Model status could not be loaded')

    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))

    expect(
      await screen.findByRole('article', { name: 'gpt-5.5' })
    ).toBeInTheDocument()
    expect(requests).toHaveLength(2)
  })

  it('a failed refresh keeps the cards and filters, says so, and keeps polling', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const requests = serve([
      modelStatus(MIXED),
      httpError(500),
      modelStatus(MIXED),
    ])
    renderPage({ search: { vendor: 'claude' } })
    await screen.findByRole('article', { name: 'claude-opus-4-7' })

    await act(() => vi.advanceTimersByTimeAsync(61_000))

    expect(
      await screen.findByText(/^Refresh failed; showing data from /)
    ).toBeInTheDocument()
    expect(cardNames()).toEqual([
      'claude-opus-4-7',
      'claude-haiku-4-5',
      'claude-sonnet-4-5',
    ])
    await act(() => vi.advanceTimersByTimeAsync(61_000))
    await waitFor(() => expect(requests).toHaveLength(3))
    await waitFor(() =>
      expect(screen.queryByText(/^Refresh failed/)).not.toBeInTheDocument()
    )
  })

  it('reads the list again every minute', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const requests = serve([modelStatus([summary()])])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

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
    expect(notify).not.toHaveBeenCalled()
  })

  it('drops the cached status so that the sidebar and the guard read it again', async () => {
    window.localStorage.setItem(
      'status',
      JSON.stringify({ fingerprint_public_status_enabled: true })
    )
    serve([httpError(403)])
    const { client } = renderPage({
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

describe('empty list', () => {
  it('tells a user that no model they can use is checked yet', async () => {
    serve([modelStatus([])])
    renderPage()

    expect(
      await screen.findByText('No model you can use is being checked yet')
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('link', { name: 'Open the model audit console' })
    ).not.toBeInTheDocument()
  })

  it('offers root a link to the audit console', async () => {
    serve([modelStatus([])])
    await renderRoute('/model-status', ROLE.SUPER_ADMIN)

    expect(
      await screen.findByRole('link', { name: 'Open the model audit console' })
    ).toHaveAttribute('href', '/model-audit/status')
  })
})

describe('root visibility banner', () => {
  it.each([
    [true, 'Users can see this page.'],
    [
      false,
      'Only root and administrators with model audit access can see this page now.',
    ],
  ])('with the user page switch %s root reads "%s"', async (enabled, text) => {
    const status = { fingerprint_public_status_enabled: enabled }
    serve([modelStatus([summary()])], status)
    renderPage({ role: ROLE.SUPER_ADMIN, status })

    expect(await screen.findByRole('note')).toHaveTextContent(text)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('an admin with model audit read reads the banner like root', async () => {
    const status = { fingerprint_public_status_enabled: false }
    serve([modelStatus([summary()])], status)
    renderPage({
      role: ROLE.ADMIN,
      adminPermissions: { model_audit: { read: true } },
      status,
    })

    expect(await screen.findByRole('note')).toHaveTextContent(
      'Only root and administrators with model audit access can see this page now.'
    )
  })

  it('an admin without model audit read sees no visibility banner', async () => {
    serve([modelStatus([summary()])])
    renderPage({
      role: ROLE.ADMIN,
      adminPermissions: { model_audit: { read: false } },
    })
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })

  it('a user sees no visibility banner', async () => {
    serve([modelStatus([summary()])])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(screen.queryByRole('note')).not.toBeInTheDocument()
  })
})

describe('intro', () => {
  it('states the quick check limitation once', async () => {
    serve([modelStatus([summary()])])
    renderPage()

    expect(
      await screen.findAllByText(
        'A quick check cannot tell close models of one vendor apart: different sizes of one generation (for example a Haiku served as an Opus) look the same, and for some families neighbouring generations do too.'
      )
    ).toHaveLength(1)
  })

  it('explains deep comparison only when some name has it', async () => {
    serve([modelStatus([summary({ deep: true })])])
    renderPage()

    expect(
      await screen.findByText(
        'Models marked "Deep comparison" are also asked the same questions as the official model, and their answers are compared item by item.'
      )
    ).toBeInTheDocument()
  })

  it('leaves the "Deep comparison" mark out of the intro when only relay lines have deep comparison on, as no card shows it', async () => {
    serve([
      modelStatus([
        summary({
          name: 'relay-a',
          relay: true,
          deep: true,
          state: 'relay',
          basis: '',
        }),
        summary({ name: 'relay-b', relay: true, deep: true }),
        summary({ name: 'gpt-5.5', deep: false }),
      ]),
    ])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(screen.queryByText('Deep comparison')).not.toBeInTheDocument()
    expect(
      screen.queryByText(/Models marked "Deep comparison"/)
    ).not.toBeInTheDocument()
  })

  it('leaves deep comparison out when no name has it', async () => {
    serve([modelStatus([summary({ deep: false })])])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(
      screen.queryByText(/Models marked "Deep comparison"/)
    ).not.toBeInTheDocument()
  })

  it('never says every listed model gets a quick check: a name may have deep comparison only', async () => {
    serve([
      modelStatus([
        summary({ name: 'claude-opus-4-7', deep: true, basis: 'deep' }),
      ]),
    ])
    renderPage()
    await screen.findByRole('article', { name: 'claude-opus-4-7' })

    expect(
      screen.queryByText(/^Every model gets a quick check/)
    ).not.toBeInTheDocument()
    expect(
      screen.getByText(
        'The quick check needs no official key: it looks at traits such as how text is split into tokens and which model the upstream reports, to tell which vendor a model comes from and, for some models, which generation.'
      )
    ).toBeInTheDocument()
  })

  it('says that each model is checked through one user group', async () => {
    serve([modelStatus([summary()])])
    renderPage()

    expect(
      await screen.findByText(
        'Each model is audited through one user group; requests through other groups may be served by other channels.'
      )
    ).toBeVisible()
  })
})

describe('verify section', () => {
  it('with an open log and deep names it is titled how to check the site is not faking it', async () => {
    serve([
      modelStatus([summary({ deep: true })], {
        public_log: true,
        log_anchored: true,
      }),
    ])
    renderPage()

    const heading = await screen.findByRole('heading', {
      level: 3,
      name: 'How to check that this site is not faking it',
    })
    const section = heading.closest('section') as HTMLElement
    expect(
      within(section).getByText(
        'Every deep comparison result is written to a public log that is signed regularly and anchored to the Rekor public log and Bitcoin timestamps.'
      )
    ).toBeInTheDocument()
    expect(
      within(section).getByText(
        'Quick-check results are not written to the public log.'
      )
    ).toBeInTheDocument()
    expect(within(section).getByText('Latest checkpoint')).toBeInTheDocument()
  })

  it('an unanchored log only says it is signed', async () => {
    serve([
      modelStatus([summary({ deep: true })], {
        public_log: true,
        log_anchored: false,
      }),
    ])
    renderPage()

    expect(
      await screen.findByText(
        'Every deep comparison result is written to a public log that is signed regularly.'
      )
    ).toBeInTheDocument()
  })

  it('without a public log it only says how checks are done, and never promises a log', async () => {
    serve([modelStatus([summary({ deep: true })])])
    renderPage()

    const heading = await screen.findByRole('heading', {
      level: 3,
      name: 'How the checks are done',
    })
    const section = heading.closest('section') as HTMLElement
    expect(
      within(section).getByText(
        'Check results are recorded by this site itself; no third party can check them independently yet.'
      )
    ).toBeInTheDocument()
    expect(within(section).queryByText(/public log/)).not.toBeInTheDocument()
    expect(
      within(section).queryByText('Latest checkpoint')
    ).not.toBeInTheDocument()
  })

  it('up to 24 names it sits open below the cards', async () => {
    serve([modelStatus(manySummaries(24))])
    renderPage()

    const heading = await screen.findByRole('heading', {
      level: 3,
      name: 'How the checks are done',
    })
    expect(
      screen.getByText(
        "Checks use an ordinary account and an ordinary token and go through the site's normal relay and billing (each model through one fixed user group)."
      )
    ).toBeVisible()
    const feed = screen.getByRole('feed')
    expect(
      feed.compareDocumentPosition(heading) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy()
  })

  it('above 24 names it is closed under the intro and the intro link opens it', async () => {
    serve([modelStatus(manySummaries(25))])
    renderPage()
    await screen.findByRole('article', { name: 'model-0000' })
    const line =
      "Checks use an ordinary account and an ordinary token and go through the site's normal relay and billing (each model through one fixed user group)."
    expect(screen.queryByText(line)).not.toBeInTheDocument()

    await userEvent.click(
      screen.getByRole('button', { name: 'How the checks are done' })
    )

    expect(await screen.findByText(line)).toBeVisible()
    const feed = screen.getByRole('feed')
    expect(
      feed.compareDocumentPosition(screen.getByText(line)) &
        Node.DOCUMENT_POSITION_PRECEDING
    ).toBeTruthy()
  })
})

describe('filters', () => {
  it('shows the status counters from 8 names', async () => {
    serve([modelStatus(MIXED)])
    renderPage()

    const counters = await screen.findByRole('group', {
      name: 'Filter by status',
    })
    expect(
      within(counters).getByRole('button', { name: 'Pending review, 1' })
    ).toBeInTheDocument()
    // Named like the badges it counts: "No mismatch found (quick check)" and
    // "Matches the official model (deep comparison)".
    expect(
      within(counters).getByRole('button', { name: /^No mismatch found, \d+$/ })
    ).toBeInTheDocument()
  })

  it('shows no counters below 8 names', async () => {
    serve([modelStatus(MIXED.slice(0, 7))])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(
      screen.queryByRole('group', { name: 'Filter by status' })
    ).not.toBeInTheDocument()
  })

  it('below 8 names a filter in the address hides no card, since no filter is offered', async () => {
    serve([modelStatus(MIXED.slice(0, 6))])
    renderPage({ search: { status: 'consistent', vendor: 'gpt', q: 'gpt' } })
    await screen.findByRole('article', { name: 'claude-opus-4-7' })

    expect(cardNames()).toHaveLength(6)
    expect(cardNames()).toEqual(
      expect.arrayContaining([
        'claude-opus-4-7',
        'gemini-3.1-pro-preview',
        'gpt-5.5-pro',
      ])
    )
  })

  it('a counter filters the cards and writes the status to the URL', async () => {
    serve([modelStatus(MIXED)])
    const { onWrite } = renderPage()
    const counters = await screen.findByRole('group', {
      name: 'Filter by status',
    })

    await userEvent.click(
      within(counters).getByRole('button', { name: 'Does not match, 1' })
    )

    expect(onWrite).toHaveBeenLastCalledWith({ status: 'inconsistent' })
    expect(cardNames()).toEqual(['gemini-3.1-pro-preview'])
  })

  it('marks the picked counter and vendor chip as pressed with the strong selected look', async () => {
    serve([modelStatus(MIXED)])
    renderPage({ search: { status: 'consistent', vendor: 'claude' } })
    const counters = await screen.findByRole('group', {
      name: 'Filter by status',
    })
    const counter = within(counters).getByRole('button', {
      name: /^No mismatch found, /,
    })
    const chip = within(
      screen.getByRole('group', { name: 'Filter by vendor' })
    ).getByRole('button', { name: 'Claude' })
    const other = within(counters).getByRole('button', { name: /^All, / })

    for (const pressed of [counter, chip]) {
      expect(pressed).toHaveAttribute('aria-pressed', 'true')
      expect(pressed).toHaveClass(...PRESSED_TONE.split(' '))
    }
    expect(other).toHaveAttribute('aria-pressed', 'false')
  })

  it('keeps the keyboard focus ring on a picked counter and vendor chip', async () => {
    serve([modelStatus(MIXED)])
    renderPage({ search: { status: 'consistent', vendor: 'claude' } })
    const counters = await screen.findByRole('group', {
      name: 'Filter by status',
    })
    const counter = within(counters).getByRole('button', {
      name: /^No mismatch found, /,
    })
    const chip = within(
      screen.getByRole('group', { name: 'Filter by vendor' })
    ).getByRole('button', { name: 'Claude' })

    // The picked look's ring and border (aria-pressed:*) come after the
    // toggle's focus-visible:* rules in the stylesheet with the same
    // specificity, so a picked tile needs its own, more specific focus
    // style or focus on it would look exactly like being picked.
    for (const pressed of [counter, chip]) {
      expect(pressed).toHaveAttribute('aria-pressed', 'true')
      expect(pressed).toHaveClass(
        'focus-visible:ring-[3px]',
        'aria-pressed:focus-visible:border-ring',
        'aria-pressed:focus-visible:ring-[3px]',
        'aria-pressed:focus-visible:ring-ring/50'
      )
    }
  })

  it('a vendor chip filters the cards and writes the vendor to the URL', async () => {
    serve([modelStatus(MIXED)])
    const { onWrite } = renderPage()
    const vendors = await screen.findByRole('group', {
      name: 'Filter by vendor',
    })

    await userEvent.click(within(vendors).getByRole('button', { name: 'GPT' }))

    expect(onWrite).toHaveBeenLastCalledWith({ vendor: 'gpt' })
    expect(cardNames()).toEqual(['gpt-5.5-pro', 'gpt-5.5'])
  })

  it('applies the URL filters on load', async () => {
    serve([modelStatus(MIXED)])
    renderPage({ search: { status: 'consistent', vendor: 'claude' } })

    await screen.findByRole('article', { name: 'claude-haiku-4-5' })
    expect(cardNames()).toEqual(['claude-haiku-4-5', 'claude-sonnet-4-5'])
    expect(screen.getAllByText('Showing 2 of 8 models')).not.toHaveLength(0)
  })

  it('the real route reads status and vendor from the address', async () => {
    serve([modelStatus(MIXED)])
    await renderRoute(
      '/model-status?status=pending_review&vendor=claude',
      ROLE.SUPER_ADMIN
    )

    await screen.findByRole('article', { name: 'claude-opus-4-7' })
    expect(cardNames()).toEqual(['claude-opus-4-7'])
  })

  it('the real route keeps a search typed as a number in the address', async () => {
    serve([modelStatus([...MIXED, ...manySummaries(6)])])
    await renderRoute('/model-status?q=5.5', ROLE.SUPER_ADMIN)

    await screen.findByRole('article', { name: 'gpt-5.5' })
    await waitFor(() => expect(cardNames()).toEqual(['gpt-5.5-pro', 'gpt-5.5']))
    expect(screen.getByRole('textbox', { name: 'Search models' })).toHaveValue(
      '5.5'
    )
  })

  it('the real route ignores an invalid filter value', async () => {
    serve([modelStatus(MIXED)])
    await renderRoute('/model-status?status=bogus', ROLE.SUPER_ADMIN)

    await screen.findByRole('article', { name: 'claude-opus-4-7' })
    expect(screen.getAllByRole('article')).toHaveLength(8)
  })

  it('typing filters at once but writes the search to the URL only on Enter', async () => {
    const items = [...MIXED, ...manySummaries(6)]
    serve([modelStatus(items)])
    const { onWrite } = renderPage()
    const search = await screen.findByRole('textbox', { name: 'Search models' })

    await userEvent.type(search, 'opus 4.7')

    await waitFor(() => expect(cardNames()).toEqual(['claude-opus-4-7']))
    expect(onWrite).not.toHaveBeenCalled()
    await userEvent.keyboard('{Enter}')
    expect(onWrite).toHaveBeenLastCalledWith({ q: 'opus 4.7' })
  })

  it('leaving the search box writes the search to the URL', async () => {
    serve([modelStatus([...MIXED, ...manySummaries(6)])])
    const { onWrite } = renderPage()
    const search = await screen.findByRole('textbox', { name: 'Search models' })

    await userEvent.type(search, 'gpt')
    await userEvent.tab()

    expect(onWrite).toHaveBeenLastCalledWith({ q: 'gpt' })
  })

  it('hides the search box up to 12 names', async () => {
    serve([modelStatus(manySummaries(12))])
    renderPage()
    await screen.findByRole('article', { name: 'model-0000' })

    expect(
      screen.queryByRole('textbox', { name: 'Search models' })
    ).not.toBeInTheDocument()
  })

  it('nothing matching offers to clear the filters', async () => {
    serve([modelStatus(MIXED)])
    const { onWrite } = renderPage({ search: { vendor: 'qwen' } })

    expect(
      await screen.findByText('No model matches the filters')
    ).toBeInTheDocument()
    const clear = screen.getAllByRole('button', { name: 'Clear filters' })
    await userEvent.click(clear.at(-1) as HTMLElement)

    expect(onWrite).toHaveBeenLastCalledWith({})
    expect(screen.getAllByRole('article')).toHaveLength(8)
  })

  it('Clear filters in the bar hands the focus to the search box instead of the page', async () => {
    serve([modelStatus([...MIXED, ...manySummaries(22)])])
    renderPage({ search: { status: 'inconsistent' } })
    await screen.findByRole('article', { name: 'gemini-3.1-pro-preview' })
    const clear = screen.getByRole('button', { name: 'Clear filters' })
    clear.focus()

    await userEvent.keyboard('{Enter}')

    await waitFor(() => expect(screen.getAllByRole('article')).toHaveLength(30))
    expect(screen.getByRole('textbox', { name: 'Search models' })).toHaveFocus()
  })

  it('Clear filters without a search box hands the focus to the first card', async () => {
    serve([modelStatus([...MIXED, ...manySummaries(2)])])
    renderPage({ search: { status: 'inconsistent' } })
    await screen.findByRole('article', { name: 'gemini-3.1-pro-preview' })
    screen.getByRole('button', { name: 'Clear filters' }).focus()

    await userEvent.keyboard('{Enter}')

    await waitFor(() => expect(screen.getAllByRole('article')).toHaveLength(10))
    expect(screen.getAllByRole('article')[0]).toHaveFocus()
  })

  it('the status select in the bar keeps the focus when the counters scroll back into view', async () => {
    const observers: IntersectionObserverCallback[] = []
    vi.stubGlobal(
      'IntersectionObserver',
      class {
        constructor(callback: IntersectionObserverCallback) {
          observers.push(callback)
        }
        observe() {}
        disconnect() {}
      }
    )
    const countersInView = (inView: boolean) =>
      act(() =>
        observers.at(-1)?.(
          [{ isIntersecting: inView } as IntersectionObserverEntry],
          {} as IntersectionObserver
        )
      )
    try {
      serve([modelStatus(MIXED)])
      const { onWrite } = renderPage()
      await screen.findByRole('group', { name: 'Filter by status' })
      countersInView(false)
      const select = await screen.findByRole('combobox', {
        name: 'Filter by status',
      })
      select.focus()
      await userEvent.selectOptions(select, 'inconsistent')
      expect(onWrite).toHaveBeenLastCalledWith({ status: 'inconsistent' })

      countersInView(true)

      expect(
        screen.getByRole('combobox', { name: 'Filter by status' })
      ).toHaveFocus()
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('filters survive a refresh', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const requests = serve([modelStatus(MIXED)])
    renderPage({ search: { vendor: 'gpt' } })
    await screen.findByRole('article', { name: 'gpt-5.5' })

    await act(() => vi.advanceTimersByTimeAsync(61_000))
    await waitFor(() => expect(requests).toHaveLength(2))

    expect(cardNames()).toEqual(['gpt-5.5-pro', 'gpt-5.5'])
  })
})

describe('order', () => {
  it('puts problems first', async () => {
    serve([modelStatus([...MIXED].reverse())])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(cardNames().slice(0, 3)).toEqual([
      'gemini-3.1-pro-preview',
      'claude-opus-4-7',
      'gpt-5.5-pro',
    ])
  })

  it('a refresh updates cards in place without moving them until a filter changes', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const before = [summary({ name: 'alpha' }), summary({ name: 'beta' })]
    const after = [
      summary({ name: 'alpha' }),
      summary({
        name: 'beta',
        state: 'inconsistent',
        reason: 'quick_confirmed',
      }),
      summary({ name: 'aardvark' }),
    ]
    serve([modelStatus(before), modelStatus(after)])
    renderPage()
    await screen.findByRole('article', { name: 'beta' })

    await act(() => vi.advanceTimersByTimeAsync(61_000))
    await screen.findByRole('article', { name: 'aardvark' })

    expect(cardNames()).toEqual(['alpha', 'beta', 'aardvark'])
    expect(
      within(screen.getByRole('article', { name: 'beta' })).getByText(
        'Does not match (confirmed)'
      )
    ).toBeInTheDocument()
  })
})

describe('phone layout', () => {
  let restore: () => void = () => undefined
  beforeEach(() => {
    const rect = HTMLElement.prototype.getBoundingClientRect
    HTMLElement.prototype.getBoundingClientRect = () =>
      new DOMRect(0, 0, 390, 0)
    restore = () => {
      HTMLElement.prototype.getBoundingClientRect = rect
    }
  })
  afterEach(() => restore())

  it('replaces the counters with a status select', async () => {
    serve([modelStatus(MIXED)])
    const { onWrite } = renderPage()
    const select = await screen.findByRole('combobox', {
      name: 'Filter by status',
    })

    expect(
      screen.queryByRole('group', { name: 'Filter by status' })
    ).not.toBeInTheDocument()
    await userEvent.selectOptions(select, 'pending_review')
    expect(onWrite).toHaveBeenLastCalledWith({ status: 'pending_review' })
  })

  it('says what the "all" choice of each select covers', async () => {
    serve([modelStatus(MIXED)])
    renderPage()
    const status = await screen.findByRole('combobox', {
      name: 'Filter by status',
    })
    const vendor = screen.getByRole('combobox', { name: 'Filter by vendor' })

    expect(status).toHaveDisplayValue('All statuses (8)')
    expect(vendor).toHaveDisplayValue('All vendors')
  })

  it('keeps the find-in-page hint out of the sticky bar, as the search box description', async () => {
    serve([modelStatus(manySummaries(201))])
    renderPage()
    const search = await screen.findByRole('textbox', { name: 'Search models' })
    const hint =
      "With many models, use this search: the browser's find only finds cards near the screen."

    expect(search).toHaveAccessibleDescription(hint)
    expect(
      within(screen.getByRole('search')).queryByText(hint)
    ).not.toBeInTheDocument()
  })

  it('folds the method text under "How the checks work"', async () => {
    serve([modelStatus([summary()])])
    renderPage()
    await screen.findByRole('article', { name: 'gpt-5.5' })

    expect(
      screen.queryByText(
        'Each model is audited through one user group; requests through other groups may be served by other channels.'
      )
    ).not.toBeInTheDocument()
    await userEvent.click(
      screen.getByRole('button', { name: 'How the checks work' })
    )
    expect(
      screen.getByText(
        'Each model is audited through one user group; requests through other groups may be served by other channels.'
      )
    ).toBeVisible()
  })
})
