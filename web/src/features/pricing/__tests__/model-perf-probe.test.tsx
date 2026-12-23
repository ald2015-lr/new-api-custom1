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
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AxiosError, AxiosHeaders } from 'axios'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type {
  PerformanceMetricsData,
  PerfProbeResponse,
} from '@/features/performance-metrics/types'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import { ModelDetailsPerformance } from '../components/model-details-performance'
import type { PricingModel } from '../types'

vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

const MODEL = 'example-model'

const model: PricingModel = {
  id: 1,
  model_name: MODEL,
  quota_type: 0,
  model_ratio: 1,
  completion_ratio: 1,
  enable_groups: ['default'],
}

const ROOT: AuthUser = { id: 1, username: 'root', role: ROLE.SUPER_ADMIN }

function admin(operate: boolean): AuthUser {
  return {
    id: 2,
    username: 'admin',
    role: ROLE.ADMIN,
    admin_role: 'admin',
    permissions: {
      admin_permissions: { channel: { read: true, operate } },
    },
  }
}

/** The drawer metrics of a model nobody has called yet. */
const NO_METRICS: PerformanceMetricsData = {
  success: true,
  data: { model_name: MODEL, summary: null, series: [], groups: [] },
}

/** The drawer metrics once the probe has recorded its samples. */
const RECORDED_METRICS: PerformanceMetricsData = {
  success: true,
  data: {
    model_name: MODEL,
    summary: { avg_latency_ms: 1234, success_rate: 50, avg_tps: 0 },
    series: [
      {
        ts: 1789387200,
        avg_ttft_ms: 0,
        avg_latency_ms: 1234,
        success_rate: 50,
        avg_tps: 0,
      },
    ],
    groups: [
      {
        group: 'default',
        avg_ttft_ms: 0,
        avg_latency_ms: 1234,
        success_rate: 50,
        avg_tps: 0,
        series: [
          {
            ts: 1789387200,
            avg_ttft_ms: 0,
            avg_latency_ms: 1234,
            success_rate: 50,
            avg_tps: 0,
          },
        ],
      },
    ],
    bucket_seconds: 300,
  },
}

/** A probe of four channels; two more were over the limit. */
const PROBE_ANSWER: PerfProbeResponse = {
  success: true,
  message: '',
  data: {
    model: MODEL,
    results: [
      {
        channel_id: 12,
        channel_name: 'openai-main',
        success: true,
        latency_ms: 1234,
        message: '',
        recorded: true,
      },
      {
        channel_id: 7,
        channel_name: 'backup',
        success: false,
        latency_ms: 312,
        message:
          'bad response status code 401, message: invalid api key. Retry later, body: {"error":{}}',
        recorded: true,
      },
      {
        channel_id: 4,
        channel_name: 'novelai',
        success: false,
        latency_ms: 80,
        message: 'channel #4 account is busy',
        message_key: 'Channel #{{id}} account is busy',
        message_params: { id: 4 },
        recorded: false,
      },
      {
        channel_id: 9,
        channel_name: 'slow',
        success: false,
        latency_ms: 0,
        message: 'Timed out',
        message_key: 'Timed out',
        recorded: false,
      },
    ],
    skipped_channels: 2,
  },
}

function rateLimited() {
  const key = 'This model was just checked. Try again in a few seconds'
  return new AxiosError(
    'Request failed with status code 429',
    'ERR_BAD_REQUEST',
    undefined,
    undefined,
    {
      data: { success: false, message: key, message_key: key },
      status: 429,
      statusText: '',
      headers: new AxiosHeaders({ 'Retry-After': '7' }),
      config: { headers: new AxiosHeaders() },
    }
  )
}

let client: QueryClient
let metricsAnswers: PerformanceMetricsData[]

beforeEach(() => {
  client = createAppQueryClient()
  metricsAnswers = [NO_METRICS]
  vi.spyOn(toast, 'error').mockReturnValue('toast')
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url !== '/api/perf-metrics') throw new Error(`unexpected ${url}`)
    // Each read takes the next answer and then repeats the last one.
    const data =
      metricsAnswers.length > 1 ? metricsAnswers.shift() : metricsAnswers[0]
    return { data }
  })
})

afterEach(() => {
  client.clear()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
})

