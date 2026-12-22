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
} from '@/stores/system-config-store'

import {
  getTopupPromotionPhase,
  parseTopupPromotionSettings,
  serializeTopupPromotionSettings,
  toTopupPromotionFormValues,
  createTopupPromotionFormSchema,
  toTopupPromotionSetting,
  type TopupPromotionFormValues,
} from '../billing/topup-promotions'
import { TopupPromotionsSection } from '../billing/topup-promotions-section'
import { SettingsPageProvider } from '../components/settings-page-context'

type ApiMethod = (url: string, data?: unknown) => Promise<{ data: unknown }>
type MockableApi = { get: ApiMethod; put: ApiMethod }

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get
const originalPut = apiClient.put

const KEY = 'payment_setting.topup_promotions'
const NOW = Math.floor(Date.now() / 1000)
const DAY = 86400

const STORED = JSON.stringify([
  {
    id: '3f2a9c1e7b6d4a10',
    name: 'Double 12',
    enabled: true,
    starts_at: NOW - DAY,
    ends_at: NOW + DAY,
    offers: [
      {
        id: '8c1d2e3f4a5b6c7d',
        kind: 'bonus',
        min_amount: 50,
        max_amount: 0,
        rate: 0,
        bonus: 5,
        once_per_user: false,
        new_users_only: false,
      },
      {
        id: '0a1b2c3d4e5f6a7b',
        kind: 'discount',
        min_amount: 200,
        max_amount: 200,
        rate: 0.85,
        bonus: 0,
        once_per_user: true,
        new_users_only: false,
      },
    ],
  },
  {
    id: '1a2b3c4d5e6f7a8b',
    name: 'Spring',
    enabled: true,
    starts_at: NOW + DAY,
    ends_at: 0,
    offers: [
      {
        id: '2a2b3c4d5e6f7a8b',
        kind: 'bonus',
        min_amount: 10,
        max_amount: 0,
        rate: 0,
        bonus: 1,
        once_per_user: false,
        new_users_only: true,
      },
    ],
  },
  {
    id: '3a2b3c4d5e6f7a8b',
    name: 'Last year',
    enabled: true,
    starts_at: 0,
    ends_at: NOW - DAY,
    offers: [
      {
        id: '4a2b3c4d5e6f7a8b',
        kind: 'bonus',
        min_amount: 10,
        max_amount: 0,
        rate: 0,
        bonus: 1,
        once_per_user: false,
        new_users_only: false,
      },
    ],
  },
  {
    id: '5a2b3c4d5e6f7a8b',
    name: 'Paused',
    enabled: false,
    starts_at: 0,
    ends_at: 0,
    offers: [
      {
        id: '6a2b3c4d5e6f7a8b',
        kind: 'bonus',
        min_amount: 10,
        max_amount: 0,
        rate: 0,
        bonus: 1,
        once_per_user: false,
        new_users_only: false,
      },
    ],
  },
])

let savedOptions: Array<{ key: string; value: string }> = []
/** The value the server returns after a save, as it would store it. */
let storedAfterSave = '[]'

beforeEach(() => {
  savedOptions = []
  storedAfterSave = '[]'
  apiClient.get = async (url) => {
    if (url !== '/api/option/') throw new Error(`Unexpected GET ${url}`)
    return {
      data: { success: true, data: [{ key: KEY, value: storedAfterSave }] },
    }
  }
  apiClient.put = async (url, data) => {
    if (url !== '/api/option/') throw new Error(`Unexpected PUT ${url}`)
    savedOptions.push(data as { key: string; value: string })
    return { data: { success: true } }
  }
})

afterEach(() => {
  apiClient.get = originalGet
  apiClient.put = originalPut
  useSystemConfigStore.getState().setConfig({
    currency: { ...DEFAULT_CURRENCY_CONFIG },
  })
})

function SectionFixture(props: { promotions: string; readOnly?: boolean }) {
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
      <SettingsPageProvider
        actionsContainer={actions}
        readOnly={props.readOnly}
      >
        <div ref={setActions} />
        <TopupPromotionsSection
          defaultValues={{ promotions: props.promotions }}
        />
      </SettingsPageProvider>
    </QueryClientProvider>
  )
}

