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
import { createRequire } from 'node:module'

import i18next from 'i18next'
import type LanguageDetector from 'i18next-browser-languagedetector'
import { afterEach, describe, expect, test, vi } from 'vitest'

import {
  LANGUAGE_DETECTION,
  SUPPORTED_LANGUAGES,
} from '../../src/i18n/languages'
import { localeChunkUrls, localePreloadScript } from '../locale-preload.mjs'

// The browser state the tests read from (jsdom).
const browser = globalThis as unknown as {
  window: object
  navigator: object
  localStorage: { setItem(key: string, value: string): void; clear(): void }
  document: {
    head: { innerHTML: string }
    querySelectorAll(selector: string): ArrayLike<{
      getAttribute(name: string): string | null
    }>
  }
}

const FILES: Record<string, string> = {
  zhCN: '/static/js/async/locale-zhCN.1a.js',
  zhTW: '/static/js/async/locale-zhTW.2b.js',
  fr: '/static/js/async/locale-fr.3c.js',
  ru: '/static/js/async/locale-ru.4d.js',
  ja: '/static/js/async/locale-ja.5e.js',
  vi: '/static/js/async/locale-vi.6f.js',
}

const SCRIPT = localePreloadScript(
  FILES,
  SUPPORTED_LANGUAGES,
  LANGUAGE_DETECTION.lookupLocalStorage
)

/** The browser's languages, as navigator reports them. */
function setBrowserLanguages(languages: string[]) {
  vi.spyOn(browser.navigator, 'languages' as never, 'get').mockReturnValue(
    languages as never
  )
  vi.spyOn(browser.navigator, 'language' as never, 'get').mockReturnValue(
    (languages[0] ?? '') as never
  )
}

/** Run the inline script as index.html does; the preload links it added. */
function runPreloadScript() {
  new Function(SCRIPT)()
  return [
    ...(browser.document.querySelectorAll(
      'head link[rel="preload"]'
    ) as unknown as Iterable<{ getAttribute(name: string): string | null }>),
  ].map((link) => ({
    href: link.getAttribute('href'),
    as: link.getAttribute('as'),
    fetchpriority: link.getAttribute('fetchpriority'),
  }))
}

const require = createRequire(import.meta.url)

/**
 * The detector as a new page load gets it: it tests once whether storage can
 * be written and keeps the answer in the module, so each call loads a fresh
 * copy of the module.
 */
function freshLanguageDetector(): typeof LanguageDetector {
  const path = require.resolve('i18next-browser-languagedetector')
  delete require.cache[path]
  return require(path) as typeof LanguageDetector
}

/** The language the app's i18next setup picks in the same browser state. */
async function appLanguage(): Promise<string> {
  const instance = i18next.createInstance()
  await instance.use(freshLanguageDetector()).init({
    resources: { en: { translation: { Hello: 'Hello' } } },
    partialBundledLanguages: true,
    fallbackLng: 'en',
    supportedLngs: SUPPORTED_LANGUAGES,
    load: 'currentOnly',
    // A copy: the detector writes its defaults into the object it gets.
    detection: { ...LANGUAGE_DETECTION },
  })
  return instance.language
}

afterEach(() => {
  vi.restoreAllMocks()
  browser.localStorage.clear()
  browser.document.head.innerHTML = ''
})

describe('locale preload script', () => {
  test.each([
    { saved: 'zhCN', languages: ['en-US'], expected: 'zhCN' },
    { saved: 'zhTW', languages: ['zh-CN'], expected: 'zhTW' },
    { saved: 'fr', languages: ['ja-JP'], expected: 'fr' },
    { saved: 'en', languages: ['zh-CN'], expected: 'en' },
    { saved: 'de', languages: ['zh-TW'], expected: 'zhTW' },
    { saved: '', languages: ['en-US', 'zh-CN'], expected: 'zhCN' },
    { saved: '', languages: ['fr-FR'], expected: 'fr' },
    { saved: '', languages: ['zh-HK'], expected: 'zhTW' },
    { saved: '', languages: ['zh'], expected: 'zhCN' },
    { saved: '', languages: ['de-DE'], expected: 'en' },
    { saved: '', languages: [], expected: 'en' },
  ])(
    'saved "$saved" with browser languages $languages preloads the locale of $expected, as i18next picks it',
    async ({ saved, languages, expected }) => {
      if (saved) browser.localStorage.setItem('i18nextLng', saved)
      setBrowserLanguages(languages)

      const links = runPreloadScript()

      expect(await appLanguage()).toBe(expected)
      if (expected === 'en') {
        expect(links).toEqual([])
      } else {
        expect(links).toEqual([
          { href: FILES[expected], as: 'script', fetchpriority: 'low' },
        ])
      }
    }
  )

  test('blocked storage preloads the browser language, as i18next picks it without a saved one', async () => {
    setBrowserLanguages(['fr-FR'])
    const expected = await appLanguage()
    vi.spyOn(browser.window, 'localStorage' as never, 'get').mockImplementation(
      () => {
        throw Object.assign(new Error('The operation is insecure.'), {
          name: 'SecurityError',
        })
      }
    )

    const links = runPreloadScript()

    expect(expected).toBe('fr')
    expect(links.map((link) => link.href)).toEqual([FILES.fr])
  })

  test('storage that can be read but not written (full) preloads the browser language, as i18next then skips the saved one', async () => {
    browser.localStorage.setItem('i18nextLng', 'zhCN')
    setBrowserLanguages(['fr-FR'])
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw Object.assign(new Error('The quota has been exceeded.'), {
        name: 'QuotaExceededError',
      })
    })

    const links = runPreloadScript()

    expect(await appLanguage()).toBe('fr')
    expect(links.map((link) => link.href)).toEqual([FILES.fr])
  })

  test('a value cannot end the inline script element', () => {
    const script = localePreloadScript(
      { fr: '/static/</script><script>alert(1)</script>.js' },
      ['en', 'fr'],
      'i18nextLng'
    )

    expect(script).not.toContain('</script>')
    expect(script).toContain('\\u003c/script>')
  })
})

describe('localeChunkUrls', () => {
  const chunk = (...files: string[]) => ({ files: new Set(files) })

  test('maps each language to the script of its named locale chunk, after the asset prefix', () => {
    const compilation = {
      namedChunks: new Map([
        ['locale-fr', chunk('static/js/async/locale-fr.3c.js')],
        [
          'locale-ja',
          chunk(
            'static/js/async/locale-ja.5e.js.LICENSE.txt',
            'static/js/async/locale-ja.5e.js'
          ),
        ],
      ]),
    }

    expect(localeChunkUrls(compilation, ['fr', 'ja'], '/')).toEqual({
      fr: '/static/js/async/locale-fr.3c.js',
      ja: '/static/js/async/locale-ja.5e.js',
    })
    expect(
      localeChunkUrls(compilation, ['fr'], 'https://cdn.example.com/app')
    ).toEqual({
      fr: 'https://cdn.example.com/app/static/js/async/locale-fr.3c.js',
    })
  })

  test('a language without its named chunk fails the build', () => {
    const compilation = {
      namedChunks: new Map([['locale-fr', chunk('static/js/async/1234.js')]]),
    }

    expect(() => localeChunkUrls(compilation, ['vi'], '/')).toThrow(
      /no "locale-vi" chunk/
    )
  })
})
