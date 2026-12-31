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
import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'

import { ScrollArea } from '../scroll-area'

it('limits the scrolling part to the max height of the area, so long content scrolls instead of running over what follows', () => {
  render(
    <ScrollArea className='max-h-40'>
      <p>Long list</p>
    </ScrollArea>
  )

  // A percentage height does not resolve against a parent that only has a max
  // height, so without this the viewport is as tall as its content.
  expect(
    screen.getByText('Long list').closest('[data-slot=scroll-area-viewport]')
  ).toHaveClass('max-h-[inherit]')
})
