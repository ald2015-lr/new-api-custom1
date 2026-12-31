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
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import {
  AxiosError,
  AxiosHeaders,
  type InternalAxiosRequestConfig,
} from 'axios'
import type { ReactNode } from 'react'
import { toast } from 'sonner'
import {
  afterEach,
  beforeEach,
  describe,
  expect,
  test,
  vi,
  type Mock,
} from 'vitest'

import { refreshAuthentication } from '@/lib/auth-session'
import { api } from '@/lib/http-client'
import { createAppQueryClient } from '@/lib/query-client'
import { useAuthStore } from '@/stores/auth-store'

import { ModelDetails, ModelDetailsContent } from '../components/model-details'
import type { NovelAIPricing, PricingModel } from '../types'

const navigate = vi.hoisted(() => vi.fn())
// The model the page's route names.
const routeModelId = vi.hoisted(() => ({ value: 'alpha-model' }))
// The chunks of the Performance and API tabs record when they load.
const loaded = vi.hoisted(() => [] as string[])

vi.mock('@/components/layout', () => ({
  PublicLayout: (props: { children: ReactNode }) => <div>{props.children}</div>,
}))

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useParams: () => ({ modelId: routeModelId.value }),
  useSearch: () => ({}),
  useNavigate: () => navigate,
  useRouter: () => ({ state: { location: { href: '/pricing/alpha-model' } } }),
}))

vi.mock('@/lib/auth-session', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/auth-session')>()),
  refreshAuthentication: vi.fn(),
}))

vi.mock('../components/model-details-charts', () => {
  loaded.push('charts')
  return { LatencyTrendChart: () => null, UptimeTrendChart: () => null }
})

vi.mock('../components/model-details-code-sample', () => {
  loaded.push('code sample')
  return {
    ModelDetailsCodeSample: (props: { code: string }) => (
      <pre>{props.code}</pre>
    ),
  }
})

const model: PricingModel = {
  id: 1,
  model_name: 'alpha-model',
  quota_type: 0,
  model_ratio: 1,
  completion_ratio: 1,
  enable_groups: ['default'],
  group_ratio: { default: 1 },
  supported_endpoint_types: ['openai'],
}

function respond(config: InternalAxiosRequestConfig, data: unknown) {
  return { data, status: 200, statusText: 'OK', headers: {}, config }
}

function fail(config: InternalAxiosRequestConfig, status: number): never {
  throw new AxiosError(
    `Request failed with status code ${status}`,
    status >= 500 ? 'ERR_BAD_RESPONSE' : 'ERR_BAD_REQUEST',
    config,
    undefined,
    {
      data: { success: false, message: 'pricing unavailable' },
      status,
      statusText: '',
      headers: new AxiosHeaders(),
      config,
    }
  )
}

const originalAdapter = api.defaults.adapter
const originalAuth = useAuthStore.getState().auth
let client: QueryClient
let openErrorPage: Mock<() => void>
let pricingStatus: number[]
// Fields of the /api/pricing answer a test replaces or adds.
let pricingExtra: Record<string, unknown>
let perfMetrics: Record<string, unknown>

beforeEach(() => {
  loaded.length = 0
  pricingStatus = []
  pricingExtra = {}
  perfMetrics = { groups: [] }
  routeModelId.value = 'alpha-model'
  openErrorPage = vi.fn<() => void>()
  client = createAppQueryClient(openErrorPage)
  vi.spyOn(toast, 'error').mockReturnValue('toast')
  api.defaults.adapter = async (config) => {
    if (config.url === '/api/pricing') {
      const status = pricingStatus.shift()
      if (status) fail(config, status)
      return respond(config, {
        success: true,
        data: [model],
        vendors: [],
        group_ratio: { default: 1 },
        usable_group: { default: { desc: 'Default', ratio: 1 } },
        supported_endpoint: {
          openai: { path: '/v1/chat/completions', method: 'POST' },
        },
        auto_groups: [],
        ...pricingExtra,
      })
    }
    if (config.url === '/api/status') {
      return respond(config, { success: true, data: {} })
    }
    if (config.url?.startsWith('/api/perf-metrics')) {
      return respond(config, { success: true, data: perfMetrics })
    }
    throw new Error(`unexpected request ${config.url}`)
  }
})

