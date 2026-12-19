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
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, expect, test, vi } from 'vitest'

import { formatDateTimeObject } from '@/lib/time'

import { NoticePopupDialog } from '../components/notice-popup-dialog'

const PUBLISHED_AT = 1797616147
const CONTENT =
  '[docs](https://docs.example.com/a)\n\n## Gemini Helium\n\nNow available.'

let visibility: DocumentVisibilityState = 'visible'

function setVisibility(state: DocumentVisibilityState) {
  visibility = state
  document.dispatchEvent(new Event('visibilitychange'))
}

/** Advance fake time and let React and Base UI settle. */
async function advance(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms))
}

async function renderDialog(
  props: { preview?: boolean; onAcknowledge?: () => void } = {}
) {
  const onAcknowledge = props.onAcknowledge ?? vi.fn()
  render(
    <NoticePopupDialog
      open
      preview={props.preview}
      content={CONTENT}
      publishedAt={PUBLISHED_AT}
      onAcknowledge={onAcknowledge}
    />
  )
  // The markdown renderer loads lazily; let it resolve without moving the
  // countdown.
  await act(() => vi.dynamicImportSettled())
  await advance(0)
  return { onAcknowledge, dialog: screen.getByRole('dialog') }
}

function pressEscape() {
  fireEvent.keyDown(document.activeElement ?? document.body, {
    key: 'Escape',
  })
}

beforeAll(async () => {
  await import('@/components/ui/markdown')
})

beforeEach(() => {
  vi.useFakeTimers()
  visibility = 'visible'
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => visibility,
  })
})

afterEach(() => {
  vi.useRealTimers()
  Reflect.deleteProperty(document, 'visibilityState')
})

test('an opened popup shows the title, the publish time and the content', async () => {
  const { dialog } = await renderDialog()

  expect(dialog).toHaveAccessibleName('System Notice')
  expect(dialog).toHaveTextContent(
    formatDateTimeObject(new Date(PUBLISHED_AT * 1000))
  )
  expect(
    screen.getByRole('heading', { name: 'Gemini Helium' })
  ).toBeInTheDocument()
})

test('the popup has no close button and its button starts disabled with five seconds left', async () => {
  await renderDialog()

  expect(screen.queryByRole('button', { name: 'Close' })).toBeNull()
  const button = screen.getByRole('button', { name: 'I understand (5s)' })
  expect(button).toBeDisabled()
})

test('Escape during the lock keeps the popup open without acknowledging it', async () => {
  const { onAcknowledge } = await renderDialog()

  pressEscape()
  await advance(0)

  expect(screen.getByRole('dialog')).toBeInTheDocument()
  expect(onAcknowledge).not.toHaveBeenCalled()
})

test('after five visible seconds the button is enabled and one click acknowledges once', async () => {
  const { onAcknowledge } = await renderDialog()

  await advance(4000)
  expect(
    screen.getByRole('button', { name: 'I understand (1s)' })
  ).toBeDisabled()
  await advance(1000)
  const button = screen.getByRole('button', { name: 'I understand' })
  expect(button).toBeEnabled()
  fireEvent.click(button)

  expect(onAcknowledge).toHaveBeenCalledTimes(1)
})

test('seconds while the page is hidden do not count toward the lock', async () => {
  await renderDialog()

  setVisibility('hidden')
  await advance(5000)
  expect(
    screen.getByRole('button', { name: 'I understand (5s)' })
  ).toBeDisabled()
  setVisibility('visible')
  await advance(5000)

  expect(screen.getByRole('button', { name: 'I understand' })).toBeEnabled()
})

test('Escape after the lock acknowledges the popup', async () => {
  const { onAcknowledge } = await renderDialog()

  await advance(5000)
  pressEscape()

  expect(onAcknowledge).toHaveBeenCalledTimes(1)
})

test('countdown ticks keep keyboard focus on a link in the content', async () => {
  await renderDialog()
  const link = screen.getByRole('link', { name: 'docs' })
  link.focus()

  await advance(2000)

  expect(
    screen.getByRole('button', { name: 'I understand (3s)' })
  ).toBeDisabled()
  expect(document.activeElement).toBe(link)
  expect(link).toBeInTheDocument()
})

test('initial focus goes to the content, not to the first link in it', async () => {
  await renderDialog()
  await advance(50)

  const link = screen.getByRole('link', { name: 'docs' })
  expect(document.activeElement).not.toBe(link)
  expect(document.activeElement).toContainElement(link)
  expect(document.activeElement).toHaveAttribute('tabindex', '-1')
})

test('in the editor preview, Escape closes the popup during the lock', async () => {
  const { onAcknowledge } = await renderDialog({ preview: true })

  pressEscape()

  expect(onAcknowledge).toHaveBeenCalledTimes(1)
  expect(
    screen.getByRole('button', { name: 'I understand (5s)' })
  ).toBeDisabled()
})
