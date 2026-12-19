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
import { describe, expect, test } from 'vitest'

import { getPreviewText } from '../text'

const URL = '/api/notice/image/3f5c.png'

describe('getPreviewText', () => {
  test.each([
    ['a linked image', `Update\n[![chart](${URL})](${URL})\ndone`],
    ['a bare Markdown image', `Update\n![chart](${URL})\ndone`],
    ['an img tag', `Update\n<img src="${URL}" alt="chart">\ndone`],
  ])('replaces %s with the placeholder', (_name, content) => {
    expect(getPreviewText(content, 60, '[Image]')).toBe('Update\n[Image]\ndone')
  })

  test('drops images when no placeholder is given', () => {
    expect(getPreviewText(`**New** [![a](${URL})](${URL}) <img src="x">`)).toBe(
      'New'
    )
  })

  test('keeps underscores and asterisks of the placeholder itself', () => {
    expect(getPreviewText(`![a](${URL}) _note_`, 60, '*img_*')).toBe(
      '*img_* note'
    )
  })

  test('truncates the text after images are replaced', () => {
    expect(
      getPreviewText(`[![a](${URL})](${URL}) ${'x'.repeat(20)}`, 10, '[Image]')
    ).toBe('[Image] xx...')
  })
})
