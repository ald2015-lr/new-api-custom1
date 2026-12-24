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
import { expect, test } from 'vitest'

import { readBannerNotice, splitBannerNotice } from '../banner-notice'

test.each([
  ['a text', { banner: ' Maintenance tonight\n' }, 'Maintenance tonight'],
  ['a blank text', { banner: ' \n' }, ''],
  ['no banner', {}, ''],
  ['a value of another type', { banner: 5 }, ''],
  ['no status', null, ''],
])('the banner of a status with %s', (_case, status, banner) => {
  expect(readBannerNotice(status)).toBe(banner)
})

// [text, the links in it]; the parts always make up the whole text.
test.each<[string, string, string[]]>([
  ['no URL', 'Maintenance at 22:00\nBack at 23:00', []],
  ['only a URL', 'https://example.com', ['https://example.com']],
  [
    'Chinese right after the URL',
    '详见https://example.com/a?b=1&c=2#d。谢谢',
    ['https://example.com/a?b=1&c=2#d'],
  ],
  [
    'two URLs and a sentence end',
    'See http://a.example, or HTTPS://b.example/x.',
    ['http://a.example', 'HTTPS://b.example/x'],
  ],
  [
    'brackets around and inside the URL',
    '(https://example.com/a_(b)) [https://example.com/c]',
    ['https://example.com/a_(b)', 'https://example.com/c'],
  ],
  [
    'an IPv6 address and a port',
    'http://[2001:db8::1]:8080/x',
    ['http://[2001:db8::1]:8080/x'],
  ],
  [
    'other schemes and incomplete URLs',
    'javascript:alert(1) ftp://example.com www.example.com https:// http://.',
    [],
  ],
  [
    'markup',
    '<a href="https://example.com/x">x</a>',
    ['https://example.com/x'],
  ],
])('links in a text with %s', (_case, text, links) => {
  const parts = splitBannerNotice(text)

  expect(parts.map((part) => part.text).join('')).toBe(text)
  expect(parts.flatMap((part) => part.href ?? [])).toEqual(links)
})
