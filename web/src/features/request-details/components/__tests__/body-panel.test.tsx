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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { JsonValue } from '../../types'
import { BodyPanel } from '../body-panel'

const copied = vi.hoisted(() => vi.fn())
vi.mock('@/lib/copy-to-clipboard', () => ({
  copyToClipboard: async (text: string) => {
    copied(text)
    return true
  },
}))

type PanelProps = Partial<Parameters<typeof BodyPanel>[0]>

function renderPanel(body: JsonValue, props: PanelProps = {}) {
  const text = typeof body === 'string' ? body : JSON.stringify(body)
  render(
    <BodyPanel
      title='Request'
      text={text}
      truncated={false}
      size={text.length}
      {...props}
    />
  )
  const content = screen.getByRole('region', { name: 'Content: Request' })
  const user = userEvent.setup()
  return {
    user,
    content,
    view: within(content),
    filter: async (value: string) => {
      const field = screen.getByRole('searchbox', { name: 'Filter: Request' })
      await user.clear(field)
      if (value) await user.type(field, value)
    },
    copy: async () => {
      await user.click(screen.getByRole('button', { name: 'Copy: Request' }))
      return copied.mock.lastCall?.[0] as string
    },
  }
}

const messages = (count: number) => ({
  model: 'model-a',
  messages: Array.from({ length: count }, (_, index) => ({
    role: 'user',
    content: `message ${index + 1}`,
  })),
})

afterEach(cleanup)

