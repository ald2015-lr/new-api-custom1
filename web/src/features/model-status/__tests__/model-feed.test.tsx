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
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ModelFeed } from '../components/model-feed'
import type { PublicModelSummary } from '../types'
import { manySummaries } from './fixtures'

// jsdom has no layout. The virtualizer reads the scroll element's size and
// each row's height through offsetHeight, and the feed reads its width
// through getBoundingClientRect: this scoped mock gives them fixed values.
const VIEWPORT_HEIGHT = 680
const ROW_HEIGHT = 170
let contentWidth = 1400
let restoreLayout: () => void = () => undefined

beforeEach(() => {
  const offsetHeight = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'offsetHeight'
  )
  const offsetWidth = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'offsetWidth'
  )
  const rect = HTMLElement.prototype.getBoundingClientRect
  Object.defineProperty(HTMLElement.prototype, 'offsetHeight', {
    configurable: true,
    get(this: HTMLElement) {
      if (this.dataset.testid === 'scroller') return VIEWPORT_HEIGHT
      if (this.dataset.index !== undefined) return ROW_HEIGHT
      return 0
    },
  })
  Object.defineProperty(HTMLElement.prototype, 'offsetWidth', {
    configurable: true,
    get: () => contentWidth,
  })
  HTMLElement.prototype.getBoundingClientRect = () =>
    new DOMRect(0, 0, contentWidth, ROW_HEIGHT)
  restoreLayout = () => {
    if (offsetHeight) {
      Object.defineProperty(HTMLElement.prototype, 'offsetHeight', offsetHeight)
    }
    if (offsetWidth) {
      Object.defineProperty(HTMLElement.prototype, 'offsetWidth', offsetWidth)
    }
    HTMLElement.prototype.getBoundingClientRect = rect
  }
})

afterEach(() => {
  restoreLayout()
  contentWidth = 1400
})

function Harness(props: { items: PublicModelSummary[]; withSearch?: boolean }) {
  const [scroller, setScroller] = useState<HTMLDivElement | null>(null)
  const [search, setSearch] = useState<HTMLInputElement | null>(null)
  return (
    <div
      ref={setScroller}
      data-testid='scroller'
      style={{ overflowY: 'auto', height: VIEWPORT_HEIGHT }}
    >
      <div>
        {props.withSearch && (
          <input ref={setSearch} aria-label='Search models' />
        )}
        <ModelFeed
          items={props.items}
          scrollElement={scroller}
          barHeight={0}
          busy={false}
          onOpenRecord={vi.fn()}
          onOpenDetails={vi.fn()}
          searchInput={search}
        />
        <button type='button'>After the feed</button>
      </div>
    </div>
  )
}

function articles() {
  return screen.queryAllByRole('article')
}

