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
  createRootRoute,
  createRoute,
  createRouter,
  Link,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import {
  refreshAfterPricingSave,
  type ModelPricingChange,
  type ModelPricingEntry,
} from '@/features/model-pricing/api'
import {
  PRICING_KEYS,
  type PricingValues,
} from '@/features/model-pricing/pricing'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'
import { usePricingPreferencesStore } from '@/stores/pricing-preferences-store'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { getBillingSectionContent } from '../../billing/section-registry.tsx'
import { SettingsPageProvider } from '../../components/settings-page-context'
import type { BillingSettings } from '../../types'

// The pricing endpoints of the server, reduced to what the page relies on:
// one version per model, a save that replaces the price of each model and
// answers with the saved prices, and a check that compares without saving.
class PricingServer {
  prices: Record<string, PricingValues> = {
    'chat-large': { ModelRatio: 1.5, CompletionRatio: 5, CacheRatio: 0.1 },
    'chat-small': {
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr':
        'len <= 1000 ? tier("short", p * 1 + c * 2) : tier("long", p * 2 + c * 4)',
    },
    'image-maker': { ModelPrice: 0.04 },
    'video-maker': { ModelPrice: 0.5 },
  }
  /** Built-in prices of models that have none of their own. */
  builtins: Record<string, PricingValues> = {}
  enabled = ['chat-large', 'chat-small', 'chat-new', 'task-new']
  vendors = [{ id: 1, name: 'Acme' }]
  vendorOf: Record<string, number> = { 'chat-large': 1, 'chat-new': 1 }
  status: Record<string, unknown> = {}
  conversion: Record<string, unknown> = {
    expression: 'tier("base", p * 3 + c * 9 + cr * 0.3)',
  }
  requests: { method: string; url: string }[] = []
  saves: ModelPricingChange[][] = []
  /** Ends the next save this way, after it was carried out. */
  failures: { save?: Error; check?: Error; option?: Error } = {}
  /** Carries out the save that `delayNextSave` made wait on its way here. */
  arrive?: () => void
  private isNextSaveDelayed = false

  entry(name: string): ModelPricingEntry {
    const configured = this.prices[name] ?? {}
    return {
      model_name: name,
      version: JSON.stringify(configured),
      configured,
      effective: this.prices[name] ?? this.builtins[name] ?? {},
      ...(['video-maker', 'task-new'].includes(name)
        ? { usage_schema: { seconds: { type: 'number', unit: 'second' } } }
        : {}),
    }
  }

  get = async (url: string, config?: { params?: unknown }) => {
    const params = config?.params
    const names =
      params instanceof URLSearchParams ? params.getAll('model') : []
    this.requests.push({ method: 'GET', url: `${url}?${names.join(',')}` })
    if (url === '/api/option/model_pricing') {
      const shown = { ...this.builtins, ...this.prices }
      const options = Object.fromEntries(
        PRICING_KEYS.map((key) => [
          key,
          JSON.stringify(
            Object.fromEntries(
              Object.entries(shown).flatMap(([name, price]) =>
                price[key] === undefined ? [] : [[name, price[key]]]
              )
            )
          ),
        ])
      )
      const listed = names.length > 0 ? names : Object.keys(shown)
      return {
        entries: listed.map((name) => this.entry(name)),
        options,
        empty_version: '{}',
      }
    }
    if (url === '/api/channel/models_enabled') return this.enabled
    if (url === '/api/status') return this.status
    return []
  }

  delayNextSave() {
    this.isNextSaveDelayed = true
  }

  wanted(change: ModelPricingChange): PricingValues {
    return change.reset ? {} : change.pricing
  }

  /** The models that do not have the price of their change. */
  notStored(changes: ModelPricingChange[]): string[] {
    return changes
      .filter(
        (change) =>
          this.entry(change.model_name).version !==
          JSON.stringify(this.wanted(change))
      )
      .map((change) => change.model_name)
  }

  answer(changes: ModelPricingChange[]) {
    return changes.map((change) => this.entry(change.model_name))
  }

  save = async (url: string, body: { changes: ModelPricingChange[] }) => {
    if (this.isNextSaveDelayed) {
      this.isNextSaveDelayed = false
      this.arrive = () => void this.save(url, body).catch(() => undefined)
      throw new Error('Network Error')
    }
    this.saves.push(body.changes)
    const open = new Set(this.notStored(body.changes))
    const conflicts = body.changes.filter(
      ({ model_name, expected_version }) =>
        open.has(model_name) &&
        expected_version !== this.entry(model_name).version
    )
    if (conflicts.length > 0) {
      const models = conflicts.map((change) => change.model_name)
      throw httpError(409, {
        success: false,
        message: 'model pricing changed',
        message_key:
          'The prices of {{models}} were changed in the meantime. Nothing was saved: reload the prices and make your change again.',
        message_params: { models: models.join(', ') },
        data: {
          errors: models.map((model_name) => ({
            model_name,
            code: 'conflict',
            message: `model pricing changed: ${model_name}`,
          })),
        },
      })
    }
    for (const change of body.changes) {
      this.prices[change.model_name] = this.wanted(change)
      if (Object.keys(this.wanted(change)).length === 0) {
        delete this.prices[change.model_name]
      }
    }
    const { save } = this.failures
    delete this.failures.save
    if (save) throw save
    return { entries: this.answer(body.changes) }
  }

  check = async (body: { changes: ModelPricingChange[] }) => {
    if (this.failures.check) throw this.failures.check
    return {
      entries: this.answer(body.changes),
      not_stored: this.notStored(body.changes),
    }
  }

