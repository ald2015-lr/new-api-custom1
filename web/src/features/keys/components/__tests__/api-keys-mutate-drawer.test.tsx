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
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, test, vi } from 'vitest'

import type { ApiKey } from '../../types'

const { createInstance } = await import('i18next')
const { I18nextProvider, initReactI18next } = await import('react-i18next')
const { QueryClient, QueryClientProvider } =
  await import('@tanstack/react-query')
const { api } = await import('@/lib/api')
const { ApiKeysProvider } = await import('../api-keys-provider')
const { ApiKeysMutateDrawer } = await import('../api-keys-mutate-drawer')

const i18n = createInstance()
await i18n.use(initReactI18next).init({
  lng: 'en',
  resources: { en: { translation: {} } },
})

type ApiMethod = (url: string, data?: unknown) => Promise<{ data: unknown }>
type MockableApi = {
  get: ApiMethod
  post: ApiMethod
  put: ApiMethod
}
type RenderedDrawer = {
  queryClient: InstanceType<typeof QueryClient>
}

const apiClient = api as unknown as MockableApi
const originalGet = apiClient.get
const originalPost = apiClient.post
const originalPut = apiClient.put
let renderedDrawer: RenderedDrawer | null = null

function installApiFixtures(createdPayloads: Array<Record<string, unknown>>) {
  apiClient.get = async (url) => {
    switch (url) {
      case '/api/status':
        return { data: { data: { default_use_auto_group: true } } }
      case '/api/user/models':
        return { data: { success: true, data: [] } }
      case '/api/user/self/groups':
        return {
          data: {
            success: true,
            data: {
              auto: { desc: 'Automatic routing', ratio: 'auto' },
              default: { desc: 'Standard access', ratio: 1 },
              vip: { desc: 'Priority access', ratio: 2 },
            },
          },
        }
      case '/api/token/auto-groups':
        return {
          data: {
            success: true,
            data: { groups: ['vip', 'default'], max_count: 3 },
          },
        }
      default:
        throw new Error(`Unexpected GET ${url}`)
    }
  }
  apiClient.post = async (url, data) => {
    expect(url).toBe('/api/token/')
    expect(data && typeof data === 'object').toBeTruthy()
    createdPayloads.push(data as Record<string, unknown>)
    return { data: { success: true, data: {} } }
  }
}

function installUpdateFixture(
  updatedPayloads: Array<Record<string, unknown>>
): void {
  apiClient.put = async (url, data) => {
    expect(url).toBe('/api/token/')
    updatedPayloads.push(data as Record<string, unknown>)
    return { data: { success: true, data: {} } }
  }
}

function buildExistingKey(overrides: Partial<ApiKey>): ApiKey {
  return {
    id: 7,
    name: 'legacy',
    key: 'sk-legacy',
    status: 1,
    remain_quota: 0,
    used_quota: 0,
    unlimited_quota: true,
    expired_time: -1,
    created_time: 0,
    accessed_time: 0,
    group: 'default',
    auto_groups: null,
    cross_group_retry: false,
    model_limits_enabled: false,
    model_limits: '',
    allow_ips: '',
    allow_user_quota_query: false,
    novelai_anlas: '',
    rate_limit_count: 0,
    rate_limit_minutes: 0,
    ...overrides,
  }
}

const DEFAULT_USER_GROUPS = {
  success: true,
  data: {
    auto: { desc: 'Automatic routing', ratio: 'auto' },
    default: { desc: 'Standard access', ratio: 1 },
    vip: { desc: 'Priority access', ratio: 2 },
  },
}

const USER_GROUPS_WITH_LOCKED = {
  ...DEFAULT_USER_GROUPS,
  locked: {
    svip: {
      desc: 'Gated access',
      ratio: 0.8,
      min_topup: 50,
      current_topup: 20,
      whitelist_only: false,
    },
  },
}

