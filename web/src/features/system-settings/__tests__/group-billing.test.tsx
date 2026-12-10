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
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { api } from '@/lib/api'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
  type CurrencyConfig,
} from '@/stores/system-config-store'

import {
  buildGroupBillingRows,
  parseFreeGroups,
  serializeFreeGroups,
} from '../billing/free-groups'
import { GroupBillingSection } from '../billing/group-billing-section'
import {
  NOVELAI_PRICE_ROWS,
  parseNovelAIPricing,
  serializeNovelAIPricing,
} from '../billing/novelai-pricing'
import { NovelAIPricingSection } from '../billing/novelai-pricing-section'
import { SettingsPageProvider } from '../components/settings-page-context'

type ApiMethod = (url: string, data?: unknown) => Promise<{ data: unknown }>
type MockableApi = { get: ApiMethod; put: ApiMethod }

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get
const originalPut = apiClient.put

let savedOptions: Array<{ key: string; value: string }> = []
let saveResponse: { success: boolean; message?: string } = { success: true }

beforeEach(() => {
  savedOptions = []
  saveResponse = { success: true }
  apiClient.get = async (url) => {
    if (url !== '/api/group/') throw new Error(`Unexpected GET ${url}`)
    return {
      data: { success: true, data: ['vip', 'auto', 'default', 'welfare'] },
    }
  }
  apiClient.put = async (url, data) => {
    if (url !== '/api/option/') throw new Error(`Unexpected PUT ${url}`)
    savedOptions.push(data as { key: string; value: string })
    return { data: saveResponse }
  }
})

afterEach(() => {
  apiClient.get = originalGet
  apiClient.put = originalPut
  useSystemConfigStore
    .getState()
    .setConfig({ currency: { ...DEFAULT_CURRENCY_CONFIG } })
})

function SectionFixture(props: { freeGroups: string }) {
  const [queryClient] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: { retry: false },
          mutations: { retry: false },
        },
      })
  )
  const [actions, setActions] = useState<HTMLDivElement | null>(null)

  return (
    <QueryClientProvider client={queryClient}>
      <SettingsPageProvider actionsContainer={actions}>
        <div ref={setActions} />
        <GroupBillingSection defaultValues={{ freeGroups: props.freeGroups }} />
      </SettingsPageProvider>
    </QueryClientProvider>
  )
}

function chargeSwitch(group: string) {
  return screen.findByRole('switch', {
    name: `Charge users in group ${group}`,
  })
}

describe('free groups option value', () => {
  it('reads stored names sorted without auto, blanks or non-strings', () => {
    expect(parseFreeGroups('["vip"," welfare ","auto","",3,"vip"]')).toEqual([
      'vip',
      'welfare',
    ])
  })

  it('reads a malformed stored value as no free groups', () => {
    expect(parseFreeGroups('{"vip":true}')).toEqual([])
    expect(parseFreeGroups('not json')).toEqual([])
  })

  it('serializes free groups as a sorted JSON array string', () => {
    expect(serializeFreeGroups(['welfare', 'beta', 'welfare'])).toBe(
      '["beta","welfare"]'
    )
  })

  it('keeps a stored free group that is missing from the group list', () => {
    expect(buildGroupBillingRows(['default', 'auto'], ['legacy'])).toEqual([
      { group: 'default', free: false, missing: false },
      { group: 'legacy', free: true, missing: true },
    ])
  })
})

