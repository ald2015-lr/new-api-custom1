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
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ReferenceDialog } from '../components/reference-dialog'
import { ReferencesSection } from '../components/references-section'
import type { Baseline, Reference, VendorKeySource } from '../types'
import {
  ADMIN,
  mockApi,
  ok,
  reference,
  renderWithClient,
  vendorKeysAnswer,
} from './fixtures'

const PROFILE_WARNING =
  'Audits keep using the registered profile until this model is registered again. LINEUP pool and filler generation use the new one.'
const DISCRIMINATOR_NOTICE =
  'Registration needs at least one discriminator: a cheaper model this one could be swapped for.'
const LOCKED_HINT =
  'Cannot be changed after creation. To change it, delete it and create it again.'

const DISCRIMINATOR = reference({
  id: 4,
  model_key: 'gemini-3.8-flash-lite',
  role: 'discriminator',
  discriminator_ids: [],
})

function page<T>(items: T[]) {
  return ok({ page: 1, page_size: 100, total: items.length, items })
}

function serve(
  references: Reference[],
  baselines: Partial<Baseline>[] = [],
  vendorKeys: VendorKeySource[] = []
) {
  return mockApi({
    get: {
      [`${ADMIN}/references`]: () => ok(references),
      [`${ADMIN}/baselines`]: () => page(baselines),
      [`${ADMIN}/runs`]: () => page([]),
      [`${ADMIN}/audit-targets`]: () => ok([]),
      [`${ADMIN}/vendor-keys`]: () => vendorKeysAnswer(vendorKeys),
      [`${ADMIN}/registration-queue`]: () => ok([]),
    },
    post: { [`${ADMIN}/references`]: () => ok(reference({ id: 6 })) },
    put: { [`${ADMIN}/references/5`]: () => ok(reference()) },
  })
}

/** Fills the fields a new OpenRouter reference needs, except the key. */
async function fillNewReference() {
  await userEvent.type(
    await screen.findByRole('textbox', { name: 'Model key' }),
    'gemini-3.8-flash'
  )
  for (const name of [
    'Input price per million tokens (USD)',
    'Output price per million tokens (USD)',
  ]) {
    const price = screen.getByRole('spinbutton', { name })
    await userEvent.clear(price)
    await userEvent.type(price, '0.3')
  }
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('editing a reference', () => {
  it('sends only the price for a price-only edit', async () => {
    const api = serve([reference(), DISCRIMINATOR])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )
    const price = await screen.findByRole('spinbutton', {
      name: 'Input price per million tokens (USD)',
    })

    await userEvent.clear(price)
    await userEvent.type(price, '0.5')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.put).toHaveBeenCalled())
    expect(api.put).toHaveBeenCalledWith(`${ADMIN}/references/5`, {
      price_input_per_m: 0.5,
    })
  })

  it('keeps the OpenRouter model id when only the reasoning box changes, as the server resets the profile then', async () => {
    const api = serve([reference(), DISCRIMINATOR])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )
    const reasoning = await screen.findByRole('checkbox', {
      name: 'Reasoning model',
    })

    await userEvent.click(reasoning)
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.put).toHaveBeenCalled())
    expect(api.put).toHaveBeenCalledWith(`${ADMIN}/references/5`, {
      reasoning: false,
      upstream_model: 'google/gemini-3.8-flash',
    })
  })

  it('warns that audits keep the registered profile when the upstream id of a registered model changes', async () => {
    serve(
      [reference(), DISCRIMINATOR],
      [{ id: 9, reference_id: 5, status: 'active' }]
    )
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )
    const upstream = await screen.findByRole('textbox', {
      name: 'OpenRouter model id',
    })
    expect(screen.queryByText(PROFILE_WARNING)).not.toBeInTheDocument()

    await userEvent.type(upstream, '-001')

    expect(await screen.findByText(PROFILE_WARNING)).toBeVisible()
  })

  it('does not warn about the profile when only another reference of the model has a baseline', async () => {
    const api = serve(
      [reference(), DISCRIMINATOR],
      [{ id: 10, reference_id: 6, status: 'active' }]
    )
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )
    const upstream = await screen.findByRole('textbox', {
      name: 'OpenRouter model id',
    })
    await waitFor(() =>
      expect(api.get).toHaveBeenCalledWith(
        `${ADMIN}/baselines`,
        expect.anything()
      )
    )

    await userEvent.type(upstream, '-001')

    expect(screen.queryByText(PROFILE_WARNING)).not.toBeInTheDocument()
  })

  it('does not warn about the profile for a model without a baseline', async () => {
    serve([reference(), DISCRIMINATOR])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )
    const upstream = await screen.findByRole('textbox', {
      name: 'OpenRouter model id',
    })

    await userEvent.type(upstream, '-001')

    expect(screen.queryByText(PROFILE_WARNING)).not.toBeInTheDocument()
  })

  it('asks for a discriminator when a reference has none', async () => {
    serve([reference({ discriminator_ids: [] })])
    renderWithClient(
      <ReferenceDialog
        open
        onOpenChange={vi.fn()}
        reference={reference({ discriminator_ids: [] })}
      />
    )

    expect(await screen.findByText(DISCRIMINATOR_NOTICE)).toBeVisible()
    expect(
      screen.getByRole('button', { name: 'Create discriminator' })
    ).toBeVisible()
  })

  it('does not ask for a discriminator when one is set', async () => {
    serve([reference(), DISCRIMINATOR])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )

    await screen.findByRole('textbox', { name: 'OpenRouter model id' })
    expect(screen.queryByText(DISCRIMINATOR_NOTICE)).not.toBeInTheDocument()
  })
})

