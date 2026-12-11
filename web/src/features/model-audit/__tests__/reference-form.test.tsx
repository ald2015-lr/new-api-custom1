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
import type { Baseline, Reference } from '../types'
import { ADMIN, mockApi, ok, reference, renderWithClient } from './fixtures'

const PROFILE_WARNING =
  'Audits keep using the registered profile until this model is registered again. LINEUP pool and filler generation use the new one.'
const DISCRIMINATOR_NOTICE =
  'Registration needs at least one discriminator: a cheaper model this one could be swapped for.'

const DISCRIMINATOR = reference({
  id: 4,
  model_key: 'gemini-3.8-flash-lite',
  role: 'discriminator',
  discriminator_ids: [],
})

function page<T>(items: T[]) {
  return ok({ page: 1, page_size: 100, total: items.length, items })
}

function serve(references: Reference[], baselines: Partial<Baseline>[] = []) {
  return mockApi({
    get: {
      [`${ADMIN}/references`]: () => ok(references),
      [`${ADMIN}/baselines`]: () => page(baselines),
      [`${ADMIN}/runs`]: () => page([]),
      [`${ADMIN}/audit-targets`]: () => ok([]),
    },
    put: { [`${ADMIN}/references/5`]: () => ok(reference()) },
  })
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

describe('references table', () => {
  it('offers registration for a reference but not for a discriminator', async () => {
    serve([reference(), DISCRIMINATOR])
    renderWithClient(<ReferencesSection />)

    const referenceRow = (await screen.findByText('gemini-3.8-flash')).closest(
      'tr'
    )
    const discriminatorRow = screen
      .getByText('gemini-3.8-flash-lite')
      .closest('tr')

    expect(
      within(referenceRow as HTMLElement).getByRole('button', {
        name: 'Plan registration',
      })
    ).toBeVisible()
    expect(
      within(discriminatorRow as HTMLElement).queryByRole('button', {
        name: 'Plan registration',
      })
    ).not.toBeInTheDocument()
  })
})