async function renderDrawer(
  options: {
    userGroups?: Record<string, unknown>
    currentRow?: ApiKey
  } = {}
): Promise<void> {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const freshAt = Date.now() + 60_000
  queryClient.setQueryData(
    ['status'],
    { default_use_auto_group: true },
    { updatedAt: freshAt }
  )
  queryClient.setQueryData(
    ['user-models'],
    { success: true, data: [] },
    { updatedAt: freshAt }
  )
  queryClient.setQueryData(
    ['user-groups'],
    options.userGroups ?? DEFAULT_USER_GROUPS,
    { updatedAt: freshAt }
  )
  if (options.currentRow) {
    queryClient.setQueryData(
      ['api-key', options.currentRow.id],
      { success: true, data: options.currentRow },
      { updatedAt: freshAt }
    )
  }
  queryClient.setQueryData(
    ['token-auto-groups'],
    {
      success: true,
      data: { groups: ['vip', 'default'], max_count: 3 },
    },
    { updatedAt: freshAt }
  )
  renderedDrawer = { queryClient }

  render(
    <QueryClientProvider client={queryClient}>
      <I18nextProvider i18n={i18n}>
        <ApiKeysProvider>
          <ApiKeysMutateDrawer
            open
            onOpenChange={() => undefined}
            currentRow={options.currentRow}
          />
        </ApiKeysProvider>
      </I18nextProvider>
    </QueryClientProvider>
  )
  await waitFor(
    () => {
      const saveButton = findButton('Save changes', false)
      expect(saveButton).toBeEnabled()
    },
    { timeout: 1500 }
  )
}

function findButton(text: string, required: true): HTMLButtonElement
function findButton(text: string, required: false): HTMLButtonElement | null
function findButton(text: string, required = true): HTMLButtonElement | null {
  const button = screen
    .queryAllByRole<HTMLButtonElement>('button')
    .find((candidate) => candidate.textContent?.includes(text))
  if (required && !button) {
    throw new Error(`Expected button containing "${text}"`)
  }
  return button ?? null
}

function getControlByLabel(labelText: 'Name' | 'Quantity'): HTMLInputElement
function getControlByLabel(labelText: 'Group'): HTMLButtonElement
function getControlByLabel(labelText: 'Auto group order'): HTMLElement
function getControlByLabel(labelText: string): HTMLElement {
  const label = [...document.querySelectorAll<HTMLLabelElement>('label')].find(
    (candidate) => candidate.textContent?.trim() === labelText
  )
  if (!label) {
    throw new Error(`Expected label "${labelText}"`)
  }

  const control =
    label.control ??
    label
      .closest('[data-slot="form-item"]')
      ?.querySelector<HTMLElement>(
        '[data-slot="form-control"], input, textarea, button[role="combobox"], [role="group"]'
      )
  if (!control) {
    throw new Error(`Expected control for label "${labelText}"`)
  }
  return control
}

function changeInput(input: HTMLInputElement, value: string): void {
  fireEvent.input(input, { target: { value } })
}

function selectComboboxOption(
  trigger: HTMLButtonElement,
  optionDescription: string
): void {
  fireEvent.click(trigger)
  const option = [
    ...document.querySelectorAll<HTMLElement>('[data-slot="command-item"]'),
  ].find((candidate) => candidate.textContent?.includes(optionDescription))
  if (!option) {
    throw new Error(`Expected option containing "${optionDescription}"`)
  }
  fireEvent.click(option)
}

afterEach(() => {
  apiClient.get = originalGet
  apiClient.post = originalPost
  apiClient.put = originalPut
  localStorage.clear()
  if (renderedDrawer) {
    renderedDrawer.queryClient.clear()
    renderedDrawer = null
  }
})