  convertAll = async (body: {
    dry_run: boolean
    expected_versions?: Record<string, string>
  }) => {
    const names = Object.keys(this.prices).filter(
      (name) =>
        this.prices[name].ModelPrice !== undefined &&
        this.prices[name]['billing_setting.billing_mode'] !== 'tiered_expr'
    )
    const expression = (name: string) =>
      `tier("request", fixed(${this.prices[name].ModelPrice}))`
    const result = {
      dry_run: body.dry_run,
      converted: names.map((name) => ({
        model: name,
        expression: expression(name),
      })),
      skipped: [],
      suspicious: [],
    }
    if (!body.dry_run) {
      await this.save('', {
        changes: names.map((name) => ({
          model_name: name,
          expected_version:
            body.expected_versions?.[name] ?? this.entry(name).version,
          pricing: {
            ...this.prices[name],
            'billing_setting.billing_mode': 'tiered_expr',
            'billing_setting.billing_expr': expression(name),
          },
        })),
      })
    }
    return { ...result, entries: names.map((name) => this.entry(name)) }
  }

  /** How often the page read the prices of all models. */
  get fullReads(): number {
    return this.requests.filter(
      (request) => request.url === '/api/option/model_pricing?'
    ).length
  }
}

// What a response with an error status looks like to the console.
function httpError(status: number, data: unknown): Error {
  return Object.assign(new Error(`Request failed with status code ${status}`), {
    response: { status, data },
  })
}

let client: QueryClient
let server: PricingServer

beforeEach(() => {
  server = new PricingServer()
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
})

afterEach(() => {
  vi.useRealTimers()
  client.clear()
  localStorage.clear()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
  usePricingPreferencesStore.setState({ currency: 'USD' })
  useSystemConfigStore
    .getState()
    .setConfig({ currency: DEFAULT_CURRENCY_CONFIG })
})

// The settings the two pricing sections read; the prices come from the server.
const settings = {
  ...Object.fromEntries(
    [
      ...PRICING_KEYS,
      'GroupRatio',
      'TopupGroupRatio',
      'UserUsableGroups',
      'GroupGroupRatio',
      'group_ratio_setting.group_special_usable_group',
      'tool_price_setting.prices',
    ].map((key) => [key, '{}'])
  ),
  AutoGroups: '[]',
  MaxTokenAutoGroups: 1,
  DefaultUseAutoGroup: false,
  ExposeRatioEnabled: false,
} as BillingSettings

function Page() {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  const [section, setSection] = useState<'model-pricing' | 'group-pricing'>(
    'model-pricing'
  )
  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      <button type='button' onClick={() => setSection('model-pricing')}>
        Model section
      </button>
      <button type='button' onClick={() => setSection('group-pricing')}>
        Group section
      </button>
      {getBillingSectionContent(section, settings)}
    </SettingsPageProvider>
  )
}

