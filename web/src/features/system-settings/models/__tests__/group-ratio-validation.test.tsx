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
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { RatioSettingsCard } from '../ratio-settings-card'

const modelDefaults = {
  ModelPrice: '{}',
  ModelRatio: '{}',
  CacheRatio: '{}',
  CreateCacheRatio: '{}',
  CompletionRatio: '{}',
  ImageRatio: '{}',
  AudioRatio: '{}',
  AudioCompletionRatio: '{}',
  ExposeRatioEnabled: false,
  BillingMode: '{}',
  BillingExpr: '{}',
  PluginBillingExpr: '{}',
}

const groupDefaults = {
  GroupRatio: '{"default":1,"vip":0.8}',
  TopupGroupRatio: '{}',
  UserUsableGroups: '{"default":"Standard","vip":"Premium"}',
  GroupGroupRatio: '{"vip":{"default":0.9}}',
  AutoGroups: '[]',
  MaxTokenAutoGroups: 5,
  DefaultUseAutoGroup: false,
  GroupSpecialUsableGroup: '{}',
}

function Page() {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      <RatioSettingsCard
        modelDefaults={modelDefaults}
        groupDefaults={groupDefaults}
        toolPricesDefault='{}'
        visibleTabs={['groups']}
      />
    </SettingsPageProvider>
  )
}

/** The page with the group settings; the ratios are those of default and vip. */
async function renderPage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const router = createRouter({
    routeTree: createRootRoute({ component: Page }),
    history: createMemoryHistory(),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return screen.findAllByRole('spinbutton', { name: 'Ratio' })
}

async function save() {
  await userEvent.click(
    screen.getByRole('button', { name: 'Save group settings' })
  )
}

/** What was sent to the server for the option, undefined when nothing was. */
function sentOption(key: string): unknown {
  for (const [, body] of vi.mocked(api.put).mock.calls) {
    const request = body as {
      options?: Array<{ key: string; value: string }>
      key: string
      value: string
    }
    const option = (request.options ?? [request]).find(
      (item) => item.key === key
    )
    if (option) return JSON.parse(option.value)
  }
  return undefined
}

beforeEach(() => {
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: [] } })
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('group ratio', () => {
  it('blocks saving with an error at the field while a ratio is blank, and saves once it is filled', async () => {
    const [, vipRatio] = await renderPage()

    await userEvent.clear(vipRatio)
    await save()

    expect(api.put).not.toHaveBeenCalled()
    expect(vipRatio).toHaveValue(null)
    expect(vipRatio).toHaveAttribute('aria-invalid', 'true')
    expect(vipRatio.parentElement).toHaveTextContent(
      'Please enter a valid number'
    )

    await userEvent.type(vipRatio, '0.5')
    expect(vipRatio).toHaveAttribute('aria-invalid', 'false')
    await save()

    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
    expect(sentOption('GroupRatio')).toEqual({ default: 1, vip: 0.5 })
  })

  it('saves an explicit 0, which makes the group free', async () => {
    const [, vipRatio] = await renderPage()

    await userEvent.clear(vipRatio)
    await userEvent.type(vipRatio, '0')
    await save()

    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
    expect(sentOption('GroupRatio')).toEqual({ default: 1, vip: 0 })
  })

  it('refuses a negative ratio at the field', async () => {
    const [, vipRatio] = await renderPage()

    fireEvent.change(vipRatio, { target: { value: '-0.5' } })
    await save()

    expect(vipRatio.parentElement).toHaveTextContent(
      'Must be greater than or equal to 0'
    )
    expect(api.put).not.toHaveBeenCalled()
  })

  it('goes back to a blank ratio when saving from another section, whatever is searched for', async () => {
    const [, vipRatio] = await renderPage()

    await userEvent.clear(vipRatio)
    await userEvent.type(
      screen.getByRole('textbox', {
        name: 'Search groups by name or description',
      }),
      'default'
    )
    await userEvent.click(screen.getByRole('tab', { name: 'Auto group order' }))
    await save()

    await waitFor(() => expect(vipRatio).toHaveFocus())
    expect(screen.getByRole('tab', { name: 'Pricing groups' })).toHaveAttribute(
      'aria-selected',
      'true'
    )
    expect(api.put).not.toHaveBeenCalled()

    // The search shows the row only while its ratio is invalid, and the first
    // character, a free group, makes it valid.
    await userEvent.keyboard('0.5')
    await save()

    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
    expect(sentOption('GroupRatio')).toEqual({ default: 1, vip: 0.5 })
  })

  it('keeps a row that was shown for its blank ratio until the search text changes', async () => {
    const [, vipRatio] = await renderPage()
    const search = screen.getByRole('textbox', {
      name: 'Search groups by name or description',
    })
    await userEvent.clear(vipRatio)
    await userEvent.type(search, 'default')

    await userEvent.type(vipRatio, '1.5')
    expect(vipRatio).toBeVisible()
    expect(vipRatio).toHaveValue(1.5)

    await userEvent.type(search, '{Backspace}')
    expect(screen.getAllByRole('spinbutton', { name: 'Ratio' })).toHaveLength(1)
    await save()
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
    expect(sentOption('GroupRatio')).toEqual({ default: 1, vip: 1.5 })
  })

  it('stays blank and unsaved after a look at the JSON', async () => {
    const [, vipRatio] = await renderPage()

    await userEvent.clear(vipRatio)
    await userEvent.click(
      screen.getByRole('button', { name: 'Switch to JSON' })
    )
    await save()
    expect(
      screen.getByText('Every group needs a ratio of 0 or more')
    ).toBeVisible()

    await userEvent.click(
      screen.getByRole('button', { name: 'Switch to Visual' })
    )
    await save()

    expect(screen.getAllByRole('spinbutton', { name: 'Ratio' })[1]).toHaveValue(
      null
    )
    expect(api.put).not.toHaveBeenCalled()
  })
})

describe('ratio override between groups', () => {
  async function openOverride() {
    await renderPage()
    await userEvent.click(
      screen.getByRole('tab', { name: 'Special ratio rules' })
    )
    await userEvent.click(screen.getByRole('button', { name: 'Rules for vip' }))
    await userEvent.click(screen.getByRole('button', { name: 'Edit' }))
    const dialog = await screen.findByRole('dialog')
    return { dialog, input: within(dialog).getByDisplayValue('0.9') }
  }

  it.each([
    ['', 'Please enter a valid number'],
    // Number.parseFloat reads 0 from it.
    ['0,8', 'Please enter a valid number'],
    ['-1', 'Must be greater than or equal to 0'],
  ])('refuses %j with an error at the field', async (value, message) => {
    const { dialog, input } = await openOverride()

    fireEvent.change(input, { target: { value } })
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Update' })
    )

    expect(within(dialog).getByText(message)).toBeVisible()
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('dialog')).toBeVisible()
  })

  it('saves an explicit 0', async () => {
    const { dialog, input } = await openOverride()

    await userEvent.clear(input)
    await userEvent.type(input, '0')
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Update' })
    )
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    )
    await save()

    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
    expect(sentOption('GroupGroupRatio')).toEqual({ vip: { default: 0 } })
  })
})