describe('API keys mutate drawer Auto group integration', () => {
  test('inherits the root Auto order and sends an empty override for every batch-created key', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    const groupTrigger = getControlByLabel('Group')
    expect(groupTrigger.textContent?.includes('auto')).toBe(true)
    expect(
      document.body.textContent?.includes(
        'Using the complete global Auto order (2 groups)'
      )
    ).toBe(true)
    expect(
      [
        ...document.querySelectorAll('[data-slot="global-auto-order-name"]'),
      ].map((item) => item.textContent)
    ).toEqual(['vip', 'default'])
    expect(findButton('Restore global Auto', true).disabled).toBe(true)

    changeInput(getControlByLabel('Name'), 'batch')
    changeInput(getControlByLabel('Quantity'), '2')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(2))

    expect(createdPayloads.length).toBe(2)
    expect(createdPayloads[0]?.name).toBe('batch')
    for (const payload of createdPayloads) {
      expect(payload.group).toBe('auto')
      expect(payload.auto_groups).toEqual([])
      expect(payload.cross_group_retry).toBe(true)
    }
  })

  test('reverts a concrete group back to Follow user group and sends an empty group', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    const groupTrigger = getControlByLabel('Group')
    selectComboboxOption(groupTrigger, 'Priority access')
    selectComboboxOption(groupTrigger, 'Follow user group')
    expect(groupTrigger.textContent?.includes('Follow user group')).toBe(true)

    changeInput(getControlByLabel('Name'), 'inherit')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]?.group).toBe('')
  })

  test('preserves an unsaved custom order and mode after Auto to ordinary to Auto changes', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    const autoOrderControl = getControlByLabel('Auto group order')
    const addGroupTrigger = autoOrderControl.querySelector<HTMLButtonElement>(
      'button[role="combobox"]'
    )
    if (!addGroupTrigger) {
      throw new Error('Expected Auto group order combobox')
    }
    selectComboboxOption(addGroupTrigger, 'Priority access')

    expect(
      document.querySelector('button[aria-label="Remove vip"]')
    ).toBeTruthy()
    expect(document.body.textContent?.includes('1 / 3 groups selected')).toBe(
      true
    )
    expect(findButton('Restore global Auto', true).disabled).toBe(false)

    const groupTrigger = getControlByLabel('Group')
    selectComboboxOption(groupTrigger, 'Standard access')
    expect(document.querySelector('button[aria-label="Remove vip"]')).toBe(null)
    selectComboboxOption(groupTrigger, 'Automatic routing')

    expect(
      document.querySelector('button[aria-label="Remove vip"]')
    ).toBeTruthy()
    expect(document.body.textContent?.includes('1 / 3 groups selected')).toBe(
      true
    )
    expect(findButton('Restore global Auto', true).disabled).toBe(false)

    changeInput(getControlByLabel('Name'), 'custom')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]?.auto_groups).toEqual(['vip'])
  })
})

describe('API keys mutate drawer NovelAI Anlas', () => {
  test('a new key set to use the free allowance only sends free_only', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    const choice = screen.getByRole('combobox', { name: 'NovelAI Anlas' })
    expect(choice).toHaveTextContent('Follow site default')
    await userEvent.click(choice)
    await userEvent.click(
      await screen.findByRole('option', { name: 'Free allowance only' })
    )
    expect(choice).toHaveTextContent('Free allowance only')

    changeInput(getControlByLabel('Name'), 'novelai')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]?.novelai_anlas).toBe('free_only')
  })

  test('the choice describes Allow Anlas without promising Anlas billing', async () => {
    installApiFixtures([])
    await renderDrawer()

    expect(
      screen.getByRole('combobox', { name: 'NovelAI Anlas' })
    ).toHaveAccessibleDescription(
      /Allow Anlas: requests are generated as asked, including larger, longer or more images that spend Anlas, and may cost more\.$/
    )
  })

  test('an existing key that allows Anlas shows it and keeps it on save', async () => {
    const updatedPayloads: Array<Record<string, unknown>> = []
    installApiFixtures([])
    installUpdateFixture(updatedPayloads)
    await renderDrawer({
      currentRow: buildExistingKey({ novelai_anlas: 'allow_anlas' }),
    })

    expect(
      screen.getByRole('combobox', { name: 'NovelAI Anlas' })
    ).toHaveTextContent('Allow Anlas')

    changeInput(getControlByLabel('Name'), 'renamed')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(updatedPayloads).toHaveLength(1))
    expect(updatedPayloads[0]?.novelai_anlas).toBe('allow_anlas')
  })
})

