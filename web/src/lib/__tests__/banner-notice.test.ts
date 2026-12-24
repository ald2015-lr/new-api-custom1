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
    'a half-width bracket right after the URL',
    '官网 https://www.example.com(备用线路见群)，帮助 https://example.com/help(VIP必看) https://www.example.com[重要]',
    [
      'https://www.example.com',
      'https://example.com/help',
      'https://www.example.com',
    ],
  ],
  [
    'a sign between the URL and Chinese',
    'https://www.example.com-备用 https://www.example.com&备用 https://www.example.com=新 https://example.com:客服 https://example.com/help-备用 https://example.com/pay~',
    [
      'https://www.example.com',
      'https://www.example.com',
      'https://www.example.com',
      'https://example.com',
      'https://example.com/help',
      'https://example.com/pay',
    ],
  ],
  [
    'signs and brackets that belong to the URL',
    'https://a-b.example.com/x-?ids[]=1&t=YQ== https://example.com/r?next=https://example.org/a',
    [
      'https://a-b.example.com/x-?ids[]=1&t=YQ==',
      'https://example.com/r?next=https://example.org/a',
    ],
  ],
  [
    'URLs joined by a comma, a semicolon or a bracket',
    'https://a.example.com,https://b.example.com;https://a.example.com/x,https://b.example.com/y(https://c.example.com)',
    [
      'https://a.example.com',
      'https://b.example.com',
      'https://a.example.com/x',
      'https://b.example.com/y',
      'https://c.example.com',
    ],
  ],
  [
    'a domain with letters outside ASCII',
    'https://www.例子.com/help https://例子.com https://docs.abc例子.com https://www.example.公司 https://www.exämple.com/x https://exämple.com',
    [],
  ],
  [
    'Chinese right after the domain',
    'https://example.com谢谢 https://example.com.谢谢 https://example.com或docs.example.org',
    ['https://example.com', 'https://example.com', 'https://example.com'],
  ],
  [
    'an IP address or localhost and a port',
    'http://[2001:db8::1]:8080/x http://localhost:3000/x http://192.0.2.1:8080',
    [
      'http://[2001:db8::1]:8080/x',
      'http://localhost:3000/x',
      'http://192.0.2.1:8080',
    ],
  ],
  [
    'other schemes and incomplete URLs',
    'javascript:alert(1) ftp://example.com www.example.com https:// http://. https://example',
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
