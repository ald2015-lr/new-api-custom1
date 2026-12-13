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
import { useLayoutEffect, useState } from 'react'

import { COMPACT_MAX_WIDTH, THREE_COLUMNS_MIN_WIDTH } from '../constants'

/**
 * The rendered width of an element, measured before paint and again on
 * every resize. 0 until measured (and in environments without layout).
 */
export function useElementWidth<T extends HTMLElement>(): [
  (element: T | null) => void,
  number,
] {
  const [element, setElement] = useState<T | null>(null)
  const [width, setWidth] = useState(0)
  useLayoutEffect(() => {
    if (!element) return
    const measure = () =>
      setWidth(Math.round(element.getBoundingClientRect().width))
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [element])
  return [setElement, width]
}

/** Card columns for a feed of `width` pixels: 1, 2 or 3. */
export function columnsForWidth(width: number): number {
  if (width < COMPACT_MAX_WIDTH) return 1
  if (width < THREE_COLUMNS_MIN_WIDTH) return 2
  return 3
}

/**
 * Whether content of `width` pixels gets the phone layout. An unmeasured
 * width (0) keeps the wide layout.
 */
export function isCompactWidth(width: number): boolean {
  return width > 0 && width < COMPACT_MAX_WIDTH
}
