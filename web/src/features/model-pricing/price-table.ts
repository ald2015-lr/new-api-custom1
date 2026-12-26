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
import { roundPrice } from '@/features/system-settings/models/pricing-format'

import type { BatchTokenPrices } from './batch-pricing'
import type { PricingCurrency } from './currency'

/** A line that is left out, and why. Reasons are translation keys. */
export type PriceTableProblem = {
  line: number
  name: string
  reason: string
  values?: Record<string, string>
}

export type PriceTable = {
  /** The first line when it holds column titles. */
  headerLine?: number
  /** USD per 1M tokens. */
  rows: { line: number; name: string; prices: BatchTokenPrices }[]
  problems: PriceTableProblem[]
}

type Failure = { reason: string; values?: Record<string, string> }

const SEPARATORS = [
  /\t(?=(?:[^"]*"[^"]*")*[^"]*$)/,
  /[;；](?=(?:[^"]*"[^"]*")*[^"]*$)/,
  /[,，](?=(?:[^"]*"[^"]*")*[^"]*$)/,
]
const CURRENCY_SIGN = String.raw`US\$|USD|CNY|RMB|EUR|GBP|JPY|元|\p{Sc}`
const OWN_SIGNS: Record<string, string[]> = {
  USD: ['$', 'US$', 'USD'],
  CNY: ['¥', '￥', 'CNY', 'RMB', '元'],
}

/**
 * Reads a pasted table of model, input, output, cache read and cache write
 * prices. Nothing is guessed: a line that can be read in more than one way is
 * a problem, and a model listed twice is left out entirely.
 */
export function parsePriceTable(
  text: string,
  knownModels: ReadonlySet<string>,
  currency: PricingCurrency
): PriceTable {
  const table: PriceTable = { rows: [], problems: [] }
  const lines = text
    .split(/\r\n|\r|\n/)
    .map((source, index) => ({ line: index + 1, ...splitLine(source) }))
    .filter((entry) => entry.cells.some((cell) => cell !== ''))
  const first = lines.at(0)
  if (
    first &&
    first.cells.length > 1 &&
    !knownModels.has(first.cells[0]) &&
    !first.cells
      .slice(1)
      .some(
        (cell) =>
          /^\P{L}*\d/u.test(cell) ||
          typeof readPrice(cell, currency) === 'number'
      )
  ) {
    table.headerLine = first.line
    lines.shift()
  }
  const listed = new Map<string, number>()
  for (const { cells } of lines) {
    listed.set(cells[0], (listed.get(cells[0]) ?? 0) + 1)
  }
  for (const { line, cells, ambiguous } of lines) {
    const name = cells[0]
    let result = readPrices(cells, ambiguous, currency)
    if (!knownModels.has(name)) {
      result = { reason: 'No model has this name.' }
    } else if ((listed.get(name) ?? 0) > 1) {
      result = { reason: 'This model is in the table more than once.' }
    }
    if ('reason' in result) table.problems.push({ line, name, ...result })
    else table.rows.push({ line, name, prices: result })
  }
  return table
}

function splitLine(source: string): { cells: string[]; ambiguous: boolean } {
  const separator = SEPARATORS.find((candidate) => candidate.test(source))
  const raw = separator ? source.split(separator) : [source]
  const cells = raw.map((cell) => {
    const text = cell.trim()
    const quoted = /^"(.*)"$/s.exec(text)
    return quoted ? quoted[1].replaceAll('""', '"').trim() : text
  })
  while (cells.length > 1 && cells.at(-1) === '') cells.pop()
  return {
    cells,
    ambiguous:
      separator === SEPARATORS[2] &&
      hasDecimalComma(raw.slice(1, cells.length)),
  }
}

// "model,0,5,1,5" holds four prices, or 0.5 and 1.5 written with decimal
// commas; "model,1,250,3" may mean 1250. Two prices have only one reading,
// and a space after the comma settles it as well.
function hasDecimalComma(prices: string[]): boolean {
  if (prices.length < 3) return false
  const hasPoint = prices.some((price) => price.includes('.'))
  return prices.slice(1).some((price, index) => {
    const whole = /(?:^|\D)(\d+)$/.exec(prices[index])?.[1]
    if (whole === undefined || prices[index].includes('.')) return false
    const decimals = !hasPoint && /^\d+(?:\D|$)/.test(price)
    const thousands =
      /^[1-9]\d{0,2}$/.test(whole) && /^\d{3}(?:\D|$)/.test(price)
    return decimals || thousands
  })
}

function readPrices(
  cells: string[],
  ambiguous: boolean,
  currency: PricingCurrency
): BatchTokenPrices | Failure {
  if (ambiguous) {
    return {
      reason:
        'The commas can be read as decimal commas. Separate the columns with tabs or semicolons.',
    }
  }
  if (cells.length > 5) {
    return {
      reason:
        'Too many columns. Expected: model, input, output, cache read, cache write.',
    }
  }
  const [, input = '', output = '', cacheRead = '', cacheWrite = ''] = cells
  if (input === '' || output === '') {
    return { reason: 'The input price or the output price is missing.' }
  }
  const prices: (number | undefined)[] = []
  for (const cell of [input, output, cacheRead, cacheWrite]) {
    if (cell === '') {
      prices.push(undefined)
      continue
    }
    const price = readPrice(cell, currency)
    if (typeof price !== 'number') return price
    prices.push(price)
  }
  return {
    input: prices[0] ?? 0,
    output: prices[1] ?? 0,
    ...(prices[2] === undefined ? {} : { cacheRead: prices[2] }),
    ...(prices[3] === undefined ? {} : { cacheWrite: prices[3] }),
  }
}

function readPrice(cell: string, currency: PricingCurrency): number | Failure {
  const notANumber = {
    reason: '"{{value}}" is not a price.',
    values: { value: cell },
  }
  const custom = [currency.symbol, currency.label].map((sign) =>
    sign.replaceAll(/[\\^$.*+?()[\]{}|]/g, String.raw`\$&`)
  )
  const sign = `(${custom.join('|')}|${CURRENCY_SIGN})?`
  const match = new RegExp(
    String.raw`^([-−]?)\s*${sign}\s*([-−]?)\s*([\d.,，eE+-]*)\s*${sign}$`,
    'iu'
  ).exec(cell)
  if (!match) return notANumber
  const [, minus, before, innerMinus, amount, after] = match
  const own = new Set(
    [currency.symbol, currency.label, ...(OWN_SIGNS[currency.label] ?? [])].map(
      (entry) => entry.toUpperCase()
    )
  )
  const foreign = [before, after].find(
    (entry) => entry && !own.has(entry.toUpperCase())
  )
  if (foreign) {
    return {
      reason: 'The sign {{sign}} does not match the chosen unit {{unit}}.',
      values: { sign: foreign, unit: currency.label },
    }
  }
  if (/[,，]/.test(amount)) {
    return {
      reason:
        'Write "{{value}}" with a point as the decimal sign and without thousands separators.',
      values: { value: cell },
    }
  }
  if (!/^(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(amount)) {
    return notANumber
  }
  if (minus || innerMinus) return { reason: 'A price cannot be negative.' }
  const entered = Number(amount)
  const price = roundPrice(entered / currency.exchangeRate)
  if (!Number.isFinite(price) || (entered > 0 && price === 0)) return notANumber
  return price
}
