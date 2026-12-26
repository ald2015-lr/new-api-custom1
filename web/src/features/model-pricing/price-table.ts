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
  /** Why no line can be taken over: the titles contradict how they are read. */
  refusal?: { line: number; reason: string; values: Record<string, string> }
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
  USD: ['$', 'US$', 'USD', '美元', '美金'],
  CNY: ['¥', '￥', 'CNY', 'RMB', '元', '人民币'],
}
// In a title the currency stands between other words: "Input (USD/1M)".
const TITLE_CURRENCY =
  /(?<!\p{L})(?:US|HK|NT|CA|AU|SG)\$|\p{Sc}|(?<!\p{L})(?:USD|CNY|RMB|EUR|GBP|JPY)(?!\p{L})|美元|美金|人民币|日元|港元|港币|欧元|英镑|(?<![混单多])元/giu
const TITLE_PER_THOUSAND =
  /(?:\/|per|每)\s*k(?!\w)|(?<![\w.-])1\s*k(?!\w)|(?<![\d.,])1,?000(?!\s*[\d,k])|thousand|千(?!问|問)/i
// The column a title names, in the console's languages. Cache comes first:
// "cached input" is a cache price.
const TITLES: [column: number, title: RegExp][] = [
  [
    4,
    /(?=.*(?:cach|缓存|緩存|快取|キャッシュ|кэш|кеш|đệm))(?=.*(?:writ|creat|写|寫|创建|創建|建立|書|作成|écri|créa|запис|созд|ghi|tạo))/i,
  ],
  [3, /cach|缓存|緩存|快取|キャッシュ|кэш|кеш|đệm/i],
  [2, /output|completion|输出|輸出|补全|補全|出力|sortie|вывод|выход|đầu ra/i],
  [1, /input|prompt|输入|輸入|提示|入力|entrée|ввод|вход|đầu vào/i],
]

/**
 * Reads a pasted table of model, input, output, cache read and cache write
 * prices. Nothing is guessed: a line that can be read in more than one way is
 * a problem, a model listed twice is left out entirely, and a table whose
 * titles name other columns or another unit is refused.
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
  for (const { line, cells } of lines) {
    if (knownModels.has(cells[0]) || !holdsTitles(cells, currency)) continue
    const refusal = contradiction(cells, currency)
    if (refusal) return { ...table, refusal: { line, ...refusal } }
  }
  const first = lines.at(0)
  if (
    first &&
    first.cells.length > 1 &&
    !knownModels.has(first.cells[0]) &&
    holdsTitles(first.cells, currency)
  ) {
    table.headerLine = first.line
    lines.shift()
  }
  const listed = new Map<string, number>()
  for (const { cells } of lines) {
    listed.set(cells[0], (listed.get(cells[0]) ?? 0) + 1)
  }
  const usesDecimalCommas = lines.some((entry) => entry.commas === 'decimal')
  for (const { line, cells, commas } of lines) {
    const name = cells[0]
    const ambiguous = usesDecimalCommas && commas !== undefined
    let result = readPrices(cells, ambiguous, currency)
    if (!knownModels.has(name)) {
      const unseparated =
        cells.length === 1 &&
        name.split(/[\s|]+/).some((word) => knownModels.has(word))
      result = {
        reason: unseparated
          ? 'The columns are not separated. Put a comma, a semicolon or a tab between them.'
          : 'No model has this name.',
      }
    } else if ((listed.get(name) ?? 0) > 1) {
      result = { reason: 'This model is in the table more than once.' }
    }
    if ('reason' in result) table.problems.push({ line, name, ...result })
    else table.rows.push({ line, name, prices: result })
  }
  return table
}

// A line of words, such as column titles, rather than of prices.
function holdsTitles(cells: string[], currency: PricingCurrency): boolean {
  const rest = cells.slice(1)
  return (
    rest.some((cell) => titleColumn(cell) !== undefined) ||
    !rest.some(
      (cell) =>
        startsWithAmount(cell) || typeof readPrice(cell, currency) === 'number'
    )
  )
}

function titleColumn(cell: string): number | undefined {
  if (startsWithAmount(cell)) return undefined
  return TITLES.find(([, title]) => title.test(cell))?.[0]
}

// "$3 (input)" starts with an amount, "$/1M input" with a unit.
function startsWithAmount(cell: string): boolean {
  return (
    /^\P{L}*\d/u.test(cell) &&
    !/^[^\p{L}\d]*(?:1\s*(?:[mk]|million|thousand)(?!\p{L})|100\s*万)/iu.test(
      cell
    )
  )
}

/** What titles say against reading the table in the fixed order and unit. */
function contradiction(
  cells: string[],
  currency: PricingCurrency
): { reason: string; values: Record<string, string> } | null {
  const named = cells.map((cell, index) =>
    index === 0 ? undefined : titleColumn(cell)
  )
  const misplaced = named.some((column) => column !== undefined)
    ? cells.find(
        (cell, index) => index > 0 && cell !== '' && named[index] !== index
      )
    : undefined
  if (misplaced !== undefined) {
    return {
      reason:
        'The column "{{title}}" is not expected there. The columns must stand in this order: model, input, output, cache read, cache write.',
      values: { title: misplaced },
    }
  }
  const own = ownSigns(currency)
  for (const cell of cells) {
    const foreign = cell
      .match(TITLE_CURRENCY)
      ?.find((sign) => !own.has(sign.toUpperCase()))
    if (foreign) {
      return {
        reason:
          'The title "{{title}}" names {{sign}}, but the chosen unit is {{unit}}.',
        values: { title: cell, sign: foreign, unit: currency.label },
      }
    }
    if (TITLE_PER_THOUSAND.test(cell)) {
      return {
        reason:
          'The title "{{title}}" names prices per 1K tokens. Prices are read per 1M tokens.',
        values: { title: cell },
      }
    }
  }
  return null
}

