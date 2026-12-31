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
import { expect, test } from 'vitest'

import { Response } from '../response'

test('each answer links its own footnotes when several answers have a footnote 1', () => {
  render(
    <>
      <Response>{'First[^1].\n\n[^1]: source of the first'}</Response>
      <Response>{'Second[^1].\n\n[^1]: source of the second'}</Response>
    </>
  )

  const targets = screen
    .getAllByRole('link', { name: '[1]' })
    .map((link) =>
      document.getElementById(link.getAttribute('href')?.slice(1) ?? '')
    )
  expect(targets[0]).toHaveTextContent('source of the first')
  expect(targets[1]).toHaveTextContent('source of the second')

  // And the way back leads to the reference in the same answer.
  const back = within(targets[1] as HTMLElement).getByRole('link')
  expect(
    document
      .getElementById(back.getAttribute('href')?.slice(1) ?? '')
      ?.closest('p')
  ).toHaveTextContent('Second')
})
