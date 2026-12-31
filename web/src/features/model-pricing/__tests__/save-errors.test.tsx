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
import {
  QueryClientProvider,
  QueryObserver,
  type QueryClient,
} from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AxiosError, AxiosHeaders, type AxiosAdapter } from 'axios'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/http-client'
import { createAppQueryClient } from '@/lib/query-client'
import { AUTH_RESPONSE_USER_MISMATCH } from '@/lib/response-identity'
import { AuthOperationError } from '@/lib/secure-verification'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'
import { usePricingPreferencesStore } from '@/stores/pricing-preferences-store'

import {
  getModelPricing,
  lookUpSave,
  mergeModelPricing,
  refreshAfterPricingSave,
  saveBulkPricingConversion,
  saveModelPricing,
  UnansweredSaveError,
  type ModelPricingConfig,
} from '../api'
import { ModelPricingPanel } from '../model-pricing-panel'
import { pricingOptions } from '../pricing'

const originalAdapter = api.defaults.adapter
let client: QueryClient | undefined

afterEach(() => {
  client?.clear()
  api.defaults.adapter = originalAdapter
  useAuthStore.getState().auth.setUser(null)
  localStorage.clear()
  vi.restoreAllMocks()
})

it.each([200, 400])(
  'shows the backend pricing error once, preserves the draft, and reports a new attempt separately (HTTP %i)',
  async (status) => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'administrator', role: 100 })
    usePricingPreferencesStore.setState({ currency: 'USD' })
    const values = {
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr': 'tier("standard", p * 1 + c * 2)',
    }
    const snapshot: ModelPricingConfig = {
      entries: [
        {
          model_name: 'example',
          version: 'v1',
          configured: values,
          effective: values,
        },
      ],
      options: pricingOptions({}),
      empty_version: 'empty',
    }
    const message = 'model_pricing: expression validation failed (1:18)'
    const notify = vi.spyOn(toast, 'error').mockReturnValue('pricing-error')
    const requests: unknown[] = []
    const adapter: AxiosAdapter = async (config) => {
      if (
        config.method === 'get' &&
        ['/api/status', '/api/pricing'].includes(config.url ?? '')
      ) {
        const data =
          config.url === '/api/status'
            ? { success: true, data: {} }
            : { success: true, data: [], vendors: [] }
        return { data, status: 200, statusText: 'OK', headers: {}, config }
      }
      if (
        config.method === 'get' &&
        config.url === '/api/option/model_pricing'
      ) {
        return {
          data: { success: true, data: snapshot },
          status: 200,
          statusText: 'OK',
          headers: {},
          config,
        }
      }
      if (
        config.method === 'post' &&
        config.url === '/api/option/model_pricing'
      ) {
        requests.push(config.data)
        const response = {
          data: { success: false, message },
          status,
          statusText: 'Error',
          headers: {},
          config,
        }
        if (status === 400) {
          throw new AxiosError(
            'Request failed with status code 400',
            'ERR_BAD_REQUEST',
            config,
            undefined,
            response
          )
        }
        return response
      }
      throw new Error(`Unexpected request: ${config.method} ${config.url}`)
    }
    api.defaults.adapter = adapter
    client = createAppQueryClient()
    render(
      <QueryClientProvider client={client}>
        <ModelPricingPanel modelName='example' />
      </QueryClientProvider>
    )
    const user = userEvent.setup()
    const price = await screen.findByRole('textbox', {
      name: 'Input price',
    })
    await user.clear(price)
    await user.type(price, '3')
    const save = screen.getByRole('button', { name: 'Save model prices' })
    await user.click(save)
    await waitFor(() =>
      expect(notify.mock.calls.map(([text]) => text)).toEqual([message])
    )
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(price).toHaveValue('3')
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() =>
      expect(notify.mock.calls.map(([text]) => text)).toEqual([
        message,
        message,
      ])
    )
    expect(requests).toHaveLength(2)
    expect(requests[0]).toContain('p * 3')
  }
)

