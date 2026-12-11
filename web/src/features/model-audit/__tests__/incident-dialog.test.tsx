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
import { QueryClientProvider } from '@tanstack/react-query'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'

import { IncidentDialog } from '../components/incident-dialog'
import type { Incident } from '../types'
import { ADMIN, mockApi, ok, renderWithClient } from './fixtures'

function incident(id: number): Incident {
  return {
    id,
    model_key: '[Build]gemini-3.8-flash',
    opened_at: 1765400000,
    resolved_at: 0,
    recovered_at: 0,
    actions: [{ at: 1765400000, kind: 'opened' }],
  }
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('incident dialog', () => {
  it('starts the next incident with an empty note, so a public note never lands on the wrong incident', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/incidents/1`]: () => ok(incident(1)),
        [`${ADMIN}/incidents/2`]: () => ok(incident(2)),
      },
    })
    const { client, rerender } = renderWithClient(
      <IncidentDialog incidentId={1} onOpenChange={vi.fn()} />
    )
    expect(
      await screen.findByRole('heading', { name: 'Incident 1' })
    ).toBeVisible()
    const [actionNote] = await screen.findAllByRole('textbox', {
      name: 'Note',
    })

    await userEvent.type(actionNote, 'Disabled the channel')
    rerender(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <IncidentDialog incidentId={2} onOpenChange={vi.fn()} />
        </TooltipProvider>
      </QueryClientProvider>
    )

    await screen.findByRole('heading', { name: 'Incident 2' })
    await waitFor(() =>
      expect(api.get).toHaveBeenCalledWith(`${ADMIN}/incidents/2`, {
        params: undefined,
      })
    )
    const notes = await screen.findAllByRole('textbox', { name: 'Note' })
    for (const note of notes) {
      expect(note).toHaveValue('')
    }
  })

  it('resolves only after confirmation, and sends nothing when cancelled', async () => {
    const api = mockApi({
      get: { [`${ADMIN}/incidents/1`]: () => ok(incident(1)) },
      post: {
        [`${ADMIN}/incidents/1/resolve`]: () =>
          ok({ ...incident(1), resolved_at: 1765500000 }),
      },
    })
    renderWithClient(<IncidentDialog incidentId={1} onOpenChange={vi.fn()} />)
    const resolveButton = await screen.findByRole('button', {
      name: 'Resolve incident',
    })

    await userEvent.click(resolveButton)
    const cancelled = await screen.findByRole('alertdialog', {
      name: 'Resolve this incident?',
    })
    await userEvent.click(
      within(cancelled).getByRole('button', { name: 'Cancel' })
    )
    await waitFor(() =>
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    )
    expect(api.post).not.toHaveBeenCalled()

    await userEvent.click(resolveButton)
    const confirm = await screen.findByRole('alertdialog', {
      name: 'Resolve this incident?',
    })
    await userEvent.click(
      within(confirm).getByRole('button', { name: 'Resolve incident' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/incidents/1/resolve`, {
        note: '',
      })
    )
  })

  it('adds an action only after confirmation', async () => {
    const api = mockApi({
      get: { [`${ADMIN}/incidents/1`]: () => ok(incident(1)) },
      post: { [`${ADMIN}/incidents/1/actions`]: () => ok(incident(1)) },
    })
    renderWithClient(<IncidentDialog incidentId={1} onOpenChange={vi.fn()} />)
    const [actionNote] = await screen.findAllByRole('textbox', {
      name: 'Note',
    })

    await userEvent.type(actionNote, 'Contacted the upstream')
    await userEvent.click(screen.getByRole('button', { name: 'Add action' }))
    const confirm = await screen.findByRole('alertdialog', {
      name: 'Add this action to the incident?',
    })
    expect(api.post).not.toHaveBeenCalled()
    await userEvent.click(
      within(confirm).getByRole('button', { name: 'Add action' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/incidents/1/actions`, {
        action: 'other',
        note: 'Contacted the upstream',
      })
    )
  })
})
