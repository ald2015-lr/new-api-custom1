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
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { AdvancedCustomEditorDialog } from '../dialogs/advanced-custom-editor-dialog'

// jsdom has no animations, which the scroll area of a dialog asks for.
HTMLElement.prototype.getAnimations ??= () => []

function renderRoutes(models?: string[]) {
  const onSave = vi.fn()
  render(
    <AdvancedCustomEditorDialog
      open
      value={JSON.stringify({
        advanced_routes: [
          {
            incoming_path: '/v1/chat/completions',
            upstream_path: '/v1/chat/completions',
            converter: 'none',
            models,
          },
        ],
      })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  return onSave
}

it('keeps the commas of a model list that is typed key by key', async () => {
  const user = userEvent.setup()
  const onSave = renderRoutes()
  const models = screen.getByPlaceholderText('Leave empty for fallback')

  await user.type(models, 'gpt-4o, gpt-4o-mini,')

  expect(models).toHaveValue('gpt-4o, gpt-4o-mini,')
  // Saved while the field still has the focus and the text as typed.
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  expect(JSON.parse(onSave.mock.calls[0][0]).advanced_routes[0].models).toEqual(
    ['gpt-4o', 'gpt-4o-mini']
  )
})

it('tidies the typed model list when the field is left', async () => {
  const user = userEvent.setup()
  renderRoutes(['o3'])
  const models = screen.getByDisplayValue('o3')

  await user.type(models, ',, gpt-4o,o3 ,')
  await user.tab()

  expect(models).toHaveValue('o3, gpt-4o')
})