it('edits the price the server has, not one kept from an earlier visit', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'administrator', role: 100 })
  usePricingPreferencesStore.setState({ currency: 'USD' })
  const config = (ModelPrice: number) => ({
    entries: [
      {
        model_name: 'example',
        version: String(ModelPrice),
        configured: { ModelPrice },
        effective: { ModelPrice },
      },
    ],
    options: pricingOptions({}),
    empty_version: 'empty',
  })
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: url === '/api/option/model_pricing' ? config(0.77) : [],
      vendors: [],
    },
  }))
  client = createAppQueryClient()
  client.setQueryData(['model-pricing-config', 'example'], config(0.04))
  render(
    <QueryClientProvider client={client}>
      <ModelPricingPanel modelName='example' />
    </QueryClientProvider>
  )
  expect(
    await screen.findByRole('textbox', { name: 'Fixed price' })
  ).toHaveValue('0.77')
})

describe('a save whose answer does not arrive', () => {
  const changes = [
    {
      model_name: 'example',
      expected_version: 'v1',
      pricing: { ModelPrice: 2 },
    },
  ]
  const entry = {
    model_name: 'example',
    version: 'v2',
    configured: { ModelPrice: 2 },
    effective: { ModelPrice: 2 },
  }
  const noAnswer = () => new AxiosError('Network Error', 'ERR_NETWORK')
  const gatewayTimeout = () =>
    new AxiosError(
      'Request failed with status code 504',
      'ERR_BAD_RESPONSE',
      undefined,
      undefined,
      {
        data: '<html>504</html>',
        status: 504,
        statusText: 'Gateway Timeout',
        headers: {},
        config: { headers: new AxiosHeaders() },
      }
    )
  const failsAtOnce = async (): Promise<never> => {
    throw noAnswer()
  }
  const failsAfterAMinute = () =>
    new Promise<never>((_resolve, reject) => {
      setTimeout(
        () => reject(new AxiosError('timeout', 'ECONNABORTED')),
        60_000
      )
    })
  const checked = (notStored: string[]) => ({
    data: { success: true, data: { entries: [entry], not_stored: notStored } },
  })

  // The save and the look at what is stored are both POST requests.
  const save = vi.fn()
  const check = vi.fn()

  beforeEach(() => {
    vi.useFakeTimers()
    save.mockReset()
    check.mockReset()
    vi.spyOn(api, 'post').mockImplementation((...request) =>
      (request[0] === '/api/option/model_pricing' ? save : check)(...request)
    )
  })
  afterEach(() => vi.useRealTimers())

  it.each([
    ['a lost connection', noAnswer],
    ['a proxy timeout', gatewayTimeout],
  ])('is saved when the server has the prices (%s)', async (_name, error) => {
    save.mockRejectedValue(error())
    check
      .mockResolvedValueOnce(checked(['example']))
      .mockResolvedValue(checked([]))

    const saved = saveModelPricing(changes)
    await vi.runAllTimersAsync()

    await expect(saved).resolves.toEqual([entry])
    expect(check).toHaveBeenCalledTimes(2)
    expect(check).toHaveBeenLastCalledWith(
      '/api/option/model_pricing/check',
      { changes },
      expect.anything()
    )
  })

  it('is not saved when the server cannot be saving any more and has no prices', async () => {
    save.mockImplementation(failsAfterAMinute)
    check.mockResolvedValue(checked(['example']))

    const failure = expect(saveModelPricing(changes)).rejects.toThrow(
      'The server did not answer and the prices are not saved. Please try again.'
    )
    await vi.runAllTimersAsync()
    await failure
    expect(check).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['the server may still be saving', async () => checked(['example'])],
    ['the server cannot be asked either', failsAtOnce],
  ])('is not known yet while %s', async (_name, answer) => {
    save.mockRejectedValue(noAnswer())
    check.mockImplementation(answer)

    const failure = expect(saveModelPricing(changes)).rejects.toThrow(
      'it is not known yet whether the prices were saved. You can safely save the same prices again.'
    )
    await vi.runAllTimersAsync()
    await failure
  })

  const databaseGone = () =>
    new AxiosError('failed', 'ERR_BAD_RESPONSE', undefined, undefined, {
      data: {
        success: false,
        message: 'not known',
        message_key:
          'The database connection dropped while saving and it is not known whether the change was stored. Reload before you try again',
      },
      status: 500,
      statusText: 'Error',
      headers: {},
      config: { headers: new AxiosHeaders() },
    })
  const answeredForAnotherUser = () =>
    new AuthOperationError('blocked', AUTH_RESPONSE_USER_MISMATCH)

  it.each([
    ['the server lost its database during the save', databaseGone],
    ['the answer was for somebody else', answeredForAnotherUser],
    ['a proxy answers with a page of its own', undefined],
  ])('is looked up when %s', async (_name, error) => {
    if (error) save.mockRejectedValue(error())
    else save.mockResolvedValue({ data: '<html>Please sign in</html>' })
    check.mockResolvedValue(checked([]))
    await expect(saveModelPricing(changes)).resolves.toEqual([entry])
  })

  it('says that saving again is safe when neither the server nor the look can tell', async () => {
    save.mockRejectedValue(databaseGone())
    check.mockImplementation(failsAtOnce)

    const failure = saveModelPricing(changes).catch(getServerErrorMessage)
    await vi.runAllTimersAsync()
    expect(await failure).toContain(
      'You can safely save the same prices again.'
    )
  })

  it('stays open when a model of the save has another price since', async () => {
    const sent = [
      ...changes,
      { ...changes[0], model_name: 'overtaken', expected_version: 'v1' },
    ]
    save.mockImplementation(failsAfterAMinute)
    check.mockResolvedValue(checked(['overtaken']))

    const failure = saveModelPricing(sent).catch((error: unknown) => error)
    await vi.runAllTimersAsync()

    const error = await failure
    expect(error).toBeInstanceOf(UnansweredSaveError)
    if (!(error instanceof UnansweredSaveError)) return
    await expect(lookUpSave(error.save)).resolves.toEqual({
      stored: { names: ['example'], complete: false, entries: [entry] },
      isOver: true,
    })
  })

  it('does not ask when the server itself refused the save', async () => {
    save.mockRejectedValue(
      new AxiosError('failed', 'ERR_BAD_RESPONSE', undefined, undefined, {
        data: { success: false, message: 'Nothing was saved' },
        status: 500,
        statusText: 'Error',
        headers: {},
        config: { headers: new AxiosHeaders() },
      })
    )
    await expect(saveModelPricing(changes)).rejects.toThrow()
    expect(check).not.toHaveBeenCalled()
  })

  const free = 'tier("base", p * 0 + c * 0)'
  const preview = {
    dry_run: true,
    converted: [{ model: 'example', expression: 'tier("base", p * 1)' }],
    skipped: [],
    // It charges nothing before and after, and can be converted every time.
    suspicious: [
      {
        model: 'free',
        expression: free,
        legacy_pricing: { ModelRatio: 0 },
        replacement: free,
        reconverted: false,
      },
    ],
  }
  const priced = (model_name: string, expression: string) => ({
    model_name,
    version: expression,
    configured: {
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr': expression,
    },
    effective: {},
  })
  const read = (entries: unknown[]) => ({
    data: { success: true, data: { entries } },
  })

  it.each([
    ['not known yet', 'a moment', failsAtOnce],
    ['not saved', 'a minute', failsAfterAMinute],
  ])(
    'is %s when a bulk conversion got no answer for %s and the models have their old prices',
    async (outcome, _time, send) => {
      vi.spyOn(api, 'post').mockImplementationOnce(send)
      vi.spyOn(api, 'get').mockResolvedValue(
        read([{ ...entry, version: 'v1' }, priced('free', free)])
      )
      const failure = expect(
        saveBulkPricingConversion(preview)
      ).rejects.toThrow(outcome)
      await vi.runAllTimersAsync()
      await failure
    }
  )

  it('counts a bulk conversion as saved when the models have the expressions of the preview', async () => {
    const entries = [
      priced('example', 'tier("base", p * 1)'),
      priced('free', free),
    ]
    vi.spyOn(api, 'post').mockRejectedValueOnce(noAnswer())
    vi.spyOn(api, 'get').mockResolvedValue(
      read([...entries, priced('another', 'tier("base", p * 5)')])
    )
    const saved = saveBulkPricingConversion(preview)
    await vi.runAllTimersAsync()
    await expect(saved).resolves.toEqual({ ...preview, entries })
  })
})