async function openPage() {
  vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    if (url === '/api/pricing') {
      return {
        data: {
          success: true,
          vendors: server.vendors,
          data: Object.entries(server.vendorOf).map(([name, vendor]) => ({
            model_name: name,
            vendor_id: vendor,
          })),
        },
      }
    }
    return { data: { success: true, data: await server.get(url, config) } }
  })
  vi.spyOn(api, 'post').mockImplementation(async (url, body) => {
    if (url === '/api/option/model_pricing') {
      const data = await server.save(
        url,
        body as { changes: ModelPricingChange[] }
      )
      return { data: { success: true, data } }
    }
    server.requests.push({ method: 'POST', url })
    if (url.endsWith('/check')) {
      const data = await server.check(body as { changes: ModelPricingChange[] })
      return { data: { success: true, data } }
    }
    if (url.endsWith('/convert_all')) {
      const data = await server.convertAll(body as { dry_run: boolean })
      return { data: { success: true, data } }
    }
    return {
      data: {
        success: true,
        data: url.endsWith('/convert') ? server.conversion : { effective: {} },
      },
    }
  })
  vi.spyOn(api, 'put').mockImplementation(async (url) => {
    server.requests.push({ method: 'PUT', url })
    if (server.failures.option) throw server.failures.option
    return { data: { success: true } }
  })
  const root = createRootRoute({
    component: () => (
      <>
        <Link to='/about'>Another page</Link>
        <Link to='/'>Prices</Link>
        <Outlet />
      </>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({ getParentRoute: () => root, path: '/', component: Page }),
      createRoute({
        getParentRoute: () => root,
        path: '/about',
        component: () => <h1>Somewhere else</h1>,
      }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByRole('row', { name: /chat-large/ })
  await waitFor(() => expect(client.isFetching()).toBe(0))
  return userEvent.setup()
}

type User = Awaited<ReturnType<typeof openPage>>

const tick = (user: User, name: string) =>
  user.click(
    within(screen.getByRole('row', { name: new RegExp(name) })).getByRole(
      'checkbox'
    )
  )

async function search(user: User, text: string, gone: string) {
  const box = screen.getByPlaceholderText('Search models...')
  await user.clear(box)
  if (text) await user.type(box, text)
  await waitFor(() =>
    expect(
      screen.queryByRole('row', { name: new RegExp(gone) })
    ).not.toBeInTheDocument()
  )
}

async function openBatchDialog(user: User) {
  await user.click(screen.getByRole('button', { name: 'Change prices' }))
  return screen.findByRole('dialog', { name: /Change the price of/ })
}

async function confirmSave(user: User) {
  // An open editor has a second save button after the page's own.
  await user.click(
    screen.getAllByRole('button', { name: /Save model prices/ })[0]
  )
  const confirm = await screen.findByRole('alertdialog', {
    name: 'Confirm price changes',
  })
  await user.click(
    within(confirm).getByRole('button', { name: 'Confirm and save' })
  )
}

async function save(user: User) {
  await confirmSave(user)
  await waitFor(() =>
    expect(
      screen.queryByRole('alertdialog', { name: 'Confirm price changes' })
    ).not.toBeInTheDocument()
  )
  await waitFor(() => expect(client.isFetching()).toBe(0))
}

// Leaves the page and comes back within the time its list is kept.
async function reopenPage(user: User) {
  await user.click(screen.getByRole('link', { name: 'Another page' }))
  await screen.findByRole('heading', { name: 'Somewhere else' })
  await user.click(screen.getByRole('link', { name: 'Prices' }))
  await screen.findByRole('row', { name: /chat-large/ })
}

const priceRow = (name: string) =>
  screen.getByRole('row', { name: new RegExp(name) })

// An open editor may have one of its own below it.
const pageAlert = () => screen.getAllByRole('alert')[0]

// Puts the saved price of one model back into the draft.
async function withdrawChange(user: User, name: string) {
  await user.click(within(priceRow(name)).getByText(name))
  const change = await screen.findByRole('region', {
    name: 'Unsaved price changes',
  })
  await user.click(within(change).getByRole('button', { name: 'Undo changes' }))
}

const passTime = (milliseconds: number) =>
  act(() => vi.advanceTimersByTimeAsync(milliseconds))

// Saves while the server gives no answer, neither to the save nor, as long as
// server.failures.check is set, to the looks at what it has stored.
async function saveWithoutAnswer(user: User) {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  await confirmSave(user)
  await passTime(6_000)
  expect(await screen.findByRole('alert')).toHaveTextContent(
    /it is not known yet whether the prices were saved/
  )
}

// Raises the ticked models and leaves the new prices in the draft.
async function raise(user: User, names: string[], percent: string) {
  for (const name of names) await tick(user, name)
  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('tab', { name: 'Raise or lower' }))
  await user.type(within(dialog).getByLabelText('Change in %'), percent)
  await user.click(
    await within(dialog).findByRole('button', {
      name: `Apply to ${names.length} models`,
    })
  )
}

const restoreButton = () =>
  screen.queryByRole('button', {
    name: 'Restore prices from before the last save',
  })

it('raises models ticked in two searches from their saved price with one request', async () => {
  const user = await openPage()
  await search(user, 'chat', 'image-maker')
  await tick(user, 'chat-large')
  await tick(user, 'chat-small')
  await search(user, 'image', 'chat-large')
  await tick(user, 'image-maker')

  const bar = screen.getByRole('toolbar')
  expect(within(bar).getByLabelText('3 selected')).toBeVisible()
  expect(bar).toHaveTextContent('(2 hidden by the search or filter)')

  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('tab', { name: 'Raise or lower' }))
  await user.type(within(dialog).getByLabelText('Change in %'), '+10')
  expect(dialog).toHaveTextContent('New price = saved price × 1.1')
  expect(await within(dialog).findByRole('status')).toHaveTextContent(
    '3 models change, 0 already have this price, 0 are skipped.'
  )
  const row = within(dialog).getByRole('row', { name: /image-maker/ })
  expect(row).toHaveTextContent('$0.04')
  expect(row).toHaveTextContent('$0.044')
  await user.click(
    within(dialog).getByRole('button', { name: 'Apply to 3 models' })
  )
  expect(server.saves).toEqual([])

  const { fullReads } = server
  await save(user)
  // One save, and one read of the list for what others have changed.
  expect(server.saves).toHaveLength(1)
  expect(server.fullReads).toBe(fullReads + 1)
  expect(screen.getByRole('row', { name: /image-maker/ })).toHaveTextContent(
    '$0.044'
  )
  expect(screen.getByRole('button', { name: /Save model/ })).toBeDisabled()
  expect(
    Object.fromEntries(
      server.saves[0].map((change) => [change.model_name, change.pricing])
    )
  ).toEqual({
    'chat-large': { ModelRatio: 1.65, CompletionRatio: 5, CacheRatio: 0.1 },
    'chat-small': {
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr':
        'len <= 1000 ? tier("short", p * 1.1 + c * 2.2) : tier("long", p * 2.2 + c * 4.4)',
    },
    'image-maker': { ModelPrice: 0.044 },
  })
})

it('does not compound a percentage that is applied a second time before saving', async () => {
  const user = await openPage()
  for (const percent of ['10', '20']) {
    await tick(user, 'image-maker')
    const dialog = await openBatchDialog(user)
    await user.click(
      within(dialog).getByRole('tab', { name: 'Raise or lower' })
    )
    await user.type(within(dialog).getByLabelText('Change in %'), percent)
    if (percent === '20') {
      expect(
        await within(dialog).findByRole('list', {
          name: 'Check before you continue',
        })
      ).toHaveTextContent(/1 models already have an unsaved change/)
    }
    await user.click(
      await within(dialog).findByRole('button', { name: 'Apply to 1 models' })
    )
  }
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.048 })
})

it('sets one price in the site currency, prices an unpriced model and skips task models', async () => {
  server.status = { quota_display_type: 'CNY', usd_exchange_rate: 7 }
  usePricingPreferencesStore.setState({ currency: 'site' })
  const user = await openPage()
  expect(
    screen.queryByRole('row', { name: /chat-new/ })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: /Price status/ }))
  await user.click(await screen.findByRole('option', { name: /Unset price/ }))
  await user.keyboard('{Escape}')
  await tick(user, 'chat-new')
  await tick(user, 'task-new')
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(
    screen.queryByRole('row', { name: /chat-new/ })
  ).not.toBeInTheDocument()
  await tick(user, 'chat-small')

  const dialog = await openBatchDialog(user)
  const requests = server.requests.length
  await user.type(within(dialog).getByLabelText('Input price'), '7')
  await user.type(within(dialog).getByLabelText('Output price'), '21')
  await user.type(within(dialog).getByLabelText('Cache read price'), '0')
  expect(await within(dialog).findByRole('status')).toHaveTextContent(
    '2 models change, 0 already have this price, 1 are skipped.'
  )
  // The preview speaks the currency the price was entered in.
  expect(
    within(dialog).getByRole('row', { name: /chat-new/ })
  ).toHaveTextContent('Input¥7Output¥21Cache Read¥0')
  const skipped = within(dialog).getByRole('region', { name: 'Skipped models' })
  expect(skipped).toHaveTextContent('task-new')
  expect(skipped).toHaveTextContent('Task models are priced by usage.')
  expect(
    within(dialog).getByRole('list', { name: 'Check before you continue' })
  ).toHaveTextContent('1 models lose their tiers, time rules or request rules.')
  expect(server.requests).toHaveLength(requests)

  await user.click(
    within(dialog).getByRole('button', { name: 'Apply to 2 models' })
  )
  await save(user)
  const price = {
    'billing_setting.billing_mode': 'tiered_expr',
    'billing_setting.billing_expr': 'tier("base", p * 1 + c * 3 + cr * 0)',
  }
  expect(server.saves).toHaveLength(1)
  expect(server.prices['chat-new']).toEqual(price)
  expect(server.prices['chat-small']).toEqual(price)
  expect(server.prices['task-new']).toBeUndefined()
})

