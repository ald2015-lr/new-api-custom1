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
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { SiteBanner } from '../site-banner'

const HEIGHT = '--site-banner-height'

// jsdom has no layout: the size of the strip and of its content, and the
// observer callback the browser would call when the strip's size changes.
let stripHeight: number
let contentHeight: number
let resize: () => void

beforeEach(() => {
  stripHeight = 37.5
  contentHeight = 37
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(
    () => new DOMRect(0, 48, 1440, stripHeight)
  )
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockImplementation(
    () => Math.floor(stripHeight)
  )
  vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockImplementation(
    () => contentHeight
  )
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback: () => void) {
        resize = callback
      }
      observe() {}
      disconnect() {}
    }
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

function pageHeightVariable() {
  return document.documentElement.style.getPropertyValue(HEIGHT)
}

function strip() {
  return screen.getByRole('region', { name: 'Announcement' })
}

test('the strip is a labelled region without a close button', () => {
  render(<SiteBanner text='Maintenance tonight' />)

  expect(strip()).toHaveTextContent('Maintenance tonight')
  expect(screen.queryByRole('button')).toBeNull()
})

test('markup in the text is shown as typed', () => {
  render(<SiteBanner text='<img src=x onerror=alert(1)> <b>bold</b>' />)

  expect(strip()).toHaveTextContent('<img src=x onerror=alert(1)> <b>bold</b>')
  expect(strip().querySelector('img, b')).toBeNull()
})

test('a URL in the text opens in a new tab without access to this page', () => {
  render(<SiteBanner text='See https://example.com/help for details' />)

  const link = screen.getByRole('link', { name: 'https://example.com/help' })
  expect(link).toHaveAttribute('href', 'https://example.com/help')
  expect(link).toHaveAttribute('target', '_blank')
  expect(link).toHaveAttribute('rel', 'noopener noreferrer')
})

test('line breaks are kept and a long word wraps instead of widening the page', () => {
  render(<SiteBanner text={'First\nSecond'} />)

  const text = strip().querySelector('p')
  expect(text?.textContent).toBe('First\nSecond')
  expect(text).toHaveClass('whitespace-pre-wrap', 'wrap-anywhere', 'min-w-0')
})

test('the page knows the measured height while the strip shows, and none afterwards', () => {
  const view = render(<SiteBanner text='Maintenance tonight' />)
  expect(pageHeightVariable()).toBe('37.5px')

  stripHeight = 58.5
  act(() => resize())
  expect(pageHeightVariable()).toBe('58.5px')

  view.unmount()
  expect(pageHeightVariable()).toBe('')
})

test('a text that does not fit is reached with the keyboard, one that fits adds no tab stop', async () => {
  const user = userEvent.setup()
  const view = render(<SiteBanner text='Short' />)
  await user.tab()
  expect(document.body).toHaveFocus()

  contentHeight = 400
  view.rerender(<SiteBanner text='Long' />)
  await user.tab()

  expect(strip()).toHaveFocus()
})

test('a changed long text shows from its first line', () => {
  contentHeight = 400
  const view = render(<SiteBanner text='Before' />)
  strip().scrollTop = 169

  view.rerender(<SiteBanner text='After' />)

  expect(strip().scrollTop).toBe(0)
})

test('the strip takes less room the shorter the window is, and scrolls beyond that', () => {
  render(<SiteBanner text='Maintenance tonight' />)

  expect(strip()).toHaveClass(
    'overflow-y-auto',
    'max-h-[calc(4lh+1rem)]',
    '[@media(max-height:500px)]:max-h-[calc(1lh+1rem)]'
  )
})

test('a changed text does not take the focus from the page', () => {
  const page = (text: string) => (
    <>
      <SiteBanner text={text} />
      <input aria-label='Prompt' />
    </>
  )
  const view = render(page('Before'))
  act(() => screen.getByRole('textbox').focus())

  view.rerender(page('After'))

  expect(strip()).toHaveTextContent('After')
  expect(screen.getByRole('textbox')).toHaveFocus()
})