afterEach(() => {
  // Unmount first: a page still on screen would react to the resets below.
  cleanup()
  api.defaults.adapter = originalAdapter
  client.clear()
  navigate.mockReset()
  useAuthStore.setState({ auth: originalAuth })
  vi.mocked(refreshAuthentication).mockReset()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function withClient(children: ReactNode) {
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

function renderContent() {
  return render(
    withClient(
      <ModelDetailsContent
        model={model}
        groupRatio={{ default: 1 }}
        usableGroup={{ default: { desc: 'Default', ratio: 1 } }}
        endpointMap={{
          openai: { path: '/v1/chat/completions', method: 'POST' },
        }}
        autoGroups={[]}
        priceRate={1}
        usdExchangeRate={1}
        tokenUnit='M'
      />
    )
  )
}

describe('model details tabs', () => {
  test('the charts and the code highlighter load only for their tabs, from resting the pointer or focus on them', async () => {
    const user = userEvent.setup()
    renderContent()
    await screen.findByRole('tab', { name: 'Overview' })
    expect(loaded).toEqual([])

    const performanceTab = screen.getByRole('tab', { name: 'Performance' })
    fireEvent.pointerEnter(performanceTab)
    expect(loaded).toEqual([])
    await waitFor(() => expect(loaded).toEqual(['charts']))
    fireEvent.pointerLeave(performanceTab)

    const apiTab = screen.getByRole('tab', { name: 'API' })
    act(() => apiTab.focus())
    await waitFor(() => expect(loaded).toEqual(['charts', 'code sample']))

    await user.click(apiTab)
    expect(
      await screen.findByText(/chat\/completions/, { selector: 'pre' })
    ).toBeVisible()
  })
})

describe('model details overview without requests', () => {
  test('reads no incidents, not dashes, where idle periods are green', async () => {
    perfMetrics = { summary: null, groups: [], idle_status_color: 'green' }
    renderContent()

    expect(
      await screen.findByText('No incidents in the last 24 hours')
    ).toBeVisible()
    expect(screen.queryByText('—')).not.toBeInTheDocument()
    expect(screen.queryByText('Average latency')).not.toBeInTheDocument()
  })

  test('keeps the dashes where idle periods are gray', async () => {
    perfMetrics = { summary: null, groups: [], idle_status_color: 'gray' }
    renderContent()

    await waitFor(() =>
      expect(
        client.getQueryState(['perf-metrics', 'alpha-model'])?.status
      ).toBe('success')
    )
    expect(screen.getByText('Average latency')).toBeVisible()
    expect(screen.getAllByText('—')).toHaveLength(3)
    expect(
      screen.queryByText('No incidents in the last 24 hours')
    ).not.toBeInTheDocument()
  })
})

describe('model details page', () => {
  test('a failed pricing request shows an error with a retry, not "Model not found"', async () => {
    const user = userEvent.setup()
    pricingStatus.push(500)
    render(withClient(<ModelDetails />))

    expect(
      await screen.findByText('Failed to load model pricing')
    ).toBeVisible()
    expect(screen.queryByText('Model not found')).not.toBeInTheDocument()
    expect(openErrorPage).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: 'Retry' }))

    expect(
      await screen.findByRole('tab', { name: 'Overview' })
    ).toBeInTheDocument()
  })

  test('a signed-in 401 whose session refresh fails for a moment shows the error with a retry, not the sign-in page', async () => {
    useAuthStore.setState({
      auth: {
        ...originalAuth,
        user: { id: 7, username: 'alice', role: 1 },
        accessToken: 'expired-access-token',
      },
    })
    vi.mocked(refreshAuthentication).mockResolvedValue({
      kind: 'transient_error',
      error: new Error('refresh rate limited'),
    })
    pricingStatus.push(401)
    render(withClient(<ModelDetails />))

    expect(
      await screen.findByText('Failed to load model pricing')
    ).toBeVisible()
    expect(screen.getByRole('button', { name: 'Retry' })).toBeVisible()
    expect(navigate).not.toHaveBeenCalled()
  })

  test('an anonymous 401 (sign-in required) sends the visitor to sign in and back', async () => {
    pricingStatus.push(401)
    render(withClient(<ModelDetails />))

    await waitFor(() =>
      expect(navigate).toHaveBeenCalledWith({
        to: '/sign-in',
        search: { redirect: '/pricing/alpha-model' },
        replace: true,
      })
    )
    expect(refreshAuthentication).not.toHaveBeenCalled()
    expect(toast.error).not.toHaveBeenCalled()
  })

  test('an anonymous 403 (model square switched off) sends the visitor home', async () => {
    pricingStatus.push(403)
    render(withClient(<ModelDetails />))

    await waitFor(() =>
      expect(navigate).toHaveBeenCalledWith({ to: '/', replace: true })
    )
    expect(toast.error).not.toHaveBeenCalled()
    expect(screen.queryByText('Model not found')).not.toBeInTheDocument()
  })
})