describe('API keys mutate drawer rate limit', () => {
  const requests = () =>
    screen.getByRole('spinbutton', { name: 'Rate limit (requests)' })
  const minutes = () =>
    screen.getByRole('spinbutton', { name: 'Within (minutes)' })

  test('a new key has no limit unless one is entered', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    expect(requests()).toHaveValue(null)
    expect(minutes()).toHaveValue(1)
    expect(screen.getByText('Leave empty for no limit.')).toBeInTheDocument()
    changeInput(getControlByLabel('Name'), 'unlimited')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]).toMatchObject({
      rate_limit_count: 0,
      rate_limit_minutes: 0,
    })
  })

  test('one request per minute is described and sent', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    fireEvent.change(requests(), { target: { value: '1' } })
    expect(
      screen.getByText(
        /^This API key can make at most 1 request\(s\) in any 1 minute\(s\)/
      )
    ).toBeInTheDocument()
    changeInput(getControlByLabel('Name'), 'slow')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]).toMatchObject({
      rate_limit_count: 1,
      rate_limit_minutes: 1,
    })
  })

  test.each([
    ['too many requests', '10001', '1', 'requests'],
    ['a part of a request', '1.5', '1', 'requests'],
    ['too long a window', '5', '1441', 'minutes'],
    ['no window', '5', '', 'minutes'],
  ] as const)(
    '%s marks the field and saves nothing',
    async (_, count, window, invalid) => {
      const createdPayloads: Array<Record<string, unknown>> = []
      installApiFixtures(createdPayloads)
      await renderDrawer()

      changeInput(getControlByLabel('Name'), 'invalid')
      fireEvent.change(requests(), { target: { value: count } })
      fireEvent.change(minutes(), { target: { value: window } })
      fireEvent.click(findButton('Save changes', true))
      const field = invalid === 'requests' ? requests() : minutes()
      const other = invalid === 'requests' ? minutes() : requests()
      await waitFor(() => expect(field).toHaveAttribute('aria-invalid', 'true'))
      expect(other).toHaveAttribute('aria-invalid', 'false')
      expect(
        screen.queryByText(/^This API key can make at most/)
      ).not.toBeInTheDocument()
      expect(createdPayloads).toHaveLength(0)
    }
  )

  test('the minutes can be retyped after clearing them', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    changeInput(getControlByLabel('Name'), 'retyped')
    await userEvent.type(requests(), '1')
    await userEvent.type(minutes(), '{Backspace}5')
    expect(minutes()).toHaveValue(5)
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]).toMatchObject({
      rate_limit_count: 1,
      rate_limit_minutes: 5,
    })
  })

  test('text that is no number is refused, not saved as no limit', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    changeInput(getControlByLabel('Name'), 'unreadable')
    // What a browser reports for "-": an empty value that is bad input.
    Object.defineProperty(requests(), 'validity', { value: { badInput: true } })
    fireEvent.input(requests())
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() =>
      expect(requests()).toHaveAttribute('aria-invalid', 'true')
    )
    expect(createdPayloads).toHaveLength(0)
  })

  test('clearing the requests clears the error of the minutes', async () => {
    installApiFixtures([])
    await renderDrawer()

    changeInput(getControlByLabel('Name'), 'cleared')
    fireEvent.change(requests(), { target: { value: '5' } })
    fireEvent.change(minutes(), { target: { value: '' } })
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() =>
      expect(minutes()).toHaveAttribute('aria-invalid', 'true')
    )
    fireEvent.change(requests(), { target: { value: '' } })
    await waitFor(() =>
      expect(minutes()).toHaveAttribute('aria-invalid', 'false')
    )
  })

  test('clearing the requests of an existing key removes its limit', async () => {
    const updatedPayloads: Array<Record<string, unknown>> = []
    installApiFixtures([])
    installUpdateFixture(updatedPayloads)
    await renderDrawer({
      currentRow: buildExistingKey({
        rate_limit_count: 3,
        rate_limit_minutes: 10,
      }),
    })

    expect(requests()).toHaveValue(3)
    expect(minutes()).toHaveValue(10)
    fireEvent.change(requests(), { target: { value: '' } })
    fireEvent.change(minutes(), { target: { value: '' } })
    expect(requests()).toHaveValue(null)
    expect(minutes()).toHaveValue(null)
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(updatedPayloads).toHaveLength(1))
    expect(updatedPayloads[0]).toMatchObject({
      rate_limit_count: 0,
      rate_limit_minutes: 0,
    })
  })
})

