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
import { fireEvent, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { Turnstile } from '../turnstile'

const scripts = () =>
  document.querySelectorAll<HTMLScriptElement>('#cf-turnstile')

function openPage() {
  return render(<Turnstile siteKey='site-key' onVerify={vi.fn()} />)
}

afterEach(() => {
  delete window.turnstile
  for (const script of scripts()) script.remove()
})

it('shows the check on the page opened while the script was still loading', () => {
  openPage().unmount()
  const page = openPage()
  expect(scripts()).toHaveLength(1)

  const renderWidget = vi.fn(() => 'widget')
  window.turnstile = { render: renderWidget, remove: vi.fn() }
  fireEvent.load(scripts()[0])

  expect(renderWidget).toHaveBeenCalledExactlyOnceWith(
    page.container.firstChild,
    expect.objectContaining({ sitekey: 'site-key' })
  )
})

it('requests the script again on the next page after it failed to load', () => {
  openPage().unmount()
  const failed = scripts()[0]
  fireEvent.error(failed)

  openPage()

  // A browser does not fetch a script element a second time.
  expect(scripts()).toHaveLength(1)
  expect(scripts()[0]).not.toBe(failed)
})
