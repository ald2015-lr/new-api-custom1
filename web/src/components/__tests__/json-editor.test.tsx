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
import { useState } from 'react'
import { toast } from 'sonner'
import { afterEach, expect, it, vi } from 'vitest'

import { JsonEditor } from '../json-editor'

function Fixture(props: { initial: string }) {
  const [value, setValue] = useState(props.initial)
  return (
    <>
      <JsonEditor value={value} onChange={setValue} />
      <output>{value}</output>
    </>
  )
}

const jsonField = () => screen.getByRole('textbox', { name: 'JSON' })
const switchTo = (mode: string) =>
  fireEvent.click(screen.getByRole('button', { name: mode }))

afterEach(() => {
  vi.restoreAllMocks()
})

it.each(['{"400": "500",}', '["400", "500"]'])(
  'keeps the saved text %s when JSON mode opens',
  (saved) => {
    render(<Fixture initial={saved} />)

    switchTo('JSON Mode')

    expect(jsonField()).toHaveValue(saved)
    expect(screen.getByRole('status')).toHaveTextContent(saved)
  }
)

it.each(['{"400": "500"', '["400"]'])(
  'stays in JSON mode with an error while the text is %s',
  (typed) => {
    const error = vi.spyOn(toast, 'error')
    render(<Fixture initial='{"400": "500"}' />)
    switchTo('JSON Mode')
    fireEvent.input(jsonField(), { target: { value: typed } })

    switchTo('Visual Mode')

    expect(error).toHaveBeenCalledExactlyOnceWith('Enter a JSON object')
    expect(jsonField()).toHaveValue(typed)
    expect(screen.getByRole('status')).toHaveTextContent(typed)
  }
)

it('shows edits of one mode in the other', () => {
  render(<Fixture initial='{"400": "500"}' />)
  fireEvent.change(screen.getByDisplayValue('500'), {
    target: { value: '503' },
  })
  switchTo('JSON Mode')
  expect(JSON.parse((jsonField() as HTMLTextAreaElement).value)).toEqual({
    '400': '503',
  })

  fireEvent.input(jsonField(), { target: { value: '{"429": "503"}' } })
  switchTo('Visual Mode')
  expect(screen.getByDisplayValue('429')).toBeVisible()

  switchTo('JSON Mode')
  fireEvent.input(jsonField(), { target: { value: '' } })
  switchTo('Visual Mode')
  expect(screen.queryByDisplayValue('429')).not.toBeInTheDocument()
})