describe('API keys mutate drawer recharge-gated groups', () => {
  test('leaves a locked group out of the Auto group order candidates', async () => {
    installApiFixtures([])
    await renderDrawer({ userGroups: USER_GROUPS_WITH_LOCKED })
    const addGroupTrigger = getControlByLabel(
      'Auto group order'
    ).querySelector<HTMLButtonElement>('button[role="combobox"]')
    if (!addGroupTrigger) {
      throw new Error('Expected Auto group order combobox')
    }

    fireEvent.click(addGroupTrigger)

    const candidates = [
      ...document.querySelectorAll<HTMLElement>('[data-slot="command-item"]'),
    ].map((item) => item.textContent ?? '')
    expect(candidates.some((text) => text.includes('Priority access'))).toBe(
      true
    )
    expect(candidates.some((text) => text.includes('Gated access'))).toBe(false)
  })

  test('says which top-ups count when the locked group is a new top-up activity', async () => {
    installApiFixtures([])
    const svip = USER_GROUPS_WITH_LOCKED.locked.svip
    await renderDrawer({
      userGroups: {
        ...USER_GROUPS_WITH_LOCKED,
        locked: {
          ...USER_GROUPS_WITH_LOCKED.locked,
          svip: { ...svip, starts_at: 1_000_000_000, ends_at: 4_000_000_000 },
        },
      },
      currentRow: buildExistingKey({ group: 'svip' }),
    })

    expect(getControlByLabel('Group')).toHaveTextContent(
      /Only top-ups in this time count: 2001-\d\d-\d\d .* to 2096-\d\d-\d\d/
    )
  })

  test('keeps the locked group of an existing key selected with a warning', async () => {
    installApiFixtures([])
    await renderDrawer({
      userGroups: USER_GROUPS_WITH_LOCKED,
      currentRow: buildExistingKey({ group: 'svip' }),
    })

    const groupTrigger = getControlByLabel('Group')

    expect(groupTrigger).toHaveTextContent('svip')
    expect(groupTrigger).toHaveTextContent(
      'Requires cumulative top-up of 50 (current 20)'
    )
    expect(
      screen.getByText(
        'Requests with this API key fail until you meet the group requirement. Choose another group to keep using it.'
      )
    ).toBeInTheDocument()
  })

  test('keeps a locked group in the custom Auto order when an existing key is renamed', async () => {
    const updatedPayloads: Array<Record<string, unknown>> = []
    installApiFixtures([])
    installUpdateFixture(updatedPayloads)
    await renderDrawer({
      userGroups: USER_GROUPS_WITH_LOCKED,
      currentRow: buildExistingKey({
        group: 'auto',
        auto_groups: ['svip', 'default'],
        cross_group_retry: true,
      }),
    })

    changeInput(getControlByLabel('Name'), 'renamed')
    fireEvent.click(findButton('Save changes', true))

    await waitFor(() => expect(updatedPayloads).toHaveLength(1))
    expect(updatedPayloads[0]?.auto_groups).toEqual(['svip', 'default'])
  })

  test('saves a rename when the custom Auto order holds only a locked group', async () => {
    const updatedPayloads: Array<Record<string, unknown>> = []
    installApiFixtures([])
    installUpdateFixture(updatedPayloads)
    await renderDrawer({
      userGroups: USER_GROUPS_WITH_LOCKED,
      currentRow: buildExistingKey({
        group: 'auto',
        auto_groups: ['svip'],
        cross_group_retry: true,
      }),
    })

    changeInput(getControlByLabel('Name'), 'renamed')
    fireEvent.click(findButton('Save changes', true))

    await waitFor(() => expect(updatedPayloads).toHaveLength(1))
    expect(updatedPayloads[0]?.auto_groups).toEqual(['svip'])
  })

  test('shows the lock reason on a locked entry of the custom Auto order', async () => {
    installApiFixtures([])
    await renderDrawer({
      userGroups: USER_GROUPS_WITH_LOCKED,
      currentRow: buildExistingKey({
        group: 'auto',
        auto_groups: ['svip', 'default'],
        cross_group_retry: true,
      }),
    })

    const lockedEntry = screen
      .getByRole('button', { name: 'Remove svip' })
      .closest('li')
    const usableEntry = screen
      .getByRole('button', { name: 'Remove default' })
      .closest('li')

    expect(lockedEntry).toHaveTextContent(
      'Requires cumulative top-up of 50 (current 20)'
    )
    expect(usableEntry).not.toHaveTextContent('Requires cumulative top-up')
  })
})