it('converts old ratios once and copies the resulting expression', async () => {
  const user = await openPage()
  await tick(user, 'chat-small')
  await tick(user, 'image-maker')
  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('tab', { name: 'Copy a model' }))
  await user.type(
    within(dialog).getByRole('combobox', { name: 'Copy the price of' }),
    'large'
  )
  expect(
    screen.queryByRole('option', { name: 'video-maker' })
  ).not.toBeInTheDocument()
  await user.click(await screen.findByRole('option', { name: 'chat-large' }))
  await user.click(
    await within(dialog).findByRole('button', { name: 'Apply to 2 models' })
  )
  await save(user)

  expect(
    server.requests.filter((request) => request.url.endsWith('/convert'))
  ).toHaveLength(1)
  for (const name of ['chat-small', 'image-maker']) {
    expect(server.prices[name]).toEqual({
      'billing_setting.billing_mode': 'tiered_expr',
      'billing_setting.billing_expr': 'tier("base", p * 3 + c * 9 + cr * 0.3)',
    })
  }
  expect(server.prices['chat-large']).toEqual({
    ModelRatio: 1.5,
    CompletionRatio: 5,
    CacheRatio: 0.1,
  })
})

it('shows why the server refuses a conversion and changes nothing', async () => {
  server.conversion = {
    unsupported_reason: 'Video pricing must be converted manually.',
  }
  const user = await openPage()
  await tick(user, 'image-maker')
  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('tab', { name: 'Copy a model' }))
  await user.type(
    within(dialog).getByRole('combobox', { name: 'Copy the price of' }),
    'large'
  )
  await user.click(await screen.findByRole('option', { name: 'chat-large' }))

  expect(await within(dialog).findByRole('alert')).toHaveTextContent(
    'Video pricing must be converted manually.'
  )
  expect(
    within(dialog).getByRole('button', { name: 'Apply to 0 models' })
  ).toBeDisabled()
})

it('refuses a cut of 100 percent instead of making the models free', async () => {
  const user = await openPage()
  await tick(user, 'image-maker')
  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('tab', { name: 'Raise or lower' }))
  const field = within(dialog).getByLabelText('Change in %')
  await user.type(field, '-100')

  expect(field).toHaveAttribute('aria-invalid', 'true')
  expect(dialog).toHaveTextContent(/The cut must be less than 100%/)
  expect(
    within(dialog).getByRole('button', { name: /Apply to/ })
  ).toBeDisabled()
})

it('takes over the good lines of a pasted table and lists the bad ones', async () => {
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: 'Paste a price table' }))
  const dialog = await screen.findByRole('dialog', {
    name: 'Paste a price table',
  })
  expect(within(dialog).getByText('Prices in USD per 1M tokens')).toBeVisible()
  await user.click(within(dialog).getByLabelText('Price table'))
  await user.paste(
    [
      'Model\tInput\tOutput\tCache read',
      'chat-large\t$2\t$8\t0.2',
      'chat-new\t1\t4\t0',
      'typo\t1\t4',
      'chat-small\t0,5\t2',
      'video-maker\t1\t4',
    ].join('\n')
  )

  const status = await within(dialog).findByRole('status')
  await waitFor(() =>
    expect(status).toHaveTextContent('2 lines are taken over, 3 are left out.')
  )
  expect(status).toHaveTextContent('Line 1 is read as the header.')
  const problems = within(
    within(dialog).getByRole('region', { name: 'Lines left out' })
  )
    .getAllByRole('listitem')
    .map((item) => item.textContent)
  expect(problems).toEqual([
    'Line 4 · typoNo model has this name.',
    'Line 5 · chat-smallWrite "0,5" with a point as the decimal sign and without thousands separators.',
    'Line 6 · video-makerTask models are priced by usage. Set their price in the editor.',
  ])
  await user.click(
    within(dialog).getByRole('button', { name: 'Apply to 2 models' })
  )
  await save(user)

  expect(server.saves).toHaveLength(1)
  expect(
    server.saves[0].map((change) => [
      change.model_name,
      change.pricing['billing_setting.billing_expr'],
    ])
  ).toEqual(
    expect.arrayContaining([
      ['chat-large', 'tier("base", p * 2 + c * 8 + cr * 0.2)'],
      ['chat-new', 'tier("base", p * 1 + c * 4 + cr * 0)'],
    ])
  )
  expect(server.saves[0]).toHaveLength(2)
})