describe('group billing settings section', () => {
  it('lists every group except auto with charging switched on by default', async () => {
    render(<SectionFixture freeGroups='[]' />)

    await chargeSwitch('default')
    const rows = screen.getAllByRole('row').slice(1)
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining('default'),
      expect.stringContaining('vip'),
      expect.stringContaining('welfare'),
    ])
    expect(screen.queryByText('auto')).not.toBeInTheDocument()
    for (const row of rows) {
      expect(within(row).getByRole('switch')).toHaveAttribute(
        'aria-checked',
        'true'
      )
      expect(row).toHaveTextContent('Charge users')
    }
  })

  it('marks a stored free group with a not charged badge and an off switch', async () => {
    render(<SectionFixture freeGroups='["welfare"]' />)

    const toggle = await chargeSwitch('welfare')
    expect(toggle).toHaveAttribute('aria-checked', 'false')
    const row = screen.getByRole('row', { name: /welfare/ })
    expect(within(row).getByText('Not charged')).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Save group billing' })
    ).toBeDisabled()
  })

  it('saves a group switched to free as the sorted JSON string of free groups', async () => {
    const user = userEvent.setup()
    render(<SectionFixture freeGroups='["welfare"]' />)

    await user.click(await chargeSwitch('vip'))
    expect(await chargeSwitch('vip')).toHaveAttribute('aria-checked', 'false')
    await user.click(screen.getByRole('button', { name: 'Save group billing' }))

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    expect(savedOptions[0]).toEqual({
      key: 'group_billing_setting.free_groups',
      value: '["vip","welfare"]',
    })
  })

  it('switches the toggle with the keyboard', async () => {
    const user = userEvent.setup()
    render(<SectionFixture freeGroups='[]' />)

    const toggle = await chargeSwitch('default')
    toggle.focus()
    await user.keyboard(' ')

    expect(toggle).toHaveAttribute('aria-checked', 'false')
    expect(
      screen.getByRole('button', { name: 'Save group billing' })
    ).toBeEnabled()
  })

  it('leaves nothing to save after a group is switched to free and back', async () => {
    const user = userEvent.setup()
    render(<SectionFixture freeGroups='["welfare"]' />)

    const saveButton = screen.getByRole('button', {
      name: 'Save group billing',
    })
    await user.click(await chargeSwitch('default'))
    expect(saveButton).toBeEnabled()
    await user.click(await chargeSwitch('default'))

    expect(saveButton).toBeDisabled()
  })

  it('lists a stored free group missing from the group list so it can be charged again', async () => {
    const user = userEvent.setup()
    render(<SectionFixture freeGroups='["legacy","welfare"]' />)

    const toggle = await chargeSwitch('legacy')
    const row = screen.getByRole('row', { name: /legacy/ })
    expect(within(row).getByText('Group no longer exists')).toBeVisible()
    expect(toggle).toHaveAttribute('aria-checked', 'false')

    await user.click(toggle)
    await user.click(screen.getByRole('button', { name: 'Save group billing' }))

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    expect(savedOptions[0].value).toBe('["welfare"]')
  })

  it('keeps the unsaved switch when the server rejects the save', async () => {
    saveResponse = { success: false, message: 'invalid group' }
    const user = userEvent.setup()
    render(<SectionFixture freeGroups='[]' />)

    await user.click(await chargeSwitch('vip'))
    const saveButton = screen.getByRole('button', {
      name: 'Save group billing',
    })
    await user.click(saveButton)

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    await waitFor(() => expect(saveButton).toBeEnabled())
    expect(await chargeSwitch('vip')).toHaveAttribute('aria-checked', 'false')
  })
})

// The server's defaults: the operator's CNY prices at 7.3 CNY per USD.
const NOVELAI_RATE = 7.3
const NOVELAI_DEFAULTS_CNY = {
  unlimited_image: 0.02,
  v5_medium_image: 0.06,
  v5_image: 0.1,
  v5_long_image: 0.12,
  precise_reference: 0.12,
  upscale: 0.09,
  anlas: 0.0225,
}

function novelAIServerTable(overrides: Record<string, unknown> = {}) {
  const prices = Object.fromEntries(
    Object.entries(NOVELAI_DEFAULTS_CNY).map(([field, cny]) => [
      field,
      cny / NOVELAI_RATE,
    ])
  )
  return JSON.stringify({
    enabled: true,
    ...prices,
    min_group_ratio: 0.8,
    edits_free_on_opus: true,
    free_only: false,
    ...overrides,
  })
}

