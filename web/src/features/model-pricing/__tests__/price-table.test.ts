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

import { USD_PRICING_CURRENCY } from '../currency'
import { parsePriceTable } from '../price-table'

const MODELS = new Set(['a', 'b', 'c'])
const CNY = { label: 'CNY', symbol: '¥', exchangeRate: 7.3 }

const parse = (text: string, currency = USD_PRICING_CURRENCY) =>
  parsePriceTable(text, MODELS, currency)

describe('reading a price table', () => {
  it.each([
    ['tabs', 'a\t3\t15\t0.3\t3.75'],
    ['commas', 'a,3,15,0.3,3.75'],
    ['commas and spaces', 'a, 3, 15, 0.3, 3.75'],
    ['semicolons', 'a;3;15;0.3;3.75'],
    ['full-width commas', 'a，3，15，0.3，3.75'],
    ['quoted cells', '"a","3","15","0.3","3.75"'],
    ['currency signs', 'a\t$3\t$ 15\tUSD 0.3\t3.75 $'],
  ])('reads five columns separated by %s', (_case, text) => {
    expect(parse(text)).toEqual({
      rows: [
        {
          line: 1,
          name: 'a',
          prices: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
        },
      ],
      problems: [],
    })
  })

  it('keeps an explicit 0 and leaves empty cache prices out', () => {
    const table = parse('a\t0\t0\t0\t\nb\t1\t2\t\t0\nc\t1\t2\t\t')
    expect(table.rows.map((row) => row.prices)).toEqual([
      { input: 0, output: 0, cacheRead: 0 },
      { input: 1, output: 2, cacheWrite: 0 },
      { input: 1, output: 2 },
    ])
  })

  it('skips a header and empty lines and still counts lines from the top', () => {
    const table = parse('\r\nModel\tInput\tOutput\r\n\r\na\t1\t2\r\n')
    expect(table.headerLine).toBe(2)
    expect(table.rows.map((row) => row.line)).toEqual([4])
    expect(table.problems).toEqual([])
  })

  it('converts the site currency to USD', () => {
    const table = parse('a\t¥21.9\t￥73\t7.3 元', CNY)
    expect(table.rows[0].prices).toEqual({ input: 3, output: 10, cacheRead: 1 })
  })
})

describe('refusing what it would have to guess', () => {
  it.each([
    ['an unknown model', 'x\t1\t2', 'No model has this name.'],
    [
      'a missing output price',
      'a\t1',
      'The input price or the output price is missing.',
    ],
    [
      'an empty input price',
      'a\t\t2',
      'The input price or the output price is missing.',
    ],
    ['text instead of a price', 'a\t1\tfree', '"{{value}}" is not a price.'],
    ['a dash', 'a\t1\t2\t-', '"{{value}}" is not a price.'],
    ['a space inside a number', 'a\t1 000\t2', '"{{value}}" is not a price.'],
    ['a negative price', 'a\t-1\t2', 'A price cannot be negative.'],
    [
      'a negative price with a sign',
      'a\t-$1\t2',
      'A price cannot be negative.',
    ],
    [
      'a decimal comma',
      'a\t0,5\t2',
      'Write "{{value}}" with a point as the decimal sign and without thousands separators.',
    ],
    [
      'a thousands separator',
      'a;1,250.00;2',
      'Write "{{value}}" with a point as the decimal sign and without thousands separators.',
    ],
    [
      'a quoted decimal comma',
      'a,"0,5","1,5"',
      'Write "{{value}}" with a point as the decimal sign and without thousands separators.',
    ],
    [
      'commas that may be decimal commas',
      'a,0,5,1,5',
      'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    ],
    [
      'commas that may separate thousands',
      'a,1,250.00,2',
      'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    ],
    [
      'too many columns',
      'a\t1\t2\t3\t4\t5',
      'Too many columns. Expected: model, input, output, cache read, cache write.',
    ],
    [
      'the sign of another currency',
      'a\t¥1\t¥2',
      'The sign {{sign}} does not match the chosen unit {{unit}}.',
    ],
  ])('lists %s with its line', (_case, line, reason) => {
    const table = parse(`b\t1\t2\n${line}`)
    expect(table.rows.map((row) => row.name)).toEqual(['b'])
    expect(table.problems).toEqual([
      expect.objectContaining({ line: 2, reason }),
    ])
  })

  it('leaves out every line of a model that is listed twice', () => {
    const table = parse('a\t1\t2\nb\t1\t2\na\t1\t3')
    expect(table.rows.map((row) => row.name)).toEqual(['b'])
    expect(table.problems.map(({ line, reason }) => [line, reason])).toEqual([
      [1, 'This model is in the table more than once.'],
      [3, 'This model is in the table more than once.'],
    ])
  })

  it('does not take a first line with prices for a header', () => {
    const table = parse('unknown\t0,5\t2\na\t1\t2')
    expect(table.headerLine).toBeUndefined()
    expect(table.problems).toHaveLength(1)
  })

  it('never reads a price above zero as free', () => {
    const table = parse('a\t0.0000000000001\t0.000000000000001', CNY)
    expect(table.rows[0].prices.input).toBeGreaterThan(0)
    expect(table.rows[0].prices.output).toBeGreaterThan(0)
  })
})