describe('creating a discriminator from the reference form', () => {
  it('saves the stacked dialog through its own form and leaves the parent form open', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/references`]: () => ok([]),
        [`${ADMIN}/baselines`]: () => page([]),
        [`${ADMIN}/vendor-keys`]: () => vendorKeysAnswer(),
      },
      post: {
        [`${ADMIN}/references`]: () => ok(DISCRIMINATOR),
      },
    })
    const onOpenChange = vi.fn()
    renderWithClient(
      <ReferenceDialog
        open
        onOpenChange={onOpenChange}
        reference={null}
        prefill={{ modelKey: 'parent-model', vendor: 'google' }}
      />
    )
    await userEvent.click(
      await screen.findByRole('button', { name: 'Create discriminator' })
    )
    const stacked = (await screen.findAllByRole('dialog')).at(-1) as HTMLElement
    await userEvent.type(
      within(stacked).getByRole('textbox', { name: 'Model key' }),
      'gemini-3.8-flash-lite'
    )
    await userEvent.type(
      within(stacked).getByLabelText('API key'),
      'sk-or-synthetic-key'
    )
    for (const name of [
      'Input price per million tokens (USD)',
      'Output price per million tokens (USD)',
    ]) {
      const price = within(stacked).getByRole('spinbutton', { name })
      await userEvent.clear(price)
      await userEvent.type(price, '0.1')
    }
    await userEvent.click(within(stacked).getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1))
    expect(api.post).toHaveBeenCalledWith(
      `${ADMIN}/references`,
      expect.objectContaining({
        model_key: 'gemini-3.8-flash-lite',
        role: 'discriminator',
      })
    )
    await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
    expect(onOpenChange).not.toHaveBeenCalled()
    expect(screen.getByRole('textbox', { name: 'Model key' })).toHaveValue(
      'parent-model'
    )
  })
})

describe('locked fields and vendor keys', () => {
  it('explains under model key, source and vendor that they cannot change after creation', async () => {
    serve([reference(), DISCRIMINATOR])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={reference()} />
    )

    await screen.findByRole('textbox', { name: 'Model key' })

    expect(screen.getAllByText(LOCKED_HINT)).toHaveLength(3)
  })

  it('shows no locked-field hint while creating', async () => {
    serve([])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={null} />
    )

    await screen.findByRole('textbox', { name: 'Model key' })

    expect(screen.queryByText(LOCKED_HINT)).not.toBeInTheDocument()
  })

  it('creates a reference without a key when the vendor key of its source is stored', async () => {
    const api = serve([], [], ['openrouter'])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={null} />
    )
    expect(
      await screen.findByText(
        'Leave empty to use the OpenRouter key from Vendor keys'
      )
    ).toBeVisible()

    await fillNewReference()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.post).toHaveBeenCalled())
    expect(api.post.mock.calls[0][1]).not.toHaveProperty('api_key')
  })

  it('asks for a key when neither the reference nor its source has one', async () => {
    const api = serve([], [], ['openai'])
    renderWithClient(
      <ReferenceDialog open onOpenChange={vi.fn()} reference={null} />
    )

    await fillNewReference()
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(
      await screen.findByText(
        'Enter 8 to 1024 printable ASCII characters without spaces'
      )
    ).toBeVisible()
    expect(api.post).not.toHaveBeenCalled()
  })
})

describe('references table', () => {
  it('offers registration for a reference but not for a discriminator', async () => {
    serve([reference(), DISCRIMINATOR])
    renderWithClient(<ReferencesSection />)

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Actions for gemini-3.8-flash',
      })
    )
    expect(
      await screen.findByRole('menuitem', { name: 'Plan registration' })
    ).toBeVisible()
    await userEvent.keyboard('{Escape}')
    await userEvent.click(
      screen.getByRole('button', { name: 'Actions for gemini-3.8-flash-lite' })
    )

    expect(
      await screen.findByRole('menuitem', { name: 'Delete reference' })
    ).toBeVisible()
    expect(
      screen.queryByRole('menuitem', { name: 'Plan registration' })
    ).not.toBeInTheDocument()
  })

  it('names where each key comes from', async () => {
    serve([
      reference({ key_source: 'vendor' }),
      reference({ ...DISCRIMINATOR, key_source: 'none' }),
    ])
    renderWithClient(<ReferencesSection />)

    const row = (await screen.findByText('gemini-3.8-flash')).closest('tr')
    expect(
      within(row as HTMLElement).getByText('From vendor keys')
    ).toBeVisible()
    const other = screen.getByText('gemini-3.8-flash-lite').closest('tr')
    expect(within(other as HTMLElement).getByText('No key')).toBeVisible()
  })
})
