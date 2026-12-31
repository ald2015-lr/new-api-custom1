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

import { ReferenceDeleteDialog } from '../components/reference-delete-dialog'
import type { Reference } from '../types'
import {
  ADMIN,
  mockApi,
  ok,
  reference,
  refused,
  renderWithClient,
} from './fixtures'

const IN_USE =
  'Reference {{id}} cannot be deleted: baseline #{{baseline}} is built from it'

function renderDialog(target: Reference = reference()) {
  const onOpenChange = vi.fn()
  renderWithClient(
    <ReferenceDeleteDialog reference={target} onOpenChange={onOpenChange} />
  )
  return onOpenChange
}

async function confirmDelete() {
  const dialog = await screen.findByRole('alertdialog', {
    name: 'Delete reference',
  })
  await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
  return dialog
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('deleting a reference', () => {
  it('closes after the server deletes it', async () => {
    mockApi({
      post: { [`${ADMIN}/references/5/delete`]: () => ok({ id: 5 }) },
    })
    const onOpenChange = renderDialog()

    await confirmDelete()

    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })

  it('keeps a refusal in the dialog with the reason and offers to disable instead', async () => {
    const api = mockApi({
      post: {
        [`${ADMIN}/references/5/delete`]: () =>
          refused(IN_USE, { id: 5, baseline: 41 }),
      },
      put: {
        [`${ADMIN}/references/5`]: () => ok(reference({ enabled: false })),
      },
    })
    const onOpenChange = renderDialog()

    const dialog = await confirmDelete()

    expect(
      await within(dialog).findByText(
        'Reference 5 cannot be deleted: baseline #41 is built from it'
      )
    ).toBeVisible()
    expect(onOpenChange).not.toHaveBeenCalled()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Disable instead' })
    )
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/references/5`, {
        enabled: false,
      })
    )
  })

  it('does not offer to disable a reference that is already disabled', async () => {
    mockApi({
      post: {
        [`${ADMIN}/references/5/delete`]: () =>
          refused(IN_USE, { id: 5, baseline: 41 }),
      },
    })
    renderDialog(reference({ enabled: false }))

    const dialog = await confirmDelete()

    await within(dialog).findByText(
      'Reference 5 cannot be deleted: baseline #41 is built from it'
    )
    expect(
      within(dialog).queryByRole('button', { name: 'Disable instead' })
    ).not.toBeInTheDocument()
  })
})