// The NovelAI price table /api/pricing sends while it prices NovelAI
// requests, in USD.
const novelAIPricing = {
  enabled: true,
  unlimited_image: 0.003,
  v5_medium_image: 0.008,
  v5_image: 0.014,
  v5_long_image: 0.016,
  precise_reference: 0.017,
  upscale: 0.012,
  anlas: 0.0031,
}

const naiModel: PricingModel = {
  ...model,
  id: 2,
  model_name: 'nai-diffusion-4-5-full',
  quota_type: 1,
  model_price: 0.003,
}

function renderModelContent(
  shown: PricingModel,
  pricing: NovelAIPricing | undefined
) {
  return render(
    withClient(
      <ModelDetailsContent
        model={shown}
        groupRatio={{ default: 1 }}
        usableGroup={{ default: { desc: 'Default', ratio: 1 } }}
        endpointMap={{
          openai: { path: '/v1/chat/completions', method: 'POST' },
        }}
        autoGroups={[]}
        novelAIPricing={pricing}
        priceRate={1}
        usdExchangeRate={1}
        tokenUnit='M'
      />
    )
  )
}

function novelAITableRow(label: string) {
  const term = screen.getByText(label, { selector: 'dt' })
  return term.parentElement as HTMLElement
}

describe('a group whose ratio is 0', () => {
  function renderPrices(pricing: Partial<PricingModel>) {
    render(
      withClient(
        <ModelDetailsContent
          model={{ ...model, ...pricing, enable_groups: ['default', 'free'] }}
          groupRatio={{ default: 1, free: 0 }}
          usableGroup={{
            default: { desc: 'Default', ratio: 1 },
            free: { desc: 'Free', ratio: 0 },
          }}
          endpointMap={{
            openai: { path: '/v1/chat/completions', method: 'POST' },
          }}
          autoGroups={[]}
          priceRate={1}
          usdExchangeRate={1}
          tokenUnit='M'
        />
      )
    )
  }

  test('is listed at 0x where the model has a ratio price', async () => {
    renderPrices({})

    expect(await screen.findByRole('row', { name: /free/ })).toHaveTextContent(
      /0x.*\$0(?![.\d])/
    )
  })

  test('is listed at 0x and $0 where an expression prices the model', async () => {
    renderPrices({
      billing_mode: 'tiered_expr',
      billing_expr: 'tier("base", p * 3 + c * 15)',
    })

    const ratio = await screen.findByText('0x')
    const table = ratio.closest('div.border')
    expect(table).toHaveTextContent('free')
    expect(table).toHaveTextContent(/\$0(?![.\d])/)
    expect(table).not.toHaveTextContent(/\$3|\$15/)
  })
})

