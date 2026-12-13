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
import { useEffect, type KeyboardEvent } from 'react'

import { FIND_REDIRECT_WINDOW_MS } from '../constants'

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

/** Every focusable element of the document outside `feed`, in order. */
function focusablesAround(feed: HTMLElement): {
  before: HTMLElement[]
  after: HTMLElement[]
} {
  const before: HTMLElement[] = []
  const after: HTMLElement[] = []
  for (const element of document.querySelectorAll<HTMLElement>(FOCUSABLE)) {
    if (feed.contains(element)) continue
    const position = feed.compareDocumentPosition(element)
    if (position & Node.DOCUMENT_POSITION_FOLLOWING) after.push(element)
    else if (position & Node.DOCUMENT_POSITION_PRECEDING) before.push(element)
  }
  return { before, after }
}

function isTextEntry(element: Element | null): boolean {
  if (!element) return false
  if (element instanceof HTMLElement && element.isContentEditable) return true
  return (
    element instanceof HTMLInputElement ||
    element instanceof HTMLTextAreaElement ||
    element instanceof HTMLSelectElement
  )
}

type FeedKeyboardOptions = {
  feed: HTMLElement | null
  /** Number of cards in the feed. */
  count: number
  /** Focuses the card at a 0-based index, rendering it first if needed. */
  focusCard: (index: number) => void
  /** The page's search box, when it shows. */
  searchInput: HTMLInputElement | null
  /** The feed renders a window of its cards. */
  windowed: boolean
}

/**
 * Keyboard model of the card feed (the ARIA feed pattern): PageDown and
 * PageUp move between cards, Ctrl+Home leaves to the search box (or the
 * control before the feed), Ctrl+End to the first control after it. In a
 * windowed feed the browser's find only sees cards near the screen, so a
 * first Ctrl/Cmd+F goes to the search box; a second one within two seconds
 * is left to the browser.
 */
export function useFeedKeyboard(
  options: FeedKeyboardOptions
): (event: KeyboardEvent<HTMLElement>) => void {
  const { searchInput, windowed } = options

  useEffect(() => {
    if (!windowed || !searchInput) return
    let lastRedirect = Number.NEGATIVE_INFINITY
    const onKeyDown = (event: globalThis.KeyboardEvent) => {
      if (!(event.ctrlKey || event.metaKey) || event.altKey) return
      if (event.key.toLowerCase() !== 'f') return
      if (isTextEntry(document.activeElement)) return
      if (document.querySelector('[role="dialog"]')) return
      const now = Date.now()
      if (now - lastRedirect < FIND_REDIRECT_WINDOW_MS) return
      lastRedirect = now
      event.preventDefault()
      searchInput.focus()
      searchInput.select()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [searchInput, windowed])

  return (event) => {
    const feed = options.feed
    if (!feed) return
    const card = (event.target as HTMLElement).closest('article')
    if (event.ctrlKey && event.key === 'Home') {
      event.preventDefault()
      if (searchInput) {
        searchInput.focus()
        return
      }
      focusablesAround(feed).before.at(-1)?.focus()
      return
    }
    if (event.ctrlKey && event.key === 'End') {
      event.preventDefault()
      focusablesAround(feed).after[0]?.focus()
      return
    }
    if (!card || card !== event.target) return
    const index = Number(card.getAttribute('aria-posinset')) - 1
    if (event.key === 'PageDown' && index + 1 < options.count) {
      event.preventDefault()
      options.focusCard(index + 1)
    } else if (event.key === 'PageUp' && index > 0) {
      event.preventDefault()
      options.focusCard(index - 1)
    }
  }
}