it('puts back what the last save replaced, as a change that is saved like any other', async () => {
  const before = structuredClone(server.prices)
  const user = await openPage()
  expect(
    screen.queryByRole('button', { name: /Restore prices/ })
  ).not.toBeInTheDocument()
  await user.click(screen.getByRole('button', { name: 'Paste a price table' }))
  await user.click(await screen.findByLabelText('Price table'))
  await user.paste('chat-large\t2\t8\nchat-small\t1\t1\nchat-new\t1\t4')
  await user.click(
    await screen.findByRole('button', { name: 'Apply to 3 models' })
  )
  await save(user)
  expect(server.prices['chat-large']).not.toEqual(before['chat-large'])

  await user.click(
    await screen.findByRole('button', {
      name: 'Restore prices from before the last save',
    })
  )
  expect(server.saves).toHaveLength(1)
  expect(
    within(screen.getByRole('row', { name: /chat-new/ })).getByText(
      'Pending deletion'
    )
  ).toBeVisible()
  await save(user)

  expect(server.saves).toHaveLength(2)
  expect(server.prices).toEqual(before)
})

it('selects every result of a search that spans several pages', async () => {
  for (let index = 0; index < 30; index += 1) {
    server.prices[`mass-${index}`] = { ModelPrice: 1 }
  }
  const user = await openPage()
  await tick(user, 'chat-large')
  await search(user, 'mass', 'chat-large')
  await user.click(
    screen.getByRole('button', { name: 'Select all 30 results' })
  )

  const bar = screen.getByRole('toolbar')
  expect(within(bar).getByLabelText('31 selected')).toBeVisible()
  expect(bar).toHaveTextContent('(1 hidden by the search or filter)')
  expect(
    screen.queryByRole('button', { name: /Select all \d+ results/ })
  ).not.toBeInTheDocument()
})

it('filters by vendor and lists models without one as unknown', async () => {
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: /Vendor/ }))
  await user.click(await screen.findByRole('option', { name: /Acme/ }))
  await waitFor(() =>
    expect(
      screen.queryByRole('row', { name: /image-maker/ })
    ).not.toBeInTheDocument()
  )
  expect(screen.getByRole('row', { name: /chat-large/ })).toBeVisible()

  await user.click(screen.getByRole('option', { name: /Acme/ }))
  await user.click(screen.getByRole('option', { name: /Unknown vendor/ }))
  await waitFor(() =>
    expect(
      screen.queryByRole('row', { name: /chat-large/ })
    ).not.toBeInTheDocument()
  )
  expect(screen.getByRole('row', { name: /image-maker/ })).toBeVisible()
})

it('keeps an edit of the open editor and never lets it overwrite a batch price', async () => {
  const user = await openPage()
  await user.click(screen.getByText('image-maker'))
  const price = await screen.findByRole('textbox', { name: 'Fixed price' })
  await user.clear(price)
  await user.type(price, '9')
  await tick(user, 'image-maker')
  const dialog = await openBatchDialog(user)
  await user.click(within(dialog).getByRole('button', { name: 'Per call' }))
  await user.type(within(dialog).getByLabelText('Price per request'), '0.07')
  expect(
    await within(dialog).findByRole('list', {
      name: 'Check before you continue',
    })
  ).toHaveTextContent('already have an unsaved change.')
  await user.click(
    await within(dialog).findByRole('button', { name: 'Apply to 1 models' })
  )
  await save(user)
  expect(server.prices['image-maker']).toEqual({
    'billing_setting.billing_mode': 'ratio',
    ModelPrice: 0.07,
  })
})

it('does not make an unpriced model free because its editor was left open', async () => {
  server.enabled.push('chat-other')
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: /Price status/ }))
  await user.click(await screen.findByRole('option', { name: /Unset price/ }))
  await user.keyboard('{Escape}')
  await tick(user, 'chat-new')
  const dialog = await openBatchDialog(user)
  await user.type(within(dialog).getByLabelText('Input price'), '1')
  await user.type(within(dialog).getByLabelText('Output price'), '2')
  await user.click(
    await within(dialog).findByRole('button', { name: 'Apply to 1 models' })
  )
  await user.click(await screen.findByText('chat-other'))
  await screen.findByRole('region', { name: 'Edit model pricing' })

  await save(user)

  expect(server.saves[0].map((change) => change.model_name)).toEqual([
    'chat-new',
  ])
})

it('restores the price from before a save whose answer was lost', async () => {
  const success = vi.spyOn(toast, 'success')
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })

  await raise(user, ['image-maker'], '100')
  server.failures.save = httpError(504, '<html>Gateway Timeout</html>')
  success.mockClear()
  await save(user)
  // The server was asked, and has the prices.
  expect(success).toHaveBeenCalledWith('Model pricing saved')
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.16 })
  expect(server.saves).toHaveLength(2)
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(screen.getByRole('row', { name: /image-maker/ })).toHaveTextContent(
    '$0.16'
  )

  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
})

it('finds a save that was stored while the server could not be asked, and keeps later edits', async () => {
  const success = vi.spyOn(toast, 'success')
  const user = await openPage()
  await raise(user, ['image-maker', 'chat-large'], '100')
  server.failures.save = new Error('Network Error')
  server.failures.check = new Error('Network Error')
  await saveWithoutAnswer(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
  // The page does not know that. The draft goes on from the prices it loaded.
  await user.click(screen.getByRole('checkbox', { name: 'Select all' }))
  await user.click(screen.getByRole('button', { name: 'Clear selection' }))
  await raise(user, ['image-maker'], '50')

  delete server.failures.check
  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(success).toHaveBeenLastCalledWith(
      'The last save did go through. These are the saved prices.'
    )
  )
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()

  await save(user)
  expect(server.saves.at(-1)?.map((change) => change.model_name)).toEqual([
    'image-maker',
  ])
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.06 })
  expect(server.prices['chat-large'].ModelRatio).toBe(3)
})