describe('a body made to break the page', () => {
  it('opens only as many levels as the page can hold', () => {
    const nest = (depth: number): JsonValue =>
      depth === 0 ? 1 : Array.from({ length: 20 }, () => nest(depth - 1))

    const { content, view } = renderPanel(nest(4))

    expect(content.querySelectorAll('*').length).toBeLessThan(60_000)
    expect(view.getAllByRole('button').length).toBeGreaterThan(20)
  })

  it('shows the events of a stream that is nested too deeply to merge', () => {
    const depth = 20_000
    const input = `{"a":${'['.repeat(depth)}${']'.repeat(depth)}}`
    const events = [
      {
        type: 'message_start',
        message: { id: 'm', type: 'message', role: 'assistant', content: [] },
      },
      {
        type: 'content_block_start',
        index: 0,
        content_block: { type: 'tool_use', id: 't', name: 'f', input: {} },
      },
      {
        type: 'content_block_delta',
        index: 0,
        delta: { type: 'input_json_delta', partial_json: input },
      },
      { type: 'content_block_stop', index: 0 },
    ]
    const text = events
      .map(
        (event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`
      )
      .join('')

    const { content } = renderPanel(text, { isStream: true })

    expect(content).toHaveTextContent('message_start')
  })
})

describe('the JSON of a body', () => {
  it('is indented text with the line breaks of its strings', () => {
    const { content } = renderPanel({
      content: 'first\n  second "quoted"',
      count: 3,
      stream: true,
      stop: null,
      tools: [],
    })
    expect(content).toHaveTextContent(
      '{"content":"first\n  second "quoted"","count":3,"stream":true,"stop":null,"tools":[]}',
      { normalizeWhitespace: false }
    )
  })

  it('folds and unfolds an object with the keyboard, and says how much is in it', async () => {
    const { user, view, content } = renderPanel({ options: { a: 1, b: 2 } })
    const toggle = view.getByRole('button', { name: 'options' })
    expect(toggle).toHaveAttribute('aria-expanded', 'true')

    toggle.focus()
    await user.keyboard('{Enter}')

    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(content).toHaveTextContent('"options":{ … 2 item(s) }')
    expect(content).not.toHaveTextContent('"a"')

    await user.keyboard('{Enter}')
    expect(content).toHaveTextContent('"a":1')
  })

  it('is one stop for the Tab key, and the arrow keys lead from button to button', async () => {
    const { user, view, content } = renderPanel(messages(60))
    render(<button type='button'>after</button>)
    content.focus()
    await user.tab()
    expect(view.getByRole('button', { name: 'JSON' })).toHaveFocus()

    await user.keyboard('{ArrowDown}{ArrowDown}')
    expect(view.getByRole('button', { name: '0' })).toHaveFocus()
    await user.keyboard('{Enter}{ArrowUp}{Enter}')
    expect(content).toHaveTextContent('"messages":[ … 60 item(s) ]')

    await user.keyboard('{Enter}')
    await user.tab()
    expect(screen.getByRole('button', { name: 'after' })).toHaveFocus()
  })

  it('of 200 messages shows the first ones and more on request', async () => {
    const { user, view, content } = renderPanel(messages(200))
    expect(content).toHaveTextContent('"message 50"')
    expect(content).not.toHaveTextContent('"message 51"')

    await user.click(view.getByRole('button', { name: 'Show more (150 left)' }))

    expect(content).toHaveTextContent('"message 200"')
    expect(view.queryByRole('button', { name: /^Show more/ })).toBeNull()
  })

  it('shows a very long string in portions', async () => {
    const { user, view, content } = renderPanel({
      text: `${'a'.repeat(10_000)}END`,
    })
    expect(content).not.toHaveTextContent('END')

    await user.click(
      view.getByRole('button', { name: 'Show more (6,003 characters left)' })
    )

    expect(content).toHaveTextContent('END')
  })

  it('opens fewer levels of a large text, and none beyond a nesting without end', async () => {
    const nested = { a: { b: { c: { d: { e: { f: 'deep' } } } } } }
    expect(renderPanel(nested).content).toHaveTextContent('"deep"')
    cleanup()
    const large = renderPanel({ ...nested, text: 'a'.repeat(200_000) })
    expect(large.content).not.toHaveTextContent('"deep"')
    await large.filter('deep')
    expect(large.content).toHaveTextContent('"deep"')
    cleanup()

    const endless = renderPanel(
      `${'['.repeat(5000)}"needle"${']'.repeat(5000)}`
    )
    await endless.filter('needle')
    expect(endless.view.queryByText('No matches found')).toBeNull()
    expect(endless.view.getAllByRole('button').length).toBeLessThan(50)
  })
})

describe('the filter', () => {
  const body = {
    model: 'model-a',
    messages: [
      { role: 'user', content: 'Where is Porto?' },
      { role: 'assistant', content: 'In Portugal.' },
    ],
    options: { portions: { small: 1 }, seed: 7 },
  }

  it('leaves the branches whose key or value has the text, in either case, and marks it', async () => {
    const { filter, content } = renderPanel(body)
    await filter('PORT')

    expect(content).toHaveTextContent(
      '{"messages":[{"content":"Where is Porto?"},{"content":"In Portugal."}],"options":{"portions":{"small":1}}}'
    )
    const marks = [...content.querySelectorAll('mark')]
    expect(marks.map((mark) => mark.textContent)).toEqual([
      'Port',
      'Port',
      'port',
    ])
  })

  it('takes the text as it is and finds numbers too', async () => {
    const { filter, content, view } = renderPanel(body)
    await filter('.')
    expect(content).toHaveTextContent(
      '{"messages":[{"content":"In Portugal."}]}'
    )
    await filter('7')
    expect(content).toHaveTextContent('{"options":{"seed":7}}')
    await filter('nowhere')
    expect(await view.findByRole('status')).toHaveTextContent(
      'No matches found'
    )
    await filter('')
    expect(content).toHaveTextContent('"model":"model-a"')
  })

  it('finds a match far inside a long string and shows the text around it', async () => {
    const { user, filter, view, content } = renderPanel({
      text: `START${'a'.repeat(20_000)}needle${'b'.repeat(100)}`,
    })
    await filter('needle')
    expect(await view.findByText('needle')).toBeVisible()
    expect(content).not.toHaveTextContent('START')

    await user.click(
      view.getByRole('button', { name: 'Show from the beginning' })
    )
    expect(content).toHaveTextContent('START')
  })
})

describe('copying', () => {
  it('takes the complete text, whatever is shown of it', async () => {
    const text = JSON.stringify(messages(200))
    const { user, view, filter, copy } = renderPanel(text)
    await user.click(view.getByRole('button', { name: 'messages' }))
    await filter('message 7')
    expect(await copy()).toBe(text)
  })

  it('of a stream takes the merged answer, or the events when they are shown', async () => {
    const text =
      'data: {"choices":[{"index":0,"delta":{"content":"Good "}}]}\n\ndata: {"choices":[{"index":0,"delta":{"content":"day"}}]}\n\n'
    const { user, content, copy, filter } = renderPanel(text, {
      isStream: true,
    })
    expect(content).toHaveTextContent('"content":"Good day"')
    expect(JSON.parse(await copy())).toEqual({
      result: { choices: [{ index: 0, message: { content: 'Good day' } }] },
    })

    await user.click(screen.getByRole('tab', { name: 'Raw events' }))

    expect(content).toHaveTextContent('"delta":{"content":"day"}')
    expect(await copy()).toBe(text)
    await filter('good')
    expect(content.textContent).toBe(text.split('\n')[0])
  })
})

describe('a body that is no whole JSON', () => {
  it('is shown as text with a note', () => {
    const { content } = renderPanel('Bad gateway\nretry later')
    expect(content.textContent).toBe('Bad gateway\nretry later')
    expect(
      screen.getByText('This is not JSON, so it is shown as text.')
    ).toBeVisible()
  })

  it('that was cut off is shown as far as it goes, with its whole size', () => {
    const { content } = renderPanel('{"model":"model-a","mess', {
      truncated: true,
      size: 12_400_000,
    })
    expect(content.textContent).toBe('{"model":"model-a","mess')
    expect(
      screen.getByText(
        'Too long to keep all of it: this is the beginning of 12.4 MB.'
      )
    ).toBeVisible()
  })

  it('says that there is nothing when it is empty', () => {
    const { view } = renderPanel('')
    expect(view.getByText('No content')).toBeVisible()
    expect(screen.queryByText(/This is not JSON/)).toBeNull()
  })
})