function ownSigns(currency: PricingCurrency): Set<string> {
  return new Set(
    [currency.symbol, currency.label, ...(OWN_SIGNS[currency.label] ?? [])].map(
      (sign) => sign.toUpperCase()
    )
  )
}

type Line = {
  cells: string[]
  /** How the commas between the prices can be read, besides as separators. */
  commas?: 'decimal' | 'possible'
}

function splitLine(source: string): Line {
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
    commas:
      separator === SEPARATORS[2]
        ? readCommas(raw.slice(1, cells.length))
        : undefined,
  }
}

// "model,0,5,1,5" holds four prices, or 0.5 and 1.5 written with decimal
// commas; "model,1,250,3" may mean 1250. Two whole numbers are an input and an
// output price, unless one of them cannot be ("0,13", "2,05", "1,250.00") or
// another line shows that the table uses decimal commas. A space after the
// comma settles it as well.
function readCommas(prices: string[]): Line['commas'] {
  const hasPoint = prices.some((price) => price.includes('.'))
  const readings = new Set(
    prices.slice(1).map((price, index) => {
      const whole = /(?:^|\D)(\d+)$/.exec(prices[index])?.[1]
      if (whole === undefined || prices[index].includes('.')) return undefined
      const thousands =
        /^[1-9]\d{0,2}$/.test(whole) && /^\d{3}(?:\D|$)/.test(price)
      if (!thousands && (hasPoint || !/^\d+(?:\D|$)/.test(price))) {
        return undefined
      }
      const certain =
        prices.length > 2 ||
        /^\d{3}\./.test(price) ||
        /^0\d/.test(price) ||
        (/^0+$/.test(whole) && !/^0+(?:\D|$)/.test(price))
      return certain ? 'decimal' : 'possible'
    })
  )
  if (readings.has('decimal')) return 'decimal'
  return readings.has('possible') ? 'possible' : undefined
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
  const own = ownSigns(currency)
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