function renderPerformance(user: AuthUser | null) {
  useAuthStore.getState().auth.setUser(user)
  render(
    <QueryClientProvider client={client}>
      <ModelDetailsPerformance model={model} />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

function metricsReads() {
  return vi
    .mocked(api.get)
    .mock.calls.filter(([url]) => url === '/api/perf-metrics').length
}

describe('one-click model probe', () => {
  it.each([
    { who: 'root', user: ROOT, visible: true },
    {
      who: 'an admin holding channel:operate',
      user: admin(true),
      visible: true,
    },
    {
      who: 'an admin without channel:operate',
      user: admin(false),
      visible: false,
    },
    {
      who: 'a common user whose stored matrix holds channel:operate',
      user: {
        id: 3,
        username: 'user',
        role: ROLE.USER,
        permissions: { admin_permissions: { channel: { operate: true } } },
      },
      visible: false,
    },
    { who: 'a guest', user: null, visible: false },
  ])('is offered to $who: $visible', async (testCase) => {
    renderPerformance(testCase.user)

    // A model without data is exactly when the probe is needed.
    expect(
      await screen.findByText(
        'Performance data is not yet available for this model.'
      )
    ).toBeVisible()
    const button = screen.queryByRole('button', { name: 'Check now' })
    if (testCase.visible) {
      expect(button).toBeEnabled()
    } else {
      expect(button).not.toBeInTheDocument()
    }
  })

  it('shows a green day without incidents for a model without data where idle periods are green', async () => {
    metricsAnswers = [
      {
        success: true,
        data: {
          ...NO_METRICS.data,
          window_end: 1789387200,
          idle_status_color: 'green',
        },
      },
    ]
    renderPerformance(ROOT)

    expect(
      await screen.findByText('No incidents in the last 24 hours')
    ).toBeVisible()
    const bars = screen.getByRole('img', { name: 'No issues' }).children
    expect(bars).toHaveLength(24)
    for (const bar of bars) expect(bar).toHaveClass('bg-emerald-500')
    expect(
      screen.queryByText(
        'Performance data is not yet available for this model.'
      )
    ).not.toBeInTheDocument()
    expect(screen.queryByText(/%|—/)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Check now' })).toBeEnabled()
  })

  it('keeps the no-data note for a model without data where idle periods are gray', async () => {
    metricsAnswers = [
      {
        success: true,
        data: { ...NO_METRICS.data, idle_status_color: 'gray' },
      },
    ]
    renderPerformance(ROOT)

    expect(
      await screen.findByText(
        'Performance data is not yet available for this model.'
      )
    ).toBeVisible()
    expect(
      screen.queryByText('No incidents in the last 24 hours')
    ).not.toBeInTheDocument()
  })

  it('shows loading for the first read only: after a failure the no-data note stays while it is read again', async () => {
    const note = 'Performance data is not yet available for this model.'
    let settle: (() => void) | undefined
    vi.mocked(api.get).mockImplementation(
      () =>
        new Promise((_resolve, reject) => {
          settle = () => reject(new Error('metrics unavailable'))
        })
    )
    client.setDefaultOptions({ queries: { retry: false } })
    renderPerformance(ROOT)

    expect(screen.getByText('Loading...')).toBeVisible()
    expect(screen.queryByText(note)).not.toBeInTheDocument()

    settle?.()
    expect(await screen.findByText(note)).toBeVisible()

    const reads = metricsReads()
    void client.refetchQueries({ queryKey: ['perf-metrics', MODEL] })
    await waitFor(() => expect(metricsReads()).toBe(reads + 1))
    await waitFor(() => expect(client.isFetching()).toBe(1))
    expect(screen.getByText(note)).toBeVisible()
    expect(screen.queryByText('Loading...')).not.toBeInTheDocument()
    settle?.()
    await waitFor(() => expect(client.isFetching()).toBe(0))
  })

  it('lists every channel result in test order with the totals', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({ data: PROBE_ANSWER })
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    expect(await screen.findByText('1 of 4 channels succeeded')).toBeVisible()
    expect(screen.getByText('Channels not checked: 2')).toBeVisible()
    expect(post).toHaveBeenCalledWith('/api/perf-metrics/probe', {
      model: MODEL,
    })
    const items = within(
      screen.getByRole('list', { name: '1 of 4 channels succeeded' })
    ).getAllByRole('listitem')
    expect(items.map((item) => item.firstElementChild?.textContent)).toEqual([
      'openai-main#12Success1.23s',
      'backup#7Failed312ms',
      'novelai#4Failed80ms',
      'slow#9Failed',
    ])
    const [ok, unauthorized, busy, timedOut] = items
    // Upstream text is shown in full, exactly as written.
    expect(
      within(unauthorized).getByText(
        'bad response status code 401, message: invalid api key. Retry later, body: {"error":{}}'
      )
    ).toBeVisible()
    // A message the server wrote itself is translated with its params.
    expect(within(busy).getByText('Channel #4 account is busy')).toBeVisible()
    expect(within(timedOut).getByText('Timed out')).toBeVisible()
    // A success has no message line.
    expect(ok.children).toHaveLength(1)
  })

  it('shows an upstream rejection as answered and counts it as the status does', async () => {
    const rejected: PerfProbeResponse = {
      success: true,
      message: '',
      data: {
        model: MODEL,
        results: [
          {
            channel_id: 3,
            channel_name: 'gemini',
            success: false,
            latency_ms: 2100,
            message:
              "bad response status code 400, message: Invalid value for 'temperature'",
            recorded: true,
            counts_as_success: true,
          },
          {
            channel_id: 5,
            channel_name: 'dead',
            success: false,
            latency_ms: 90,
            message: 'bad response status code 503, message: overloaded',
            recorded: true,
            counts_as_success: false,
          },
        ],
        skipped_channels: 0,
      },
    }
    vi.spyOn(api, 'post').mockResolvedValue({ data: rejected })
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    const items = within(
      await screen.findByRole('list', { name: '1 of 2 channels succeeded' })
    ).getAllByRole('listitem')
    expect(items.map((item) => item.firstElementChild?.textContent)).toEqual([
      'gemini#3Answered (rejected upstream)2.10s',
      'dead#5Failed90ms',
    ])
    // The upstream's reason is still shown.
    expect(
      within(items[0]).getByText(
        "bad response status code 400, message: Invalid value for 'temperature'"
      )
    ).toBeVisible()
  })

  it('reads the card summaries and the drawer metrics again after a probe', async () => {
    vi.spyOn(api, 'post').mockResolvedValue({ data: PROBE_ANSWER })
    const summaryKey = ['perf-metrics-summary', 6]
    client.setQueryData(summaryKey, {
      success: true,
      data: { models: [], bucket_seconds: 300 },
    })
    const user = renderPerformance(ROOT)
    const button = await screen.findByRole('button', { name: 'Check now' })
    expect(metricsReads()).toBe(1)

    await user.click(button)

    await screen.findByText('1 of 4 channels succeeded')

    expect(client.getQueryState(summaryKey)?.isInvalidated).toBe(true)
    await waitFor(() => expect(metricsReads()).toBe(2))
  })

  it('reads the drawer metrics anew after a probe while a minute read sent before it is under way', async () => {
    // The real request layer, which merges identical requests under way.
    vi.mocked(api.get).mockRestore()
    const originalAdapter = api.defaults.adapter
    const answers: ((data: PerformanceMetricsData) => void)[] = []
    let reads = 0
    api.defaults.adapter = async (config) => {
      if (config.url !== '/api/perf-metrics') {
        throw new Error(`unexpected ${config.url}`)
      }
      reads += 1
      const data =
        reads === 1
          ? NO_METRICS
          : await new Promise<PerformanceMetricsData>((resolve) => {
              answers.push(resolve)
            })
      return { data, status: 200, statusText: 'OK', headers: {}, config }
    }
    try {
      vi.spyOn(api, 'post').mockResolvedValue({ data: PROBE_ANSWER })
      const user = renderPerformance(ROOT)
      const button = await screen.findByRole('button', { name: 'Check now' })
      await waitFor(() =>
        expect(client.getQueryState(['perf-metrics', MODEL])?.status).toBe(
          'success'
        )
      )
      // The minute read starts and has not answered when the probe does.
      void client.refetchQueries({ queryKey: ['perf-metrics', MODEL] })
      await waitFor(() => expect(answers).toHaveLength(1))

      await user.click(button)
      await screen.findByText('1 of 4 channels succeeded')

      await waitFor(() => expect(answers).toHaveLength(2))
      answers[0](NO_METRICS)
      answers[1](RECORDED_METRICS)
      expect(await screen.findByText('Per-group performance')).toBeVisible()
    } finally {
      api.defaults.adapter = originalAdapter
    }
  })

  it('keeps the results on screen when the first data of the model arrives after the probe', async () => {
    metricsAnswers = [NO_METRICS, RECORDED_METRICS]
    vi.spyOn(api, 'post').mockResolvedValue({ data: PROBE_ANSWER })
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    expect(await screen.findByText('Per-group performance')).toBeVisible()
    expect(screen.getByText('1 of 4 channels succeeded')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Check now' })).toBeEnabled()
  })

  it('shows Checking on a disabled button while the probe runs', async () => {
    let answer: (value: { data: PerfProbeResponse }) => void = () => undefined
    vi.spyOn(api, 'post').mockReturnValue(
      new Promise((resolve) => {
        answer = resolve
      })
    )
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    expect(screen.getByRole('button', { name: 'Checking' })).toBeDisabled()
    answer({ data: PROBE_ANSWER })
    expect(
      await screen.findByRole('button', { name: 'Check now' })
    ).toBeEnabled()
  })

  it('shows the refusal of a repeated probe next to the button without a toast', async () => {
    vi.spyOn(api, 'post').mockRejectedValue(rateLimited())
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'This model was just checked. Try again in a few seconds'
    )
    expect(toast.error).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Check now' })).toBeEnabled()
    expect(screen.queryByRole('list')).not.toBeInTheDocument()
  })

  it('shows the server reason when no enabled channel serves the model', async () => {
    const key = 'No enabled channel serves this model'
    vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: false, message: key, message_key: key },
    })
    const user = renderPerformance(ROOT)

    await user.click(await screen.findByRole('button', { name: 'Check now' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(key)
    expect(toast.error).not.toHaveBeenCalled()
    expect(metricsReads()).toBe(1)
  })
})