describe('API key expiry across editing sessions', () => {
  test.each(['close', 'save'] as const)(
    'keeps an uncached key non-expiring after %s of a key with an expiry',
    async (finish) => {
      installApiFixtures([])
      const first: ApiKey = {
        id: 1,
        name: 'expiring',
        key: '',
        status: 1,
        remain_quota: 0,
        used_quota: 0,
        unlimited_quota: true,
        expired_time: 2000000000,
        created_time: 1,
        accessed_time: 0,
        group: 'default',
        auto_groups: [],
        cross_group_retry: false,
        model_limits_enabled: false,
        model_limits: '',
        allow_ips: '',
        allow_user_quota_query: true,
        novelai_anlas: '',
        rate_limit_count: 0,
        rate_limit_minutes: 0,
      }
      const second = { ...first, id: 2, name: 'non-expiring', expired_time: -1 }
      let resolveDetail!: (value: { data: unknown }) => void
      const detail = new Promise<{ data: unknown }>((resolve) => {
        resolveDetail = resolve
      })
      const getFixture = apiClient.get
      const get = vi.spyOn(apiClient, 'get').mockImplementation((url) => {
        if (url === '/api/token/1') {
          return Promise.resolve({ data: { success: true, data: first } })
        }
        if (url === '/api/token/2') return detail
        return getFixture(url)
      })
      const put = vi
        .spyOn(api, 'put')
        .mockResolvedValue({ data: { success: true } })
      const queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false } },
      })
      renderedDrawer = { queryClient }
      const close = vi.fn()
      const tree = (currentRow: ApiKey, open: boolean) => (
        <QueryClientProvider client={queryClient}>
          <I18nextProvider i18n={i18n}>
            <ApiKeysProvider>
              <ApiKeysMutateDrawer
                open={open}
                currentRow={currentRow}
                onOpenChange={close}
              />
            </ApiKeysProvider>
          </I18nextProvider>
        </QueryClientProvider>
      )
      const view = render(tree(first, true))
      await waitFor(() =>
        expect(findButton('Save changes', true)).toBeEnabled()
      )
      await waitFor(() => expect(screen.getByLabelText('Time')).toBeEnabled())

      if (finish === 'save') {
        fireEvent.click(findButton('Save changes', true))
        await waitFor(() => expect(put).toHaveBeenCalled())
        expect(put.mock.calls[0][1]).toMatchObject({
          id: 1,
          expired_time: 2000000000,
        })
      } else {
        fireEvent.click(screen.getAllByRole('button', { name: 'Close' })[0])
      }
      await waitFor(() => expect(close.mock.calls[0]?.[0]).toBe(false))
      view.rerender(tree(first, false))
      await waitFor(() =>
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      )
      view.rerender(tree(second, true))
      await waitFor(() => expect(get).toHaveBeenCalledWith('/api/token/2'))
      expect(findButton('Save changes', true)).toBeDisabled()
      await act(async () =>
        resolveDetail({ data: { success: true, data: second } })
      )
      await waitFor(() =>
        expect(findButton('Save changes', true)).toBeEnabled()
      )
      expect(
        screen.getByRole('button', { name: 'Never expires' })
      ).toBeVisible()
      expect(screen.getByLabelText('Time')).toBeDisabled()
      fireEvent.click(findButton('Save changes', true))
      await waitFor(() =>
        expect(put).toHaveBeenLastCalledWith(
          '/api/token/',
          expect.objectContaining({ id: 2, expired_time: -1 })
        )
      )
    }
  )

  test.each(['Never', 'Clear'])(
    'submits a non-expiring key when its date is cleared with %s',
    async (action) => {
      const payloads: Array<Record<string, unknown>> = []
      installApiFixtures(payloads)
      await renderDrawer()
      changeInput(getControlByLabel('Name'), 'no-expiry')
      fireEvent.click(screen.getByRole('button', { name: '1 Month' }))
      expect(screen.getByLabelText('Time')).toBeEnabled()
      fireEvent.click(screen.getByRole('button', { name: action }))
      expect(
        screen.getByRole('button', { name: 'Never expires' })
      ).toBeVisible()
      expect(screen.getByLabelText('Time')).toBeDisabled()
      fireEvent.click(findButton('Save changes', true))
      await waitFor(() => expect(payloads).toHaveLength(1))
      expect(payloads[0]?.expired_time).toBe(-1)
    }
  )
})

describe('API keys mutate drawer user quota query switch', () => {
  test('sends false for a new key after the switch, which starts on, is turned off', async () => {
    const createdPayloads: Array<Record<string, unknown>> = []
    installApiFixtures(createdPayloads)
    await renderDrawer()

    fireEvent.click(findButton('Advanced Settings', true))
    const quotaQuerySwitch = await screen.findByRole('switch', {
      name: 'Allow querying user quota',
    })
    expect(quotaQuerySwitch).toBeChecked()
    fireEvent.click(quotaQuerySwitch)
    expect(quotaQuerySwitch).not.toBeChecked()

    changeInput(getControlByLabel('Name'), 'no-user-quota')
    fireEvent.click(findButton('Save changes', true))
    await waitFor(() => expect(createdPayloads).toHaveLength(1))
    expect(createdPayloads[0]?.allow_user_quota_query).toBe(false)
  })
})