it('shows what a save without an answer changed when another save succeeds after it', async () => {
  const user = await openPage()
  await raise(user, ['image-maker', 'chat-large'], '100')
  server.failures.save = new Error('Network Error')
  server.failures.check = new Error('Network Error')
  await saveWithoutAnswer(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
  // The page still shows 0.04, and the change to 0.08 is withdrawn.
  await withdrawChange(user, 'image-maker')
  delete server.failures.check
  await save(user)

  expect(server.saves.at(-1)?.map((change) => change.model_name)).toEqual([
    'chat-large',
  ])
  await waitFor(() =>
    expect(pageAlert()).toHaveTextContent(
      /The save that got no answer did go through. These 1 models have its prices now.image-maker/
    )
  )
  expect(priceRow('image-maker')).toHaveTextContent('$0.08')

  // Both saves are undone together.
  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.04 })
  expect(server.prices['chat-large'].ModelRatio).toBe(1.5)
})

it('keeps saying that a save has no answer after another one, until the server tells its end', async () => {
  const user = await openPage()
  await raise(user, ['image-maker', 'chat-large'], '100')
  server.delayNextSave()
  await saveWithoutAnswer(user)
  await withdrawChange(user, 'image-maker')
  await save(user)
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Reload pricing' })).toBeEnabled()
  )
  expect(pageAlert()).toHaveTextContent(/An earlier save still has no answer/)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.04 })

  server.arrive?.()
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(pageAlert()).toHaveTextContent(
      /did go through. These 1 models have its prices now.image-maker/
    )
  )
  expect(priceRow('image-maker')).toHaveTextContent('$0.08')
  expect(
    screen.queryByRole('button', { name: 'Reload pricing' })
  ).not.toBeInTheDocument()
})

it('goes on asking for a save that is still running when an earlier one turns out to be stored', async () => {
  const info = vi.spyOn(toast, 'info')
  const success = vi.spyOn(toast, 'success')
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  server.failures.save = new Error('Network Error')
  server.failures.check = new Error('Network Error')
  await saveWithoutAnswer(user)
  await raise(user, ['chat-large'], '100')
  server.delayNextSave()
  await confirmSave(user)
  await passTime(6_000)
  delete server.failures.check
  success.mockClear()

  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(info).toHaveBeenLastCalledWith(
      expect.stringContaining('it is not known yet')
    )
  )
  expect(success).not.toHaveBeenCalled()
  // The first one is taken over, the second one is still an unsaved change.
  expect(priceRow('image-maker')).not.toHaveTextContent('Modified')
  expect(priceRow('chat-large')).toHaveTextContent('Modified')

  server.arrive?.()
  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(success).toHaveBeenLastCalledWith(
      'The last save did go through. These are the saved prices.'
    )
  )
  expect(priceRow('chat-large')).not.toHaveTextContent('Modified')
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
})

it('shows the prices others have changed after a save of its own, without waiting for them', async () => {
  const user = await openPage()
  await raise(user, ['chat-large'], '100')
  server.prices['image-maker'] = { ModelPrice: 0.77 }
  // The list that is read again after the save takes its time.
  let sendList = () => {}
  const listIsSent = new Promise<void>((resolve) => {
    sendList = resolve
  })
  const answer = vi.mocked(api.get).getMockImplementation()
  vi.mocked(api.get).mockImplementation(async (url, config) => {
    if (url === '/api/option/model_pricing') await listIsSent
    return answer?.(url, config)
  })
  await confirmSave(user)
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(priceRow('image-maker')).toHaveTextContent('$0.04')
  // Another change is made before it is there.
  await raise(user, ['video-maker'], '100')

  sendList()
  await waitFor(() =>
    expect(priceRow('image-maker')).toHaveTextContent('$0.77')
  )
  expect(priceRow('video-maker')).toHaveTextContent('Modified')
  await save(user)
  expect(server.prices['video-maker']).toEqual({ ModelPrice: 1 })
})

it('shows prices that another tab of the page has saved', async () => {
  const user = await openPage()
  await raise(user, ['chat-large'], '100')
  server.prices['image-maker'] = { ModelPrice: 0.77 }
  // What the upstream price sync does after its save.
  act(() => refreshAfterPricingSave(client, [server.entry('image-maker')]))

  await waitFor(() =>
    expect(priceRow('image-maker')).toHaveTextContent('$0.77')
  )
  expect(priceRow('chat-large')).toHaveTextContent('Modified')
  await raise(user, ['image-maker'], '100')
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 1.54 })
})

it('starts from the prices the server has whenever the page is opened again', async () => {
  const user = await openPage()
  server.prices['image-maker'] = { ModelPrice: 0.77 }
  await reopenPage(user)
  expect(priceRow('image-maker')).toHaveTextContent('$0.77')

  // Also when only the section was changed.
  server.prices['image-maker'] = { ModelPrice: 0.5 }
  await user.click(screen.getByRole('button', { name: 'Group section' }))
  await user.click(screen.getByRole('button', { name: 'Model section' }))
  await screen.findByRole('row', { name: /chat-large/ })
  expect(priceRow('image-maker')).toHaveTextContent('$0.5')

  // Also when the page was left before the end of a save was known.
  await raise(user, ['image-maker'], '100')
  server.failures.save = new Error('Network Error')
  server.failures.check = new Error('Network Error')
  await saveWithoutAnswer(user)
  await user.click(screen.getByRole('link', { name: 'Another page' }))
  await user.click(await screen.findByRole('button', { name: 'Leave' }))
  await user.click(await screen.findByRole('link', { name: 'Prices' }))
  await screen.findByRole('row', { name: /chat-large/ })
  expect(priceRow('image-maker')).toHaveTextContent('$1')
})

it('shows a price somebody else changed in the open editor too', async () => {
  const user = await openPage()
  await raise(user, ['chat-large'], '100')
  await user.click(within(priceRow('image-maker')).getByText('image-maker'))
  const price = () => screen.findByRole('textbox', { name: 'Fixed price' })
  expect(await price()).toHaveValue('0.04')
  server.prices['image-maker'] = { ModelPrice: 0.77 }
  await save(user)

  await waitFor(async () => expect(await price()).toHaveValue('0.77'))
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.77 })
})