describe('the prices after a save', () => {
  const values = (price: number) => ({
    configured: { ModelPrice: price },
    effective: { ModelPrice: price },
  })
  const config: ModelPricingConfig = {
    entries: [
      { model_name: 'first', version: 'v1', ...values(1) },
      { model_name: 'gone', version: 'v1', ...values(1) },
    ],
    options: {
      ...pricingOptions({}),
      ModelPrice: '{"first":1,"gone":1}',
      'billing_setting.plugin_billing_expr':
        '{"plug::first":"a","plug::x":"b"}',
    },
    empty_version: 'empty',
    problems: [{ key: 'ModelPrice', models: ['first', 'other'] }],
  }

  it('are the ones a new read would return', () => {
    const merged = mergeModelPricing(config, [
      { model_name: 'first', version: 'v2', ...values(2) },
      { model_name: 'gone', version: 'empty', configured: {}, effective: {} },
      {
        model_name: 'built-in',
        version: 'empty',
        configured: {},
        effective: {
          'billing_setting.billing_mode': 'tiered_expr',
          'billing_setting.billing_expr': 'tier("base", p * 1)',
        },
      },
      {
        model_name: 'served-task',
        version: 'empty',
        configured: {},
        effective: {},
        plugin_variants: [
          {
            plugin_key: 'plug',
            plugin_name: 'Plug',
            channel_ids: [3],
            usage_schema: {},
            configured: '',
            effective: '',
            compatible: true,
          },
        ],
      },
    ])
    expect(
      merged.entries.map((item) => [item.model_name, item.version])
    ).toEqual([
      ['built-in', 'empty'],
      ['first', 'v2'],
      ['served-task', 'empty'],
    ])
    const options = Object.fromEntries(
      Object.entries(merged.options).map(([key, text]) => [
        key,
        JSON.parse(text),
      ])
    )
    expect(options.ModelPrice).toEqual({ first: 2 })
    expect(options['billing_setting.billing_mode']).toEqual({
      'built-in': 'tiered_expr',
    })
    expect(options['billing_setting.plugin_billing_expr']).toEqual({
      'plug::x': 'b',
    })
    expect(merged.problems).toEqual([{ key: 'ModelPrice', models: ['other'] }])
  })

  it('are shown at once, and a read from before the save does not bring the old ones back', async () => {
    client = createAppQueryClient()
    const answers: ((config: ModelPricingConfig) => void)[] = []
    vi.spyOn(api, 'get').mockImplementation(
      () =>
        new Promise((resolve) => {
          answers.push((data) => resolve({ data: { success: true, data } }))
        })
    )
    const stop = new QueryObserver(client, {
      queryKey: ['model-pricing-config'],
      queryFn: () => getModelPricing(),
    }).subscribe(() => {})
    const shown = () =>
      client?.getQueryData<ModelPricingConfig>(['model-pricing-config'])
        ?.entries[0]
    answers[0](config)
    await waitFor(() => expect(shown()).toMatchObject({ version: 'v1' }))
    void client.refetchQueries({ queryKey: ['model-pricing-config'] })
    await waitFor(() => expect(answers).toHaveLength(2))

    refreshAfterPricingSave(client, [
      { model_name: 'first', version: 'v2', ...values(2) },
    ])
    expect(shown()).toMatchObject({ version: 'v2', ...values(2) })
    await waitFor(() => expect(answers).toHaveLength(3))
    answers[1](config)
    await Promise.resolve()
    expect(shown()).toMatchObject({ version: 'v2' })

    // What somebody else saved after it comes with the next read.
    answers[2]({
      ...config,
      entries: [{ model_name: 'first', version: 'v3', ...values(3) }],
    })
    await waitFor(() => expect(shown()).toMatchObject({ version: 'v3' }))
    stop()
  })
})