const CNY_SITE: CurrencyConfig = {
  ...DEFAULT_CURRENCY_CONFIG,
  quotaDisplayType: 'CNY',
  usdExchangeRate: NOVELAI_RATE,
}

function NovelAIPricingFixture(props: { pricing: string }) {
  const [queryClient] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: { retry: false },
          mutations: { retry: false },
        },
      })
  )
  const [actions, setActions] = useState<HTMLDivElement | null>(null)

  return (
    <QueryClientProvider client={queryClient}>
      <SettingsPageProvider actionsContainer={actions}>
        <div ref={setActions} />
        <NovelAIPricingSection
          defaultValues={{
            pricing: props.pricing,
            usdExchangeRate: NOVELAI_RATE,
          }}
        />
      </SettingsPageProvider>
    </QueryClientProvider>
  )
}

function novelAIPrice(label: string) {
  return screen.getByRole('textbox', { name: label })
}

function savedNovelAITable() {
  expect(savedOptions).toHaveLength(1)
  expect(savedOptions[0].key).toBe('novelai_pricing')
  return JSON.parse(savedOptions[0].value) as Record<string, unknown>
}

describe('NovelAI price table option value', () => {
  it('reads the table the server sends, prices in USD', () => {
    const values = parseNovelAIPricing(
      novelAIServerTable({
        enabled: false,
        anlas: 0.004,
        min_group_ratio: 0.5,
        edits_free_on_opus: false,
      }),
      NOVELAI_RATE
    )
    expect(values).toMatchObject({
      enabled: false,
      anlas: '0.004',
      min_group_ratio: '0.5',
      edits_free_on_opus: false,
    })
    expect(Number(values.v5_long_image)).toBeCloseTo(0.12 / NOVELAI_RATE, 12)
  })

  it('reads a missing or malformed table as the defaults converted at the site rate', () => {
    for (const stored of ['', 'not json', '[1]', '{"anlas":"cheap"}']) {
      const values = parseNovelAIPricing(stored, NOVELAI_RATE)
      expect(values.enabled).toBe(true)
      expect(values.min_group_ratio).toBe('0.8')
      expect(values.edits_free_on_opus).toBe(true)
      for (const row of NOVELAI_PRICE_ROWS) {
        expect(Number(values[row.field])).toBeCloseTo(
          NOVELAI_DEFAULTS_CNY[row.field] / NOVELAI_RATE,
          12
        )
      }
    }
  })

  it.each([
    [true, true],
    [false, false],
    [undefined, false],
  ])(
    'reads the site default of the free allowance only stored as %s as %s',
    (stored, shown) => {
      const table = JSON.parse(novelAIServerTable()) as Record<string, unknown>
      if (stored === undefined) delete table.free_only
      else table.free_only = stored
      expect(
        parseNovelAIPricing(JSON.stringify(table), NOVELAI_RATE).free_only
      ).toBe(shown)
    }
  )

  it('converts the defaults at the server fallback rate when the site rate is not positive', () => {
    const values = parseNovelAIPricing('{}', 0)
    expect(Number(values.unlimited_image)).toBeCloseTo(0.02 / 7.3, 12)
  })

  it('serializes prices and the ratio as numbers', () => {
    const value = serializeNovelAIPricing({
      ...parseNovelAIPricing(novelAIServerTable(), NOVELAI_RATE),
      anlas: '0.004',
      min_group_ratio: '0.9',
      edits_free_on_opus: false,
      free_only: true,
    })
    expect(JSON.parse(value)).toMatchObject({
      enabled: true,
      anlas: 0.004,
      min_group_ratio: 0.9,
      edits_free_on_opus: false,
      free_only: true,
    })
  })
})

