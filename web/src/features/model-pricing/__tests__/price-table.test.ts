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

describe('titles', () => {
  it.each([
    ['Model\tInput\tOutput\tCached input\tCache write'],
    ['Model\tInput (USD/1M)\t$/1M output tokens'],
    ['模型\t输入价格（美元/百万token）\t输出价格\t缓存命中\t缓存创建'],
    ['通义千问\t提示\t补全'],
    ['Modèle;Entrée;Sortie;Lecture du cache;Écriture du cache'],
    ['A\tB\tC'],
  ])('reads a table whose titles agree with it: %s', (titles) => {
    const table = parse(`${titles}\na\t1\t2`)
    expect(table.refusal).toBeUndefined()
    expect(table.headerLine).toBe(1)
    expect(table.rows).toHaveLength(1)
  })

  const ORDER =
    'The column "{{title}}" is not expected there. The columns must stand in this order: model, input, output, cache read, cache write.'
  const UNIT =
    'The title "{{title}}" names {{sign}}, but the chosen unit is {{unit}}.'
  it.each<[string, string, string, Record<string, string>]>([
    [
      'cached input before output',
      'Model\tInput\tCached input\tOutput',
      ORDER,
      { title: 'Cached input' },
    ],
    ['output before input', '模型\t输出\t输入', ORDER, { title: '输出' }],
    [
      'input split by cache hit',
      '模型\t输入（缓存命中）\t输入（缓存未命中）\t输出',
      ORDER,
      { title: '输入（缓存命中）' },
    ],
    [
      'a column this table does not have',
      'Model\tInput\tOutput\tDiscount',
      ORDER,
      { title: 'Discount' },
    ],
    [
      'a unit before the name of the column',
      'Model\t$/1M output\t$/1M input',
      ORDER,
      { title: '$/1M output' },
    ],
    [
      'the code of another currency',
      'Model\tInput (CNY)\tOutput (CNY)',
      UNIT,
      { title: 'Input (CNY)', sign: 'CNY', unit: 'USD' },
    ],
    [
      'another currency in a line above',
      '价格（元/百万tokens）\n模型\t输入\t输出',
      UNIT,
      { title: '价格（元/百万tokens）', sign: '元', unit: 'USD' },
    ],
    [
      'prices per thousand tokens',
      'Model\tInput / 1K tokens\tOutput / 1K tokens',
      'The title "{{title}}" names prices per 1K tokens. Prices are read per 1M tokens.',
      { title: 'Input / 1K tokens' },
    ],
  ])('refuses the whole table for %s', (_case, titles, reason, values) => {
    const table = parse(`${titles}\na\t1.25\t0.125\t10`)
    expect(table.refusal).toEqual(expect.objectContaining({ reason, values }))
    expect(table.rows).toEqual([])
  })

  it('accepts the site currency in the titles and refuses USD there', () => {
    expect(
      parse('模型\t输入（元）\t输出（元）\na\t1\t2', CNY).rows
    ).toHaveLength(1)
    expect(
      parse('模型\t输入（美元）\t输出\na\t1\t2', CNY).refusal?.values
    ).toEqual({ title: '输入（美元）', sign: '美元', unit: 'CNY' })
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
      'one price with a decimal comma',
      'a,0,13',
      'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    ],
    [
      'one price with a zero behind the comma',
      'a,2,05',
      'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    ],
    [
      'one price with a thousands separator',
      'a,1,250.00',
      'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    ],
    [
      'columns separated by spaces',
      'a 3 15',
      'The columns are not separated. Put a comma, a semicolon or a tab between them.',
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

  it('reads two whole numbers as input and output, unless another line has decimal commas', () => {
    expect(parse('a,3,15\nb,0,0').rows.map((row) => row.prices)).toEqual([
      { input: 3, output: 15 },
      { input: 0, output: 0 },
    ])
    const table = parse('a,3,15\nb,0,13\nc,1.25,10')
    expect(table.rows.map((row) => row.name)).toEqual(['c'])
    expect(table.problems.map((problem) => problem.name)).toEqual(['a', 'b'])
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
