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
import { isHttpUrl } from '@/lib/content-format'
import type { StatusData } from '@/lib/status-query'

/**
 * The most characters (as `String.length` counts them) a banner notice may
 * have; the server has the same limit.
 */
export const BANNER_NOTICE_MAX_LENGTH = 500

/** The banner notice every page shows, or '' while there is none. */
export function readBannerNotice(
  status: StatusData | null | undefined
): string {
  const banner = status?.banner
  return typeof banner === 'string' ? banner.trim() : ''
}

export type BannerPart = {
  /** Where the part starts in the text. */
  start: number
  text: string
  href?: string
}

// Only the characters a URL is written with, so that a link ends where
// Chinese text or punctuation follows it without a space.
const URL_PATTERN = /https?:\/\/[\w.~:/?#[\]@!$&'()*+,;=%-]+/gi

/**
 * The text cut into plain parts and http(s) links, in order. Punctuation that
 * ends the sentence is not part of the link, nor is a bracket that was opened
 * before it.
 */
export function splitBannerNotice(text: string): BannerPart[] {
  const parts: BannerPart[] = []
  let end = 0
  for (const match of text.matchAll(URL_PATTERN)) {
    const href = trimUrlEnd(match[0])
    if (!isHttpUrl(href)) continue
    if (match.index > end) {
      parts.push({ start: end, text: text.slice(end, match.index) })
    }
    parts.push({ start: match.index, text: href, href })
    end = match.index + href.length
  }
  if (end < text.length) parts.push({ start: end, text: text.slice(end) })
  return parts
}

function trimUrlEnd(url: string): string {
  let result = url
  for (;;) {
    const last = result.at(-1) ?? ''
    const opening = { ')': '(', ']': '[' }[last]
    const closesOutside =
      opening !== undefined &&
      result.split(last).length > result.split(opening).length
    if (!closesOutside && !/[.,;:!?'*]/.test(last)) return result
    result = result.slice(0, -1)
  }
}
