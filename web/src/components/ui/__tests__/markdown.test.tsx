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
import { render } from '@testing-library/react'
import { describe, expect, test } from 'vitest'

import { Markdown } from '../markdown'

test.each([
  ['inline', 'Formula: $$\\frac{1}{2}$$.'],
  ['display', '$$\n\\frac{1}{2}\n$$'],
  ['fenced', '```math\n\\frac{1}{2}\n```'],
])('preserves MathML and visual output when rendering %s math', (_, source) => {
  const view = render(<Markdown>{source}</Markdown>)
  const math = view.getByRole('math', { hidden: true })

  expect(math.querySelector('mfrac')).not.toBeNull()
  expect(math.querySelector('annotation')).toHaveTextContent('\\frac{1}{2}')
  expect(view.container.querySelector('.katex-html')).toHaveAttribute(
    'aria-hidden',
    'true'
  )
})

test('does not load math resources when trust is inherited from a polluted prototype', () => {
  const originalTrust = Object.getOwnPropertyDescriptor(
    Object.prototype,
    'trust'
  )

  try {
    Object.defineProperty(Object.prototype, 'trust', {
      configurable: true,
      value: true,
      writable: true,
    })

    const view = render(
      <Markdown>
        {'$$\\includegraphics{https://example.com/untrusted.png}$$'}
      </Markdown>
    )

    expect(view.container.querySelector('img')).toBeNull()
    expect(view.container).toHaveTextContent('\\includegraphics')
  } finally {
    if (originalTrust) {
      Object.defineProperty(Object.prototype, 'trust', originalTrust)
    } else {
      Reflect.deleteProperty(Object.prototype, 'trust')
    }
  }
})

describe('strict profile', () => {
  test('removes form controls but keeps their text', () => {
    const view = render(
      <Markdown strict>
        {
          '<form action="https://evil.example/x"><input type="password" name="p"><button>Sign in</button></form>'
        }
      </Markdown>
    )

    expect(view.container.querySelector('form, input, button')).toBeNull()
    expect(view.container).toHaveTextContent('Sign in')
  })

  test('removes inline style, id and classes outside the allow-list from an overlay', () => {
    const view = render(
      <Markdown strict>
        {
          '<div class="fixed inset-0 z-50 markdown-note" style="position:fixed" id="overlay"><a href="https://evil.example/login" class="absolute inset-0">Session expired</a></div>'
        }
      </Markdown>
    )

    const overlay = view.getByText('Session expired').parentElement
    expect(overlay).not.toHaveAttribute('style')
    expect(overlay).not.toHaveAttribute('id')
    expect(overlay).toHaveAttribute('class', 'markdown-note')
    expect(view.getByRole('link')).not.toHaveAttribute('class')
  })

  test('drops svg and MathML markup', () => {
    const view = render(
      <Markdown strict>
        {
          '<svg width="4000" height="4000"><rect width="4000" height="4000"/></svg><math><mi>x</mi></math>'
        }
      </Markdown>
    )

    expect(view.container.querySelector('svg, rect, math, mi')).toBeNull()
  })

  test('keeps a same-origin image and makes it load lazily', () => {
    const view = render(
      <Markdown strict>{'![bench](/api/notice/image/abc.png)'}</Markdown>
    )

    const image = view.getByRole('img', { name: 'bench' })
    expect(image).toHaveAttribute('src', '/api/notice/image/abc.png')
    expect(image).toHaveAttribute('loading', 'lazy')
    expect(image).toHaveAttribute('decoding', 'async')
  })

  test('drops a plain http image from another origin', () => {
    const view = render(
      <Markdown strict>{'![tracker](http://insecure.example/a.png)'}</Markdown>
    )

    expect(view.container.querySelector('img')).toBeNull()
  })

  test('opens an https link in a new tab and strips a javascript link', () => {
    const view = render(
      <Markdown strict>
        {'[docs](https://docs.example.com/a) [bad](javascript:alert(1))'}
      </Markdown>
    )

    const docs = view.getByRole('link', { name: 'docs' })
    expect(docs).toHaveAttribute('href', 'https://docs.example.com/a')
    expect(docs).toHaveAttribute('target', '_blank')
    expect(docs).toHaveAttribute('rel', 'noopener noreferrer')
    expect(view.getByText('bad')).not.toHaveAttribute('href')
  })
})

describe('default profile', () => {
  test('still keeps inline style and any class', () => {
    const view = render(
      <Markdown>
        {'<p class="fixed inset-0" style="color: red">styled</p>'}
      </Markdown>
    )

    const paragraph = view.getByText('styled')
    expect(paragraph).toHaveAttribute('class', 'fixed inset-0')
    expect(paragraph).toHaveAttribute('style', 'color: red')
  })

  test('is unaffected by an earlier strict render', () => {
    const source = '<p class="fixed inset-0" id="kept">after strict</p>'
    render(<Markdown strict>{source}</Markdown>).unmount()

    const view = render(<Markdown>{source}</Markdown>)

    const paragraph = view.getByText('after strict')
    expect(paragraph).toHaveAttribute('class', 'fixed inset-0')
    expect(paragraph).toHaveAttribute('id', 'kept')
  })
})

describe('re-rendering', () => {
  test('a re-render with the same content keeps the rendered nodes, so focus and selection inside stay', () => {
    const source =
      'Use [the docs](https://docs.example.com) and **gemini-helium**'
    const view = render(<Markdown strict>{source}</Markdown>)
    const link = view.getByRole('link', { name: 'the docs' })

    view.rerender(<Markdown strict>{source}</Markdown>)

    expect(view.getByRole('link', { name: 'the docs' })).toBe(link)
  })

  test('new content replaces the rendered nodes', () => {
    const view = render(<Markdown>{'first **text**'}</Markdown>)

    view.rerender(<Markdown>{'second **text**'}</Markdown>)

    expect(view.container).toHaveTextContent('second text')
    expect(view.container).not.toHaveTextContent('first')
  })
})