it('restores what the server had before a conversion, not what the page showed', async () => {
  const user = await openPage()
  server.prices['image-maker'] = { ModelPrice: 0.77 }
  const convertAll = async () => {
    await user.click(
      screen.getByRole('button', { name: 'Convert all to expressions' })
    )
    return within(
      await screen.findByRole('alertdialog', {
        name: 'Convert all to expressions',
      })
    ).findByRole('button', { name: 'Convert 2 models' })
  }
  await user.click(await convertAll())
  await waitFor(() => expect(restoreButton()).toBeVisible())
  expect(server.prices['image-maker']).toMatchObject({
    'billing_setting.billing_expr': 'tier("request", fixed(0.77))',
  })
  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.77 })

  // A price changed after the preview is not converted.
  const confirm = await convertAll()
  server.prices['image-maker'] = { ModelPrice: 0.9 }
  await user.click(confirm)
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'image-maker: changed after this page loaded its price'
  )
  expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.9 })
  expect(server.prices['video-maker']).toEqual({ ModelPrice: 0.5 })
})

it('does not save a model that was only looked at', async () => {
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  await user.click(within(priceRow('chat-large')).getByText('chat-large'))
  await screen.findByRole('region', { name: 'Edit model pricing' })
  await save(user)
  expect(server.saves[0].map((change) => change.model_name)).toEqual([
    'image-maker',
  ])

  // Nor when its price is copied to another one.
  await tick(user, 'image-maker')
  await user.click(
    screen.getByRole('button', { name: 'Copy chat-large pricing' })
  )
  await save(user)
  expect(server.saves[1].map((change) => change.model_name)).toEqual([
    'image-maker',
  ])
  expect(server.prices['image-maker']).toMatchObject({ ModelRatio: 1.5 })
})

it('does not save the other prices while the open editor holds something that is no price', async () => {
  server.status = { quota_display_type: 'CNY', usd_exchange_rate: 0.5 }
  usePricingPreferencesStore.setState({ currency: 'site' })
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  await user.click(within(priceRow('chat-small')).getByText('chat-small'))
  const [price] = await screen.findAllByRole('textbox', {
    name: /Input price/,
  })
  await user.clear(price)
  fireEvent.change(price, { target: { value: '9'.repeat(400) } })
  await user.click(
    screen.getAllByRole('button', { name: /Save model prices/ })[0]
  )

  expect(price).toBeInvalid()
  expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  expect(server.saves).toEqual([])
})

it('calls a save without an answer lost only when the server cannot be saving it any more', async () => {
  const info = vi.spyOn(toast, 'info')
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  vi.spyOn(server, 'save').mockRejectedValueOnce(new Error('Network Error'))
  await saveWithoutAnswer(user)

  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(info).toHaveBeenLastCalledWith(
      expect.stringContaining('it is not known yet')
    )
  )
  expect(screen.getByRole('alert')).toBeVisible()

  await passTime(60_000)
  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(info).toHaveBeenLastCalledWith(
      'The save that got no answer was not stored. What you have not saved yet is still on the page.'
    )
  )
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(restoreButton()).not.toBeInTheDocument()
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
})

it('names every model somebody else changed and keeps the other unsaved changes', async () => {
  const error = vi.spyOn(toast, 'error')
  const user = await openPage()
  await raise(
    user,
    ['chat-large', 'image-maker', 'chat-small', 'video-maker'],
    '100'
  )
  server.prices['image-maker'] = { ModelPrice: 0.05 }
  server.prices['video-maker'] = { ModelPrice: 0.7 }
  await save(user)
  const alert = screen.getByRole('alert')
  expect(alert).toHaveTextContent(
    /Some prices are no longer the ones this page loaded, so nothing was saved./
  )
  expect(
    within(alert)
      .getAllByRole('listitem')
      .map((item) => item.textContent)
  ).toEqual([
    'image-maker: changed after this page loaded its price',
    'video-maker: changed after this page loaded its price',
  ])
  expect(error).toHaveBeenLastCalledWith(
    'The prices of image-maker, video-maker were changed in the meantime. Nothing was saved: reload the prices and make your change again.'
  )
  expect(server.prices['chat-large'].ModelRatio).toBe(1.5)
  expect(restoreButton()).not.toBeInTheDocument()

  await user.click(screen.getByRole('button', { name: 'Reload pricing' }))
  await waitFor(() =>
    expect(screen.getByRole('alert')).toHaveTextContent(
      /Somebody else changed these 2 models meanwhile.*image-maker, video-maker/
    )
  )
  expect(screen.getByRole('row', { name: /image-maker/ })).toHaveTextContent(
    '$0.05'
  )
  await save(user)
  expect(server.saves.at(-1)?.map((change) => change.model_name)).toEqual(
    expect.arrayContaining(['chat-large', 'chat-small'])
  )
  expect(server.saves.at(-1)).toHaveLength(2)
  expect(server.prices['chat-large'].ModelRatio).toBe(3)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.05 })
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()

  // Only what the save itself changed is put back.
  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices['chat-large'].ModelRatio).toBe(1.5)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.05 })
})

it('resets all prices with one request and restores them from its answer', async () => {
  const before = structuredClone(server.prices)
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: 'Reset prices' }))
  await user.click(
    within(
      await screen.findByRole('alertdialog', {
        name: 'Reset all model prices?',
      })
    ).getByRole('button', { name: 'Reset' })
  )

  await waitFor(() => expect(restoreButton()).toBeVisible())
  expect(server.prices).toEqual({})
  expect(screen.queryByText('image-maker')).not.toBeInTheDocument()

  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices).toEqual(before)
})