function validFormValues(
  overrides: Partial<TopupPromotionFormValues> = {}
): TopupPromotionFormValues {
  return {
    ...toTopupPromotionFormValues(null),
    name: 'Double 12',
    offers: [
      {
        ...toTopupPromotionFormValues(null).offers[0],
        minAmount: '50',
        total: '55',
      },
    ],
    ...overrides,
  }
}

/** A USD site with the default 500000 quota per unit. */
const USD_UNIT = { tokens: false, quotaPerUnit: 500000 }
const TOKENS_UNIT = { tokens: true, quotaPerUnit: 500000 }

function issuePaths(values: TopupPromotionFormValues, unit = USD_UNIT) {
  const result = createTopupPromotionFormSchema(unit).safeParse(values)
  return result.success
    ? []
    : result.error.issues.map((issue) => issue.path.join('.'))
}

describe('top-up promotions option value', () => {
  it('serializes every field in the stored order, with empty ids for new entries', () => {
    const value = serializeTopupPromotionSettings([
      toTopupPromotionSetting(validFormValues(), ''),
    ])

    expect(value).toBe(
      '[{"id":"","name":"Double 12","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"","kind":"bonus","min_amount":50,"max_amount":0,"rate":0,"bonus":5,"once_per_user":false,"new_users_only":false}]}]'
    )
  })

  it('reads the stored list back unchanged', () => {
    expect(
      serializeTopupPromotionSettings(parseTopupPromotionSettings(STORED))
    ).toBe(STORED)
  })

  it('drops malformed entries and reads a non-array value as no promotions', () => {
    expect(parseTopupPromotionSettings('{"id":"x"}')).toEqual([])
    expect(
      parseTopupPromotionSettings(
        '[{"id":"a","name":"A","enabled":true,"offers":[{"id":"o","kind":"gift"}]},"x"]'
      )
    ).toEqual([
      {
        id: 'a',
        name: 'A',
        enabled: true,
        starts_at: 0,
        ends_at: 0,
        offers: [],
      },
    ])
  })

  it('stores "top up 1000, get 1074.9" as a bonus of exactly 74.9', () => {
    const setting = toTopupPromotionSetting(
      validFormValues({
        offers: [
          {
            ...validFormValues().offers[0],
            minAmount: '1000',
            maxAmount: '1000',
            total: '1074.9',
          },
        ],
      }),
      'keep-this-id'
    )

    expect(setting.id).toBe('keep-this-id')
    expect(setting.offers[0]).toMatchObject({
      min_amount: 1000,
      bonus: 74.9,
      rate: 0,
    })
  })

  it('shows a stored bonus as the amount credited for its threshold', () => {
    const [stored] = parseTopupPromotionSettings(STORED)
    const values = toTopupPromotionFormValues(stored)

    expect(values.offers[0]).toMatchObject({ minAmount: '50', total: '55' })
    expect(values.offers[1]).toMatchObject({ kind: 'discount', rate: '0.85' })
  })
})

describe('top-up promotion status', () => {
  const promotion = { enabled: true, starts_at: 1000, ends_at: 2000 }

  it.each([
    [999, 'not_started'],
    [1000, 'active'],
    [1999, 'active'],
    [2000, 'ended'],
  ] as const)(
    'at %s the promotion is %s (start inclusive, end exclusive)',
    (now, phase) => {
      expect(getTopupPromotionPhase(promotion, now)).toBe(phase)
    }
  )

  it('a disabled promotion is Disabled whatever the time', () => {
    expect(getTopupPromotionPhase({ ...promotion, enabled: false }, 1500)).toBe(
      'disabled'
    )
  })
})

