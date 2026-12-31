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
import type { JsonObject, JsonValue } from '../types'

export type JsonContainer = JsonValue[] | JsonObject

export function isJsonContainer(value: JsonValue): value is JsonContainer {
  return typeof value === 'object' && value !== null
}

/** So many matches are opened at once; the rest is found by opening it. */
const OPENED_MATCHES = 200

/**
 * Finds a text in either case, or null while there is none to look for. The
 * group makes String.split keep the matches, at the odd places.
 */
export function searchPattern(text: string): RegExp | null {
  if (!text.trim()) return null
  return new RegExp(
    `(${text.replaceAll(/[\\^$.*+?()[\]{}|/]/g, '\\$&')})`,
    'iu'
  )
}

/**
 * The objects and arrays with a match in them, at any depth: the key of a field
 * or a value. True for those that lead to the first matches.
 */
export function findMatches(
  root: JsonContainer,
  pattern: RegExp
): Map<JsonContainer, boolean> {
  type Place = { container: JsonContainer; parent?: Place }
  const found = new Map<JsonContainer, boolean>()
  let count = 0
  // No recursion: what a client sent may be nested without end.
  const open: Place[] = [{ container: root }]
  for (let place = open.pop(); place; place = open.pop()) {
    const { container } = place
    const inner: Place[] = []
    for (const [key, value] of Object.entries(container)) {
      const nested = isJsonContainer(value)
      if (nested) inner.push({ container: value, parent: place })
      if (
        (!Array.isArray(container) && pattern.test(key)) ||
        (!nested && pattern.test(String(value)))
      ) {
        count += 1
        const first = count <= OPENED_MATCHES
        for (
          let at: Place | undefined = place;
          at && !found.has(at.container);
          at = at.parent
        ) {
          found.set(at.container, first)
        }
      }
    }
    for (const next of inner.reverse()) open.push(next)
  }
  return found
}

/** So many entries of an object or array are shown at once. */
export const ENTRIES_AT_ONCE = 50

/** So many entries are open at first, all levels together. */
const OPENED_ENTRIES = 5000

/**
 * How many levels can be open at first, up to `most`: a client can nest arrays
 * so that a few levels already have more entries than a page can hold.
 */
export function levelsThatFit(root: JsonValue, most: number): number {
  let level: JsonValue[] = [root]
  let count = 0
  for (let depth = 0; depth < most; depth++) {
    level = level
      .filter(isJsonContainer)
      .flatMap((container) =>
        Object.values(container).slice(0, ENTRIES_AT_ONCE)
      )
    count += level.length
    if (count > OPENED_ENTRIES) return depth
  }
  return most
}