describe('NovelAI price table settings section', () => {
  it('shows the prices and defaults in the site currency on a CNY site', async () => {
    useSystemConfigStore.getState().setConfig({ currency: CNY_SITE })
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    expect(
      await screen.findByRole('switch', {
        name: 'Bill NovelAI requests by this table',
      })
    ).toHaveAttribute('aria-checked', 'true')
    expect(
      screen.getByText(
        'Prices are entered in CNY and saved in USD at the site exchange rate (1 USD = 7.3 CNY).'
      )
    ).toBeVisible()
    const unlimited = novelAIPrice('V4.5, V4, V3 and Furry image')
    expect(unlimited).toHaveValue('0.02')
    expect(unlimited).toHaveAccessibleDescription(/Default: ¥0\.02$/)
    expect(novelAIPrice('V5 Full Medium image')).toHaveValue('0.06')
    expect(novelAIPrice('V5 image, up to 23 steps')).toHaveValue('0.1')
    expect(novelAIPrice('V5 image, 24 to 28 steps')).toHaveValue('0.12')
    expect(novelAIPrice('Precise Reference')).toHaveValue('0.12')
    expect(novelAIPrice('2x upscale')).toHaveValue('0.09')
    const anlas = novelAIPrice('Other Anlas costs')
    expect(anlas).toHaveValue('0.0225')
    expect(screen.getByText('per Anlas')).toBeVisible()
    expect(
      screen.getByRole('spinbutton', { name: 'Lowest group ratio' })
    ).toHaveValue(0.8)
    expect(
      screen.getByRole('switch', {
        name: 'Bill edits within the free size as images',
      })
    ).toHaveAttribute('aria-checked', 'true')
    expect(
      screen.getByRole('switch', {
        name: 'Use only the free allowance by default',
      })
    ).toHaveAttribute('aria-checked', 'false')
  })

  it('describes the free allowance only as billed at the model price while the table is off', async () => {
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    const freeOnly = await screen.findByRole('switch', {
      name: 'Use only the free allowance by default',
    })
    expect(freeOnly).toHaveAccessibleDescription(
      /billed at this table's image prices, or at each model's own price while this table is off\./
    )
    expect(freeOnly).toHaveAccessibleDescription(
      /every edit \(image-to-image or inpainting\) while this table is on and “Bill edits within the free size as images” is off\./
    )
  })

  it('saves the site default of the free allowance only when switched on', async () => {
    const user = userEvent.setup()
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    const freeOnly = await screen.findByRole('switch', {
      name: 'Use only the free allowance by default',
    })
    await user.click(freeOnly)
    expect(freeOnly).toHaveAttribute('aria-checked', 'true')
    await user.click(
      screen.getByRole('button', { name: 'Save NovelAI pricing' })
    )

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    expect(savedNovelAITable()).toMatchObject({
      enabled: true,
      free_only: true,
    })
  })

  it('shows USD amounts on a USD site', async () => {
    render(
      <NovelAIPricingFixture pricing={novelAIServerTable({ anlas: 0.004 })} />
    )

    expect(await screen.findByText('Prices are in USD.')).toBeVisible()
    expect(novelAIPrice('Other Anlas costs')).toHaveValue('0.004')
  })

  it('saves the table unchanged, so the defaults stop following the exchange rate', async () => {
    useSystemConfigStore.getState().setConfig({ currency: CNY_SITE })
    const user = userEvent.setup()
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    const save = screen.getByRole('button', { name: 'Save NovelAI pricing' })
    expect(save).toBeEnabled()
    await user.click(save)

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    const table = savedNovelAITable()
    for (const row of NOVELAI_PRICE_ROWS) {
      expect(table[row.field]).toBeCloseTo(
        NOVELAI_DEFAULTS_CNY[row.field] / NOVELAI_RATE,
        12
      )
    }
    expect(table).toMatchObject({
      enabled: true,
      min_group_ratio: 0.8,
      edits_free_on_opus: true,
      free_only: false,
    })
  })

  it('saves prices entered in CNY as USD with the ratio and switches', async () => {
    useSystemConfigStore.getState().setConfig({ currency: CNY_SITE })
    const user = userEvent.setup()
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    const anlas = novelAIPrice('Other Anlas costs')
    await user.clear(anlas)
    await user.type(anlas, '0.0365')
    const ratio = screen.getByRole('spinbutton', { name: 'Lowest group ratio' })
    await user.clear(ratio)
    await user.type(ratio, '0.9')
    await user.click(
      screen.getByRole('switch', {
        name: 'Bill edits within the free size as images',
      })
    )
    await user.click(
      screen.getByRole('switch', {
        name: 'Bill NovelAI requests by this table',
      })
    )
    await user.click(
      screen.getByRole('button', { name: 'Save NovelAI pricing' })
    )

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    const table = savedNovelAITable()
    expect(table.anlas).toBeCloseTo(0.005, 12)
    expect(table.unlimited_image).toBeCloseTo(0.02 / NOVELAI_RATE, 12)
    expect(table).toMatchObject({
      enabled: false,
      min_group_ratio: 0.9,
      edits_free_on_opus: false,
    })
  })

  it.each([
    [
      'V5 image, up to 23 steps',
      '0',
      'Enter a price above 0 and at most ¥36.5',
    ],
    ['2x upscale', '36.6', 'Enter a price above 0 and at most ¥36.5'],
    ['Other Anlas costs', '3.66', 'Enter a price above 0 and at most ¥3.65'],
    ['Precise Reference', '', 'Enter a price above 0 and at most ¥36.5'],
  ])(
    'refuses %s set to "%s" with the cap in the site currency',
    async (label, typed, error) => {
      useSystemConfigStore.getState().setConfig({ currency: CNY_SITE })
      const user = userEvent.setup()
      render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

      const price = novelAIPrice(label)
      await user.clear(price)
      if (typed) await user.type(price, typed)
      await user.click(
        screen.getByRole('button', { name: 'Save NovelAI pricing' })
      )

      expect(await screen.findByText(error)).toBeVisible()
      expect(price).toHaveAttribute('aria-invalid', 'true')
      expect(savedOptions).toHaveLength(0)
    }
  )

  it.each(['1.5', '-0.1', ''])(
    'refuses a lowest group ratio of "%s"',
    async (typed) => {
      const user = userEvent.setup()
      render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

      const ratio = screen.getByRole('spinbutton', {
        name: 'Lowest group ratio',
      })
      fireEvent.change(ratio, { target: { value: typed } })
      await user.click(
        screen.getByRole('button', { name: 'Save NovelAI pricing' })
      )

      expect(
        await screen.findByText('Enter a number from 0 to 1')
      ).toBeVisible()
      expect(savedOptions).toHaveLength(0)
    }
  )

  it('saves a lowest group ratio of 0', async () => {
    const user = userEvent.setup()
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    fireEvent.change(
      screen.getByRole('spinbutton', { name: 'Lowest group ratio' }),
      { target: { value: '0' } }
    )
    await user.click(
      screen.getByRole('button', { name: 'Save NovelAI pricing' })
    )

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    expect(savedNovelAITable().min_group_ratio).toBe(0)
  })

  it('keeps the edits when the server rejects the table', async () => {
    saveResponse = {
      success: false,
      message: 'The NovelAI minimum group ratio must be between 0 and 1',
    }
    const user = userEvent.setup()
    render(<NovelAIPricingFixture pricing={novelAIServerTable()} />)

    const anlas = novelAIPrice('Other Anlas costs')
    await user.clear(anlas)
    await user.type(anlas, '0.004')
    const save = screen.getByRole('button', { name: 'Save NovelAI pricing' })
    await user.click(save)

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    await waitFor(() => expect(save).toBeEnabled())
    expect(anlas).toHaveValue('0.004')
  })
})
