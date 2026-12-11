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
import { describe, expect, it } from 'vitest'

import { parsePastedNames } from '../lib/site-name-picker'

describe('parsePastedNames', () => {
  it('splits on new lines, commas, full-width commas and semicolons', () => {
    expect(parsePastedNames('a\nb,c，d;e；f\r\ng')).toEqual([
      'a',
      'b',
      'c',
      'd',
      'e',
      'f',
      'g',
    ])
  })

  it('trims each name and drops empty parts', () => {
    expect(parsePastedNames('  [按次]gemini-3.8-flash ,\n\n , gpt-5 ')).toEqual(
      ['[按次]gemini-3.8-flash', 'gpt-5']
    )
  })

  it('drops repeated names and keeps the first order', () => {
    expect(parsePastedNames('b\na\nb\na\nc')).toEqual(['b', 'a', 'c'])
  })

  it('returns no names for empty or blank input', () => {
    expect(parsePastedNames('')).toEqual([])
    expect(parsePastedNames(' \n ,， ; ')).toEqual([])
  })
})