describe('NovelAI price table note', () => {
  test('a nai-diffusion model lists the NovelAI price table under its price', async () => {
    renderModelContent(naiModel, novelAIPricing)

    expect(await screen.findByText('NovelAI price table')).toBeVisible()
    expect(
      screen.getByText(
        /The price above is one image within the free size \(up to 1 MP\) at the model's default steps/
      )
    ).toBeVisible()
    // Without a floor in the answer, no floor is claimed.
    expect(screen.queryByText(/Group ratios below/)).not.toBeInTheDocument()
    expect(novelAITableRow('V4.5, V4, V3 and Furry image')).toHaveTextContent(
      '$0.003per image'
    )
    expect(novelAITableRow('V5 Full Medium image')).toHaveTextContent(
      '$0.008per image'
    )
    expect(novelAITableRow('V5 image, up to 23 steps')).toHaveTextContent(
      '$0.014per image'
    )
    expect(novelAITableRow('V5 image, 24 to 28 steps')).toHaveTextContent(
      '$0.016per image'
    )
    expect(novelAITableRow('Precise Reference')).toHaveTextContent(
      '$0.017per reference'
    )
    expect(novelAITableRow('2x upscale')).toHaveTextContent('$0.012per image')
    expect(
      novelAITableRow('Further images, larger sizes, more steps, HD')
    ).toHaveTextContent('$0.0031per NovelAI Anlas')
  })

  test('a nai-diffusion model prices a group below the NovelAI floor at the floor, and a free group at 0', async () => {
    render(
      withClient(
        <ModelDetailsContent
          model={{ ...naiModel, enable_groups: ['default', 'vip', 'free'] }}
          groupRatio={{ default: 1, vip: 0.5, free: 0 }}
          usableGroup={{
            default: { desc: 'Default', ratio: 1 },
            vip: { desc: 'VIP', ratio: 0.5 },
            free: { desc: 'Free', ratio: 0 },
          }}
          endpointMap={{
            openai: { path: '/v1/chat/completions', method: 'POST' },
          }}
          autoGroups={[]}
          novelAIPricing={{ ...novelAIPricing, min_group_ratio: 0.8 }}
          priceRate={1}
          usdExchangeRate={1}
          tokenUnit='M'
        />
      )
    )

    expect(
      await screen.findByText(/Group ratios below 0\.8x are billed at 0\.8x\./)
    ).toBeVisible()
    expect(screen.getByRole('row', { name: /vip/ })).toHaveTextContent(
      /0\.8x.*\$0\.0024/
    )
    expect(screen.getByRole('row', { name: /default/ })).toHaveTextContent(
      /1x.*\$0\.003/
    )
    expect(screen.getByRole('row', { name: /free/ })).toHaveTextContent(
      /\$0(?![.\d])/
    )
  })

  test('another model keeps its group ratios under the NovelAI floor', async () => {
    render(
      withClient(
        <ModelDetailsContent
          model={{
            ...model,
            quota_type: 1,
            model_price: 0.003,
            enable_groups: ['default', 'vip'],
          }}
          groupRatio={{ default: 1, vip: 0.5 }}
          usableGroup={{
            default: { desc: 'Default', ratio: 1 },
            vip: { desc: 'VIP', ratio: 0.5 },
          }}
          endpointMap={{
            openai: { path: '/v1/chat/completions', method: 'POST' },
          }}
          autoGroups={[]}
          novelAIPricing={{ ...novelAIPricing, min_group_ratio: 0.8 }}
          priceRate={1}
          usdExchangeRate={1}
          tokenUnit='M'
        />
      )
    )

    expect(await screen.findByRole('row', { name: /vip/ })).toHaveTextContent(
      /0\.5x.*\$0\.0015/
    )
  })

  test('another model, or a nai-diffusion model without the table, shows no NovelAI price table', async () => {
    renderModelContent(model, novelAIPricing)
    expect(await screen.findByRole('tab', { name: 'Overview' })).toBeVisible()
    expect(screen.queryByText('NovelAI price table')).not.toBeInTheDocument()
    cleanup()

    renderModelContent(naiModel, undefined)
    expect(await screen.findByRole('tab', { name: 'Overview' })).toBeVisible()
    expect(screen.queryByText('NovelAI price table')).not.toBeInTheDocument()
  })

  test.each([
    [true, true],
    [false, false],
  ])(
    'the model page of a nai-diffusion model shows the table sent by /api/pricing with enabled %s: %s',
    async (enabled, shown) => {
      routeModelId.value = naiModel.model_name
      pricingExtra = {
        data: [model, naiModel],
        novelai_pricing: { ...novelAIPricing, enabled },
      }
      render(withClient(<ModelDetails />))

      expect(
        await screen.findByRole('tab', { name: 'Overview' })
      ).toBeInTheDocument()
      if (shown) {
        expect(screen.getByText('NovelAI price table')).toBeVisible()
      } else {
        expect(
          screen.queryByText('NovelAI price table')
        ).not.toBeInTheDocument()
      }
    }
  )
})