describe('top-up promotion dialog validation', () => {
  it('accepts a named promotion with one bonus offer', () => {
    expect(issuePaths(validFormValues())).toEqual([])
  })

  it('refuses an end that is not later than the start', () => {
    const start = new Date('2030-01-02T00:00:00Z')
    expect(
      issuePaths(validFormValues({ startsAt: start, endsAt: start }))
    ).toEqual(['endsAt'])
  })

  it('refuses a name longer than 64 characters', () => {
    expect(issuePaths(validFormValues({ name: '活'.repeat(65) }))).toEqual([
      'name',
    ])
  })

  it.each([
    ['a threshold of 0', { minAmount: '0' }, 'offers.0.minAmount'],
    ['a fractional threshold', { minAmount: '10.5' }, 'offers.0.minAmount'],
    [
      'a maximum below the threshold',
      { maxAmount: '20' },
      'offers.0.maxAmount',
    ],
    [
      'a bonus total not above the threshold',
      { total: '50' },
      'offers.0.total',
    ],
    ['a bonus with 3 decimals', { total: '55.125' }, 'offers.0.total'],
    [
      'a discount rate of 1',
      { kind: 'discount' as const, rate: '1' },
      'offers.0.rate',
    ],
    [
      'a discount rate with 5 decimals',
      { kind: 'discount' as const, rate: '0.92515' },
      'offers.0.rate',
    ],
  ])('refuses %s', (_case, offer, path) => {
    const values = validFormValues({
      offers: [{ ...validFormValues().offers[0], ...offer }],
    })
    expect(issuePaths(values)).toEqual([path])
  })

  it('refuses a bonus that rounds to no token on a TOKENS site', () => {
    const values = validFormValues({
      offers: [
        { ...validFormValues().offers[0], minAmount: '1000', total: '1000.4' },
      ],
    })
    expect(issuePaths(values, USD_UNIT)).toEqual([])
    expect(issuePaths(values, TOKENS_UNIT)).toEqual(['offers.0.total'])
  })

  it('accepts a half-token bonus on a TOKENS site, as the server rounds it up', () => {
    const values = validFormValues({
      offers: [
        { ...validFormValues().offers[0], minAmount: '1000', total: '1000.5' },
      ],
    })
    expect(issuePaths(values, TOKENS_UNIT)).toEqual([])
  })

  it('refuses a bonus whose quota exceeds the wallet ceiling', () => {
    // 18014398509.48 × 500000 fits under 2^53 − 1; .49 does not.
    const offer = { ...validFormValues().offers[0], minAmount: '1' }
    expect(
      issuePaths(
        validFormValues({ offers: [{ ...offer, total: '18014398510.48' }] })
      )
    ).toEqual([])
    expect(
      issuePaths(
        validFormValues({ offers: [{ ...offer, total: '18014398510.49' }] })
      )
    ).toEqual(['offers.0.total'])
  })

  it('accepts a 4-decimal discount rate limited to one amount', () => {
    const values = validFormValues({
      offers: [
        {
          ...validFormValues().offers[0],
          kind: 'discount',
          minAmount: '1000',
          maxAmount: '1000',
          rate: '0.9251',
        },
      ],
    })
    expect(issuePaths(values)).toEqual([])
  })
})

