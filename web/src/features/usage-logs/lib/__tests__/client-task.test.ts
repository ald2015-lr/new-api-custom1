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

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import vi from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'

import type { UsageLog } from '../../data/schema'
import { getClientTaskText } from '../format'

const kinds = ['title', 'tags', 'follow_up', 'summary']

describe('text of a request the client sent by itself', () => {
  // The tag's title and the dialog are two translations of the same sentence.
  test.each(Object.entries({ en, zh, 'zh-TW': zhTW, ja, fr, ru, vi }))(
    'the explanation starts with the reason of the tag in %s',
    async (lng, resource) => {
      const i18n = createInstance()
      await i18n.init({
        lng,
        resources: { [lng]: resource },
        interpolation: { escapeValue: false },
        // A missing key must not pass as English text.
        parseMissingKeyHandler: () => '',
      })

      const texts = kinds.map((kind) =>
        getClientTaskText(
          { type: 2 } as UsageLog,
          { client_task: kind },
          i18n.t
        )
      )

      for (const text of texts) {
        expect(text?.reason).toBeTruthy()
        expect(text?.explanation.startsWith(text.reason)).toBe(true)
        expect(text?.explanation).not.toBe(text?.reason)
      }
      expect(new Set(texts.map((text) => text?.label)).size).toBe(kinds.length)
    }
  )
})