it('shows the stored prices when only the switch of the ratio API could not be saved', async () => {
  const user = await openPage()
  await raise(user, ['image-maker'], '100')
  await user.click(screen.getByRole('switch', { name: /Expose ratio API/ }))
  server.failures.option = httpError(500, { success: false, message: 'no' })
  await save(user)

  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.08 })
  expect(screen.getByRole('row', { name: /image-maker/ })).toHaveTextContent(
    '$0.08'
  )
  await user.click(restoreButton() ?? document.body)
  await save(user)
  expect(server.prices['image-maker']).toEqual({ ModelPrice: 0.04 })
})

it('shows the built-in price a model gets back when a save is undone', async () => {
  const builtin = {
    'billing_setting.billing_mode': 'tiered_expr',
    'billing_setting.billing_expr': 'tier("base", p * 10 + c * 50)',
  }
  server.builtins['chat-builtin'] = builtin
  const user = await openPage()
  await raise(user, ['chat-builtin'], '10')
  await save(user)
  expect(server.prices['chat-builtin']).toEqual({
    ...builtin,
    'billing_setting.billing_expr': 'tier("base", p * 11 + c * 55)',
  })

  await user.click(restoreButton() ?? document.body)
  const row = screen.getByRole('row', { name: /chat-builtin/ })
  expect(row).toHaveTextContent('Modified')
  // Only looking at the model must not turn its built-in price into a fixed one.
  await user.click(within(row).getByText('chat-builtin'))
  await screen.findByRole('region', { name: 'Edit model pricing' })
  await user.click(
    screen.getAllByRole('button', { name: /Save model prices/ })[0]
  )
  const change = within(await screen.findByRole('alertdialog')).getByRole(
    'row',
    { name: /chat-builtin/ }
  )
  expect(change).toHaveTextContent('Input$11Output$55')
  expect(change).toHaveTextContent(
    'Back to the built-in priceInput$10Output$50'
  )
  await user.click(screen.getByRole('button', { name: 'Confirm and save' }))
  await waitFor(() => expect(server.prices['chat-builtin']).toBeUndefined())
})

it('shows prices typed in the site currency as typed, up to the confirmation', async () => {
  server.status = { quota_display_type: 'CNY', usd_exchange_rate: 7.3 }
  usePricingPreferencesStore.setState({ currency: 'site' })
  const user = await openPage()
  await tick(user, 'chat-small')
  const dialog = await openBatchDialog(user)
  await user.type(within(dialog).getByLabelText('Input price'), '4')
  await user.type(within(dialog).getByLabelText('Output price'), '20')
  await waitFor(() =>
    expect(
      within(dialog).getByRole('row', { name: /chat-small/ })
    ).toHaveTextContent('Input¥4Output¥20')
  )
  await user.click(
    within(dialog).getByRole('button', { name: 'Apply to 1 models' })
  )
  await user.click(screen.getByRole('button', { name: /Save model prices/ }))
  expect(
    within(await screen.findByRole('alertdialog')).getByRole('row', {
      name: /chat-small/,
    })
  ).toHaveTextContent('Input¥4Output¥20')
})

it('asks before the page is left with unsaved prices', async () => {
  const user = await openPage()
  await raise(user, ['image-maker'], '100')

  await user.click(screen.getByRole('link', { name: 'Another page' }))
  const question = await screen.findByRole('alertdialog', {
    name: 'Unsaved changes',
  })
  await user.click(within(question).getByRole('button', { name: 'Stay' }))
  expect(screen.getByRole('row', { name: /image-maker/ })).toHaveTextContent(
    '$0.08'
  )

  await user.click(screen.getByRole('link', { name: 'Another page' }))
  await user.click(await screen.findByRole('button', { name: 'Leave' }))
  expect(
    await screen.findByRole('heading', { name: 'Somewhere else' })
  ).toBeVisible()
})

it('takes over nothing from a table whose titles stand in another order', async () => {
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: 'Paste a price table' }))
  const dialog = await screen.findByRole('dialog', {
    name: 'Paste a price table',
  })
  await waitFor(() =>
    expect(within(dialog).getByLabelText('Price table')).toHaveFocus()
  )
  await user.paste(
    'Model\tInput\tCached input\tOutput\nchat-large\t1.25\t0.125\t10'
  )

  const alert = await within(dialog).findByRole('alert')
  expect(alert).toHaveTextContent('Nothing is taken over because of line 1.')
  expect(alert).toHaveTextContent('The column "Cached input" is not expected')
  expect(
    within(dialog).getByRole('button', { name: 'Apply to 0 models' })
  ).toBeDisabled()
})

it('keeps a chosen vendor in the filter when none of its models is listed any more', async () => {
  server.vendors = [
    { id: 1, name: 'Acme' },
    { id: 2, name: 'Epsilon' },
  ]
  server.vendorOf['chat-new'] = 2
  const user = await openPage()
  await user.click(screen.getByRole('button', { name: /Price status/ }))
  await user.click(await screen.findByRole('option', { name: /Unset price/ }))
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: /Vendor/ }))
  await user.click(await screen.findByRole('option', { name: /Epsilon/ }))
  await user.keyboard('{Escape}')
  await user.click(screen.getByRole('button', { name: /Price status/ }))
  await user.click(await screen.findByRole('option', { name: /Unset price/ }))
  await user.keyboard('{Escape}')
  expect(screen.getByText('No models match the selected filters')).toBeVisible()

  await user.click(screen.getByRole('button', { name: /Vendor/ }))
  await user.click(await screen.findByRole('option', { name: /Epsilon/ }))
  expect(await screen.findByRole('row', { name: /chat-large/ })).toBeVisible()
})

it('puts the bar of ticked models below the list instead of over it', async () => {
  const user = await openPage()
  await tick(user, 'image-maker')
  const bar = screen.getByRole('toolbar')
  expect(screen.getByRole('region', { name: 'Model prices' })).toContainElement(
    bar
  )
  expect(bar).not.toHaveClass('fixed')
  expect(screen.getAllByRole('row').at(-1)?.compareDocumentPosition(bar)).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  )
})