describe('top-up promotions settings section', () => {
  it('lists stored promotions with their status by the browser clock and their offers', () => {
    render(<SectionFixture promotions={STORED} />)

    const rows = screen.getAllByRole('row').slice(1)
    expect(rows).toHaveLength(4)
    expect(rows[0]).toHaveTextContent('Double 12')
    expect(within(rows[0]).getByText('Active')).toBeVisible()
    expect(rows[0]).toHaveTextContent('Top up 50 or more')
    expect(rows[0]).toHaveTextContent('Promo +5')
    expect(rows[0]).toHaveTextContent('Promo 15% off')
    expect(within(rows[0]).getByText('Once per user')).toBeVisible()
    expect(within(rows[1]).getByText('Not started')).toBeVisible()
    expect(within(rows[1]).getByText('New users only')).toBeVisible()
    expect(within(rows[2]).getByText('Ended')).toBeVisible()
    expect(within(rows[3]).getByText('Disabled')).toBeVisible()
  })

  it('shows each start and end time with the UTC offset it was entered in', () => {
    render(<SectionFixture promotions={STORED} />)

    const rows = screen.getAllByRole('row').slice(1)
    expect(rows[0]).toHaveTextContent(
      /\d{2}:\d{2}:\d{2} UTC[+-]\d{2}:\d{2} to .+ UTC[+-]\d{2}:\d{2}/
    )
    expect(rows[1]).toHaveTextContent(/From .+ UTC[+-]\d{2}:\d{2}/)
  })

  it('an empty submit shows the errors and adds nothing', async () => {
    const user = userEvent.setup()
    render(<SectionFixture promotions='[]' />)

    await user.click(screen.getByRole('button', { name: 'Add promotion' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))

    expect(
      await within(dialog).findByText('Enter a name of 1 to 64 characters')
    ).toBeVisible()
    expect(
      within(dialog).getByText(
        'Enter a whole number from 1 to 1,000,000,000,000'
      )
    ).toBeVisible()
    expect(
      within(dialog).getByText(
        'Enter an amount greater than the top-up amount, with at most 2 decimal places'
      )
    ).toBeVisible()
    expect(screen.getByRole('dialog')).toBeVisible()
  })

  it('adds "top up 50, get 55" and saves the whole list', async () => {
    const user = userEvent.setup()
    storedAfterSave = JSON.stringify([
      {
        id: 'aaaaaaaaaaaaaaaa',
        name: 'Double 12',
        enabled: true,
        starts_at: 0,
        ends_at: 0,
        offers: [
          {
            id: 'bbbbbbbbbbbbbbbb',
            kind: 'bonus',
            min_amount: 50,
            max_amount: 0,
            rate: 0,
            bonus: 5,
            once_per_user: false,
            new_users_only: false,
          },
        ],
      },
    ])
    render(<SectionFixture promotions='[]' />)

    await user.click(screen.getByRole('button', { name: 'Add promotion' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(
      within(dialog).getByLabelText('Promotion name'),
      'Double 12'
    )
    fireEvent.change(within(dialog).getByLabelText('Top up'), {
      target: { value: '50' },
    })
    fireEvent.change(within(dialog).getByLabelText('Get'), {
      target: { value: '55' },
    })
    expect(within(dialog).getByText('Bonus: 5')).toBeVisible()
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )

    await user.click(screen.getByRole('button', { name: 'Save promotions' }))

    await waitFor(() => expect(savedOptions).toHaveLength(1))
    expect(savedOptions[0]).toEqual({
      key: KEY,
      value:
        '[{"id":"","name":"Double 12","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"","kind":"bonus","min_amount":50,"max_amount":0,"rate":0,"bonus":5,"once_per_user":false,"new_users_only":false}]}]',
    })
    // After the save the form holds the stored list, ids included, so it is
    // no longer dirty.
    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: 'Save promotions' })
      ).toBeDisabled()
    )
  })

  it('on a TOKENS site says on the Get field that a bonus below one token is refused', async () => {
    useSystemConfigStore.getState().setConfig({
      currency: { ...DEFAULT_CURRENCY_CONFIG, quotaDisplayType: 'TOKENS' },
    })
    const user = userEvent.setup()
    render(<SectionFixture promotions='[]' />)

    await user.click(screen.getByRole('button', { name: 'Add promotion' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(
      within(dialog).getByLabelText('Promotion name'),
      'Double 12'
    )
    fireEvent.change(within(dialog).getByLabelText('Top up'), {
      target: { value: '1000' },
    })
    fireEvent.change(within(dialog).getByLabelText('Get'), {
      target: { value: '1000.4' },
    })
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))

    const message = await within(dialog).findByText(
      'The bonus must convert to 1 to 9,007,199,254,740,991 quota'
    )
    expect(within(dialog).getByLabelText('Get')).toHaveAttribute(
      'aria-describedby',
      expect.stringContaining(message.id)
    )
    expect(within(dialog).getByLabelText('Get')).toHaveAttribute(
      'aria-invalid',
      'true'
    )
    expect(screen.getByRole('dialog')).toBeVisible()
  })

  it('switching an offer to a discount asks for a pay rate below 1', async () => {
    const user = userEvent.setup()
    render(<SectionFixture promotions='[]' />)

    await user.click(screen.getByRole('button', { name: 'Add promotion' }))
    const dialog = await screen.findByRole('dialog')
    await user.type(
      within(dialog).getByLabelText('Promotion name'),
      'First top-up'
    )
    await user.click(within(dialog).getByLabelText('Type'))
    await user.click(await screen.findByRole('option', { name: 'Discount' }))
    fireEvent.change(within(dialog).getByLabelText('Minimum amount'), {
      target: { value: '10' },
    })
    fireEvent.change(within(dialog).getByLabelText('Pay rate'), {
      target: { value: '1' },
    })
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))
    expect(
      await within(dialog).findByText(
        'Enter a rate greater than 0 and less than 1, with at most 4 decimal places'
      )
    ).toBeVisible()

    fireEvent.change(within(dialog).getByLabelText('Pay rate'), {
      target: { value: '0.8' },
    })
    expect(within(dialog).getByText('Promo 20% off')).toBeVisible()
    await user.click(
      within(dialog).getByRole('switch', { name: 'New users only' })
    )
    await user.click(within(dialog).getByRole('button', { name: 'Add' }))

    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
    const row = screen.getAllByRole('row')[1]
    expect(row).toHaveTextContent('First top-up')
    expect(row).toHaveTextContent('Promo 20% off')
    expect(within(row).getByText('New users only')).toBeVisible()
  })

  it('names the start and end controls and ties the time zone and the end error to them', async () => {
    const user = userEvent.setup()
    const start = NOW + DAY
    render(
      <SectionFixture
        promotions={JSON.stringify([
          {
            ...JSON.parse(STORED)[0],
            starts_at: start,
            ends_at: start,
          },
        ])}
      />
    )

    await user.click(screen.getByRole('button', { name: 'Edit' }))
    const dialog = await screen.findByRole('dialog')
    const startButton = within(dialog).getByRole('button', {
      name: /^Starts at \d{4}-\d{2}-\d{2}$/,
    })
    const endButton = within(dialog).getByRole('button', {
      name: /^Ends at \d{4}-\d{2}-\d{2}$/,
    })
    expect(within(dialog).getByLabelText('Starts at Time')).toBeEnabled()
    expect(within(dialog).getByLabelText('Ends at Time')).toBeEnabled()
    expect(within(dialog).getByLabelText('Starts at')).toBe(startButton)
    expect(startButton).toHaveAccessibleDescription(
      /^Time zone: .*UTC[+-]\d{2}:\d{2}/
    )

    await user.click(within(dialog).getByRole('button', { name: 'Update' }))

    await waitFor(() =>
      expect(endButton).toHaveAttribute('aria-invalid', 'true')
    )
    expect(endButton).toHaveAccessibleDescription(
      /The end must be later than the start/
    )
    expect(startButton).not.toHaveAttribute('aria-invalid')
  })

  it('deleting a promotion asks first and saves the list without it', async () => {
    const user = userEvent.setup()
    render(<SectionFixture promotions={STORED} />)

    const row = screen.getAllByRole('row')[2]
    await user.click(within(row).getByRole('button', { name: 'Open menu' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }))
    const confirm = await screen.findByRole('alertdialog')
    expect(confirm).toHaveTextContent('Spring')
    await user.click(within(confirm).getByRole('button', { name: 'Delete' }))

    await waitFor(() => expect(screen.getAllByRole('row')).toHaveLength(4))
    await user.click(screen.getByRole('button', { name: 'Save promotions' }))
    await waitFor(() => expect(savedOptions).toHaveLength(1))
    const saved = JSON.parse(savedOptions[0].value) as Array<{ name: string }>
    expect(saved.map((promotion) => promotion.name)).toEqual([
      'Double 12',
      'Last year',
      'Paused',
    ])
  })

  it('a viewer who may not save sees the promotions without add, edit or delete', () => {
    render(<SectionFixture promotions={STORED} readOnly />)

    expect(screen.getAllByRole('row')).toHaveLength(5)
    expect(
      screen.queryByRole('button', { name: 'Add promotion' })
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Open menu' })
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Save promotions' })
    ).not.toBeInTheDocument()
  })
})
