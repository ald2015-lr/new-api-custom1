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
import { createInstance } from 'i18next'
import { describe, expect, test } from 'vitest'

import { toIntlLocale } from '@/i18n/languages'

import type { NovelAIKeyView } from '../../types'
import {
  formatRefillPeriod,
  novelAINeedsAttention,
  novelAIReadError,
  novelAITierName,
  sortNovelAIKeys,
} from '../novelai-account'

// Intl separates a number from its unit with a no-break space in some
// languages; the tests read any space as one.
const spaced = (text: string) => text.replaceAll(/\s/g, ' ')

describe('NovelAI tier names', () => {
  test.each([
    [3, 'Opus'],
    [2, 'Scroll'],
    [1, 'Tablet'],
    [0, 'Paper'],
  ])('tier %i is named %s', (tier, name) => {
    expect(novelAITierName(tier)).toBe(name)
  })

  test('an unknown tier has no name, so the console shows its number', () => {
    expect(novelAITierName(7)).toBeUndefined()
    expect(novelAITierName(undefined)).toBeUndefined()
  })
})

describe('refill period', () => {
  test.each([
    ['zhCN', '2小时 11分钟'],
    ['zhTW', '2 小時 11 分鐘'],
    ['en', '2 hr 11 min'],
    ['fr', '2 h 11 min'],
    ['ru', '2 ч 11 мин'],
    ['ja', '2 時間 11 分'],
    ['vi', '2 giờ 11 phút'],
  ])(
    'the owner refill rate of 7888 seconds reads as hours and minutes in %s',
    (language, expected) => {
      expect(spaced(formatRefillPeriod(7888, toIntlLocale(language)))).toBe(
        expected
      )
    }
  )

  test('an invalid language falls back to the default locale', () => {
    expect(
      spaced(formatRefillPeriod(7888, toIntlLocale('not a language')))
    ).toBe('2 hr 11 min')
  })

  test('under an hour shows minutes only, whole hours show hours only', () => {
    expect(spaced(formatRefillPeriod(45 * 60, 'en'))).toBe('45 min')
    expect(spaced(formatRefillPeriod(3 * 3600, 'en'))).toBe('3 hr')
    expect(spaced(formatRefillPeriod(10, 'en'))).toBe('1 min')
  })
})

describe('key order', () => {
  const key = (index: number, state: NovelAIKeyView['state']) =>
    ({ index, enabled: true, state }) satisfies NovelAIKeyView

  test('keys needing attention come first, then by number', () => {
    const sorted = sortNovelAIKeys([
      key(0, 'available'),
      key(1, 'low'),
      key(2, 'used_up'),
      key(3, 'inactive'),
      key(4, 'used_up'),
      key(5, 'unread'),
      key(6, 'unknown'),
      key(7, 'read_failed'),
    ])
    expect(sorted.map((item) => item.index)).toEqual([3, 2, 4, 1, 7, 6, 5, 0])
  })

  test('sorting leaves the given list as it was', () => {
    const keys = [key(0, 'available'), key(1, 'used_up')]
    sortNovelAIKeys(keys)
    expect(keys.map((item) => item.index)).toEqual([0, 1])
  })

  test('a key whose latest read failed ranks with the failed reads even when it keeps an older reading', () => {
    const failed = (index: number, state: NovelAIKeyView['state']) => ({
      ...key(index, state),
      error: 'NovelAI account answered HTTP 401: Invalid accessToken.',
    })
    const sorted = sortNovelAIKeys([
      key(0, 'available'),
      key(1, 'unknown'),
      failed(2, 'available'),
      key(3, 'read_failed'),
      failed(4, 'used_up'),
      key(5, 'low'),
    ])
    expect(sorted.map((item) => item.index)).toEqual([4, 5, 2, 3, 1, 0])
  })
})

describe('keys needing attention', () => {
  const key = (state: NovelAIKeyView['state'], error?: string) =>
    ({ index: 0, enabled: true, state, error }) satisfies NovelAIKeyView

  test.each([
    ['used_up', true],
    ['low', true],
    ['inactive', true],
    ['read_failed', true],
    ['available', false],
    ['unknown', false],
    ['none', false],
    ['unread', false],
  ] as const)('a key %s needs attention: %s', (state, needs) => {
    expect(novelAINeedsAttention(key(state))).toBe(needs)
  })

  test.each(['available', 'unknown', 'none'] as const)(
    'a %s key whose latest read failed needs attention',
    (state) => {
      expect(novelAINeedsAttention(key(state, 'timeout'))).toBe(true)
    }
  )
})

describe('read failure', () => {
  const failed: NovelAIKeyView = {
    index: 2,
    enabled: true,
    state: 'read_failed',
    error: 'NovelAI account answered HTTP 401: Invalid accessToken.',
    error_at: 1797900000,
    error_key: 'NovelAI account answered HTTP {{status}}: {{message}}',
    error_params: { status: 401, message: 'Invalid accessToken.' },
  }

  async function translator(language: string) {
    const i18n = createInstance()
    await i18n.init({
      lng: language,
      fallbackLng: 'en',
      resources: {
        en: { translation: {} },
        zh: {
          translation: {
            'NovelAI account answered HTTP {{status}}: {{message}}':
              'NovelAI 账户接口返回 HTTP {{status}}：{{message}}',
          },
        },
      },
      interpolation: { escapeValue: false },
    })
    return i18n.t.bind(i18n)
  }

  test('a failure the server named as a message reads in the interface language', async () => {
    expect(novelAIReadError(failed, await translator('zh'))).toBe(
      'NovelAI 账户接口返回 HTTP 401：Invalid accessToken.'
    )
    expect(novelAIReadError(failed, await translator('en'))).toBe(
      'NovelAI account answered HTTP 401: Invalid accessToken.'
    )
  })

  test('a failure stored as text only shows as stored, without interpolating it', async () => {
    const t = await translator('zh')
    expect(
      novelAIReadError(
        {
          ...failed,
          error: 'dial tcp: {{status}} refused',
          error_key: undefined,
        },
        t
      )
    ).toBe('dial tcp: {{status}} refused')
    expect(novelAIReadError({ ...failed, error: undefined }, t)).toBeUndefined()
  })
})
