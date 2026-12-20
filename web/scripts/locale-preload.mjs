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
/**
 * Build-time locale preload for index.html (used by rsbuild.config.ts for
 * production builds only).
 *
 * Only `en` ships in the entry chunk; every other interface language is an
 * async chunk (`locale-<code>`, see src/i18n/config.ts) that the app asks for
 * only once all entry scripts have run, a full round trip after them. The
 * build writes a small inline script into index.html that picks the language
 * exactly as i18next will at startup and adds
 * `<link rel="preload" as="script" fetchpriority="low">` for its chunk, so it
 * downloads next to the entry scripts. The app's own request for the chunk
 * then reuses that download. `en` (and anything that resolves to it) adds
 * nothing. A failed preload ends as a failed locale download always did:
 * the app's request for the chunk reuses the failure, so the page starts in
 * English, and the boot watchdog in index.html ignores preload links.
 *
 * `scripts/__tests__/locale-preload.test.ts` checks the generated script
 * against a real i18next instance built with the app's detection options
 * (src/i18n/languages.ts).
 */

/**
 * Runs in the browser, inlined into index.html as written (see
 * localePreloadScript), so it is ES5 and uses no imports or outer names.
 *
 * Mirrors i18next 26 with i18next-browser-languagedetector 8 as configured
 * in src/i18n/config.ts: the candidates are the saved language (read only
 * when storage can be written to, as the detector does), then every
 * navigator language; each goes through the app's convertDetectedLanguage
 * (any `zh*` becomes `zhCN`, or `zhTW` for Traditional Chinese). The first
 * candidate that is exactly a supported code wins; failing that, the first
 * whose language part (`fr-FR` -> `fr`) is supported; else `en`. A candidate
 * with characters no language tag has is dropped (the detector drops
 * script-like values); a mismatch there could only waste one preload.
 *
 * @param {Record<string, string>} files URL of each lazy locale chunk by language code
 * @param {string[]} supported the supported language codes (i18next `supportedLngs`)
 * @param {string} storageKey where i18next saves the chosen language
 */
/* eslint-disable no-var, unicorn/prefer-includes, unicorn/prefer-optional-catch-binding -- ES5, see above */
function preloadDetectedLocale(files, supported, storageKey) {
  var candidates = []
  try {
    // The detector reads the saved language only from storage it can write
    // to (it tries a test key first), so a full or blocked storage is skipped.
    var storage = window.localStorage
    storage.setItem('i18next.translate.boo', 'foo')
    storage.removeItem('i18next.translate.boo')
    var saved = storage.getItem(storageKey)
    if (saved) candidates.push(saved)
  } catch (_error) {
    // Skipped, as above.
  }
  var nav = window.navigator || {}
  var languages = nav.languages || []
  for (var i = 0; i < languages.length; i++) candidates.push(languages[i])
  if (nav.userLanguage) candidates.push(nav.userLanguage)
  if (nav.language) candidates.push(nav.language)

  // Each candidate as i18next sees it: `_` counts as `-`, and the app's
  // convertDetectedLanguage maps every `zh*` onto zhCN / zhTW.
  var codes = []
  for (var j = 0; j < candidates.length; j++) {
    var code = candidates[j]
    if (typeof code !== 'string' || !/^[A-Za-z0-9_-]+$/.test(code)) continue
    code = code.split('_').join('-')
    var lower = code.toLowerCase()
    if (lower.indexOf('zh') === 0) {
      code =
        lower === 'zhtw' ||
        lower === 'zh-tw' ||
        lower === 'zh-hk' ||
        lower === 'zh-mo' ||
        lower.indexOf('zh-hant') === 0
          ? 'zhTW'
          : 'zhCN'
    }
    codes.push(code)
  }

  var picked = ''
  for (var k = 0; k < codes.length && !picked; k++) {
    if (supported.indexOf(codes[k]) !== -1) picked = codes[k]
  }
  for (var m = 0; m < codes.length && !picked; m++) {
    var languagePart = codes[m].split('-')[0]
    if (supported.indexOf(languagePart) !== -1) picked = languagePart
  }

  if (!picked || !files[picked]) return
  var link = document.createElement('link')
  link.setAttribute('rel', 'preload')
  link.setAttribute('as', 'script')
  link.setAttribute('href', files[picked])
  link.setAttribute('fetchpriority', 'low')
  document.head.appendChild(link)
}
/* eslint-enable no-var, unicorn/prefer-includes, unicorn/prefer-optional-catch-binding */

/**
 * The inline script for index.html: preloadDetectedLocale with its arguments.
 * `<` is escaped so no value can end the script element.
 *
 * @param {Record<string, string>} files URL of each lazy locale chunk by language code
 * @param {readonly string[]} supported the supported language codes
 * @param {string} storageKey where i18next saves the chosen language
 * @returns {string} the script source
 */
export function localePreloadScript(files, supported, storageKey) {
  const args = [files, supported, storageKey]
    .map((value) => JSON.stringify(value).replaceAll('<', '\\u003c'))
    .join(',')
  return `(${preloadDetectedLocale.toString()})(${args})`
}

/**
 * The URL of each lazy locale chunk of a build, by language code: the file of
 * the compilation's named chunk `locale-<code>`, after `assetPrefix`. Throws
 * when a code has no such chunk, so a renamed chunk fails the build instead
 * of silently dropping the preload.
 *
 * @param {{ namedChunks: ReadonlyMap<string, { files: ReadonlySet<string> }> }} compilation
 * @param {readonly string[]} codes the language codes with a lazy chunk (all but `en`)
 * @param {string} assetPrefix the build's asset URL prefix, such as `/`
 * @returns {Record<string, string>}
 */
export function localeChunkUrls(compilation, codes, assetPrefix) {
  const prefix = assetPrefix.endsWith('/') ? assetPrefix : `${assetPrefix}/`
  return Object.fromEntries(
    codes.map((code) => {
      const chunk = compilation.namedChunks.get(`locale-${code}`)
      const file = [...(chunk?.files ?? [])].find((name) =>
        name.endsWith('.js')
      )
      if (!file) {
        throw new Error(
          `locale-preload: the build has no "locale-${code}" chunk; keep the webpackChunkName of each locale import in src/i18n/config.ts as "locale-<code>"`
        )
      }
      return [code, `${prefix}${file}`]
    })
  )
}
