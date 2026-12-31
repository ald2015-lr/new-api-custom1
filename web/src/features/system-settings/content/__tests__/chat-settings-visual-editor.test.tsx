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
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, test } from 'vitest'

import { ChatSettingsVisualEditor } from '../chat-settings-visual-editor'

// Two presets share a name; users open a preset by its number in this list.
const PRESETS = [
  { Alpha: 'https://alpha.example' },
  { Beta: 'https://beta-1.example' },
  { Beta: 'https://beta-2.example' },
  { Gamma: 'https://gamma.example' },
]

function renderEditor() {
  let saved = JSON.stringify(PRESETS)
  function Editor() {
    const [value, setValue] = useState(saved)
    return (
      <ChatSettingsVisualEditor
        value={value}
        onChange={(next) => {
          saved = next
          setValue(next)
        }}
      />
    )
  }
  render(<Editor />)
  return () => JSON.parse(saved) as unknown
}

function rowOf(url: string) {
  return within(screen.getByText(url).closest('tr') as HTMLElement)
}

test('an edited chat preset keeps its number, and one of the same name stays', async () => {
  const saved = renderEditor()
  const user = userEvent.setup()

  await user.click(
    rowOf('https://beta-1.example').getByRole('button', { name: 'Edit' })
  )
  const dialog = within(await screen.findByRole('dialog'))
  const name = dialog.getByRole('textbox', { name: 'Chat Client Name' })
  await user.clear(name)
  await user.type(name, 'Delta')
  await user.click(dialog.getByRole('button', { name: 'Update' }))

  await screen.findByText('Delta')
  expect(saved()).toEqual([
    PRESETS[0],
    { Delta: 'https://beta-1.example' },
    PRESETS[2],
    PRESETS[3],
  ])
})

test('deleting a chat preset keeps the other one of the same name', async () => {
  const saved = renderEditor()
  const user = userEvent.setup()

  await user.click(
    rowOf('https://beta-2.example').getByRole('button', { name: 'Open menu' })
  )
  await user.click(await screen.findByRole('menuitem', { name: /Delete/ }))

  expect(saved()).toEqual([PRESETS[0], PRESETS[1], PRESETS[3]])
})
