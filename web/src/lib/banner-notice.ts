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

// A part of a domain: hyphens and underscores only inside it.
const LABEL = String.raw`[a-z\d]+(?:[-_]+[a-z\d]+)*`
// Only the characters a URL is written with, so that a link ends where Chinese
// text or punctuation follows it without a space, and before the comma or
// bracket that another URL follows.
const PATH = String.raw`[/?#](?:(?![,;:()[\]]+https?://)[\w.~:/?#[\]@!$&'()*+,;=%-])*`
const URL_PATTERN = new RegExp(
  String.raw`(https?://(${LABEL}(?:\.${LABEL})+|\[[\da-f:.]+\]|localhost)(?::\d+)?)(${PATH})?`,
  'gi'
)

// After what URL_PATTERN took as the host: the domain has letters outside
// ASCII and goes on ("exämple.com", "abc例子.com"). Chinese alone does not say
// so, it is often the text that follows the URL.
const DOMAIN_GOES_ON =
  /^(?:[-_.]*[\d\p{Script=Latin}\p{M}]|\.?(?:(?![a-z])\p{L})+\.[a-z\d])/iu

/**
 * The text cut into plain parts and http(s) links, in order. Punctuation,
 * brackets and signs between a URL and the text around it are not part of the
 * link. A URL whose domain goes on with letters outside ASCII stays plain text,
 * as the part before them is another host.
 */
export function splitBannerNotice(text: string): BannerPart[] {
  const parts: BannerPart[] = []
  let end = 0
  for (const match of text.matchAll(URL_PATTERN)) {
    const [url, origin, host, path = ''] = match
    const after = text.slice(match.index + url.length)
    // "www.example" is the start of a domain such as "www.example.公司".
    if (/^www\.[^.]+$/i.test(host) || DOMAIN_GOES_ON.test(path || after)) {
      continue
    }
    const href = origin + trimPath(path, after)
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

/** The path of a URL without the end that belongs to the text after it. */
function trimPath(path: string, after: string): string {
  const paired = path.slice(0, pairedLength(path))
  const next = path.slice(paired.length) + after
  // A sign can end a URL ("?token=YQ=="), but not right before a word.
  const added = /^[\p{L}([（【]/u.test(next)
    ? /[.,;:!?'*~&=+@$_-]+$/
    : /[.,;:!?'*~]+$/
  return paired.replace(added, '')
}

/** How much of the text comes before the first bracket without a partner. */
function pairedLength(text: string): number {
  const opened: number[] = []
  for (let i = 0; i < text.length; i++) {
    if (text[i] === '(' || text[i] === '[') {
      opened.push(i)
      continue
    }
    const opening = { ')': '(', ']': '[' }[text[i]]
    if (!opening) continue
    const partner = opened.pop() ?? i
    if (text[partner] !== opening) return opened[0] ?? partner
  }
  return opened[0] ?? text.length
}