describe('windowed rendering', () => {
  it('2000 names render no more than the visible rows plus the overscan', async () => {
    render(<Harness items={manySummaries(2000)} />)
    await screen.findByRole('article', { name: 'model-0000' })

    const visibleRows = Math.ceil(VIEWPORT_HEIGHT / ROW_HEIGHT)
    expect(articles().length).toBeLessThanOrEqual((visibleRows + 4) * 3)
    expect(articles().length).toBeGreaterThan(0)
  })

  it('scrolling to the end renders the last name', async () => {
    render(<Harness items={manySummaries(2000)} />)
    await screen.findByRole('article', { name: 'model-0000' })
    const scroller = screen.getByTestId('scroller')

    await act(async () => {
      scroller.scrollTop = Math.ceil(2000 / 3) * ROW_HEIGHT
      fireEvent.scroll(scroller)
    })

    expect(
      await screen.findByRole('article', { name: 'model-1999' })
    ).toBeInTheDocument()
    expect(screen.queryByRole('article', { name: 'model-0000' })).toBeNull()
  })

  it('200 names render every card without windowing', async () => {
    render(<Harness items={manySummaries(200)} />)

    expect(await screen.findAllByRole('article')).toHaveLength(200)
  })

  it.each([
    [390, 1],
    [900, 2],
    [1400, 3],
  ])(
    'a feed %ipx wide lays the cards out in %i columns',
    async (width, columns) => {
      contentWidth = width
      render(<Harness items={manySummaries(20)} />)
      const feed = await screen.findByRole('feed')

      expect(feed.style.gridTemplateColumns).toBe(
        `repeat(${columns}, minmax(0, 1fr))`
      )
    }
  )

  it('a windowed feed puts as many cards in a row as it has columns', async () => {
    contentWidth = 900
    render(<Harness items={manySummaries(2000)} />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    const row = first.parentElement as HTMLElement

    expect(within(row).getAllByRole('article')).toHaveLength(2)
  })
})

describe('feed semantics', () => {
  it('is a feed whose articles carry their position and the filtered total', async () => {
    render(<Harness items={manySummaries(30)} />)
    const feed = await screen.findByRole('feed', { name: 'Models' })

    const second = within(feed).getByRole('article', { name: 'model-0001' })
    expect(second).toHaveAttribute('aria-posinset', '2')
    expect(second).toHaveAttribute('aria-setsize', '30')
  })
})

describe('keyboard', () => {
  it('PageDown moves focus to the next card', async () => {
    render(<Harness items={manySummaries(30)} />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    fireEvent.keyDown(first, { key: 'PageDown' })

    expect(screen.getByRole('article', { name: 'model-0001' })).toHaveFocus()
  })

  it('PageUp moves focus to the previous card', async () => {
    render(<Harness items={manySummaries(30)} />)
    const second = await screen.findByRole('article', { name: 'model-0001' })
    second.focus()

    fireEvent.keyDown(second, { key: 'PageUp' })

    expect(screen.getByRole('article', { name: 'model-0000' })).toHaveFocus()
  })

  it('PageDown walks a windowed feed to card 200 of 2000', async () => {
    render(<Harness items={manySummaries(2000)} />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    for (let step = 0; step < 199; step += 1) {
      const active = document.activeElement as HTMLElement
      await act(async () => {
        fireEvent.keyDown(active, { key: 'PageDown' })
      })
    }

    expect(document.activeElement).toHaveAttribute('data-name', 'model-0199')
  })

  it('the focused card stays rendered after scrolling away from it', async () => {
    render(<Harness items={manySummaries(2000)} />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()
    const scroller = screen.getByTestId('scroller')

    await act(async () => {
      scroller.scrollTop = 300 * ROW_HEIGHT
      fireEvent.scroll(scroller)
    })

    await screen.findByRole('article', { name: 'model-0900' })
    expect(screen.getByRole('article', { name: 'model-0000' })).toHaveFocus()
  })

  it('Ctrl+End moves focus to the first control after the feed', async () => {
    render(<Harness items={manySummaries(30)} />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    fireEvent.keyDown(first, { key: 'End', ctrlKey: true })

    expect(screen.getByRole('button', { name: 'After the feed' })).toHaveFocus()
  })

  it('Ctrl+Home moves focus to the search box', async () => {
    render(<Harness items={manySummaries(30)} withSearch />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    fireEvent.keyDown(first, { key: 'Home', ctrlKey: true })

    expect(screen.getByRole('textbox', { name: 'Search models' })).toHaveFocus()
  })

  it('Ctrl+F in a windowed feed focuses the search box', async () => {
    render(<Harness items={manySummaries(2000)} withSearch />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    const event = fireEvent.keyDown(first, { key: 'f', ctrlKey: true })

    expect(event).toBe(false)
    expect(screen.getByRole('textbox', { name: 'Search models' })).toHaveFocus()
  })

  it('Ctrl+F in a plain feed is left to the browser', async () => {
    render(<Harness items={manySummaries(30)} withSearch />)
    const first = await screen.findByRole('article', { name: 'model-0000' })
    first.focus()

    const event = fireEvent.keyDown(first, { key: 'f', ctrlKey: true })

    expect(event).toBe(true)
    expect(first).toHaveFocus()
  })
})
