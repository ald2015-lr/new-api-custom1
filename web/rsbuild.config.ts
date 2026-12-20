import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { defineConfig, loadEnv, type RsbuildPlugin } from '@rsbuild/core'
import { pluginReact } from '@rsbuild/plugin-react'
import { pluginTailwindcss } from '@rsbuild/plugin-tailwindcss'
import { tanstackRouter } from '@tanstack/router-plugin/rspack'

import { isConsoleChunk } from './scripts/console-chunks.mjs'
import {
  localeChunkUrls,
  localePreloadScript,
} from './scripts/locale-preload.mjs'
import { slimTranslationSource } from './scripts/slim-locale.mjs'
import { LANGUAGE_DETECTION, SUPPORTED_LANGUAGES } from './src/i18n/languages'
import { BUILD_VERSION_META_NAME } from './src/lib/build-version-meta'

const __dirname = path.dirname(fileURLToPath(import.meta.url))

// html-rspack-plugin writes attribute values into index.html as they are: a
// quote in the value would end the attribute, and `&…;` would be decoded.
const escapeHtmlAttribute = (value: string) =>
  value
    .replaceAll('&', '&amp;')
    .replaceAll('"', '&quot;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')

// Production bundles get en.json without its identity entries (key === value);
// see scripts/slim-locale.mjs. Development keeps the full file.
const pluginSlimEnglishLocale: RsbuildPlugin = {
  name: 'newapi:slim-english-locale',
  setup(api) {
    api.transform(
      { test: /[\\/]src[\\/]i18n[\\/]locales[\\/]en\.json$/ },
      ({ code }) => slimTranslationSource(code)
    )
  },
}

// Production index.html starts downloading the visitor's locale chunk next to
// the entry scripts instead of after them; see scripts/locale-preload.mjs.
// The build fails when a locale chunk is missing or renamed.
const pluginLocalePreload: RsbuildPlugin = {
  name: 'newapi:locale-preload',
  setup(api) {
    api.modifyHTMLTags((tags, { compilation, assetPrefix }) => {
      const files = localeChunkUrls(
        compilation,
        SUPPORTED_LANGUAGES.filter((code) => code !== 'en'),
        assetPrefix
      )
      const script = localePreloadScript(
        files,
        SUPPORTED_LANGUAGES,
        LANGUAGE_DETECTION.lookupLocalStorage
      )
      // After the entry scripts, which the browser then requests first.
      return {
        ...tags,
        headTags: [...tags.headTags, { tag: 'script', children: script }],
      }
    })
  },
}

export default defineConfig(({ envMode }) => {
  const env = loadEnv({ mode: envMode, prefixes: ['VITE_'] })
  const serverUrl =
    process.env.VITE_REACT_APP_SERVER_URL ||
    env.rawPublicVars.VITE_REACT_APP_SERVER_URL ||
    'http://localhost:3000'
  // Written into index.html, not the bundle: see src/lib/build-version-meta.ts.
  const buildVersion = env.rawPublicVars.VITE_REACT_APP_VERSION ?? ''
  const buildVersionMeta: Record<string, string> = buildVersion
    ? { [BUILD_VERSION_META_NAME]: escapeHtmlAttribute(buildVersion) }
    : {}

  const isProd = envMode === 'production'
  const devProxy = Object.fromEntries(
    (['/api', '/v1', '/mj', '/pg'] as const).map((key) => [
      key,
      { target: serverUrl, changeOrigin: true },
    ])
  ) as Record<string, { target: string; changeOrigin: boolean }>

  return {
    plugins: [
      pluginReact(),
      pluginTailwindcss({ optimize: false }),
      ...(isProd ? [pluginSlimEnglishLocale, pluginLocalePreload] : []),
    ],
    // Rsbuild 2: replaces deprecated `performance.chunkSplit` (RSPack 2 aligned)
    // React itself is in the preset's `lib-react` chunk.
    splitChunks: {
      preset: 'default',
      // Fewer, larger lazy chunks, so that a cold load of a console page
      // stays at about 20 JS/CSS files: over HTTP/1.1 a browser opens only six
      // connections per host and queues the rest. Sizes are before
      // minification. Shared vendor code gets a chunk of its own from 200 KB;
      // shared app code (the `default` group below) only from 600 KB, below
      // that it is copied into the chunks of the pages that use it, except
      // for the code the console pages share (the `console-*` groups).
      minSize: 200_000,
      cacheGroups: {
        // Rspack's built-in `default` group with a higher minSize. A group
        // given here replaces the built-in one, so all its fields are listed.
        default: {
          idHint: '',
          minChunks: 2,
          priority: -20,
          reuseExistingChunk: true,
          minSize: 600_000,
        },
        // Only what the entry needs: with `chunks: 'all'` every module of
        // the package used anywhere (tables, editors) would be forced into
        // the first load. The few @base-ui modules of the first load stay in
        // its vendor chunk: a file of their own (8 KB) would only add a
        // request to the first load.
        'vendor-tanstack': {
          test: /node_modules[\\/]@tanstack[\\/]/,
          name: 'vendor-tanstack',
          chunks: 'initial',
          priority: 0,
          enforce: true,
        },
        // Code the console pages share, in chunks of its own instead of a
        // copy in every page chunk (each console navigation downloaded those
        // copies again). Only console chunks take part (see
        // scripts/console-chunks.mjs): the public pages (home, sign-in, model
        // square) keep their smaller copies and never load these files. The
        // UI kit serves nearly every console page, the data tables only the
        // list pages.
        'console-kit': {
          test: /[\\/]src[\\/]components[\\/]ui[\\/]|[\\/]node_modules[\\/](@base-ui|@floating-ui|react-hook-form|@hookform)[\\/]/,
          name: 'console-kit',
          chunks: isConsoleChunk,
          minChunks: 3,
          priority: -5,
          reuseExistingChunk: true,
          enforce: true,
        },
        'console-table': {
          test: /[\\/]src[\\/]components[\\/]data-table[\\/]|[\\/]node_modules[\\/]@tanstack[\\/](react-table|table-core)[\\/]/,
          name: 'console-table',
          chunks: isConsoleChunk,
          minChunks: 3,
          priority: -4,
          reuseExistingChunk: true,
          enforce: true,
        },
      },
    },
    source: {
      entry: {
        index: './src/main.tsx',
      },
    },
    resolve: {
      alias: {
        '@': path.resolve(__dirname, './src'),
      },
    },
    html: {
      template: './index.html',
      favicon: './public/favicon.ico',
      // <meta name="new-api-version" content="…"> for the stale-bundle check
      // and the build metadata (src/lib/build-metadata.ts).
      meta: buildVersionMeta,
      // The app stylesheets go to the end of <body>, after the boot shell of
      // index.html: a stylesheet in <head> holds back the first paint, so a
      // slow or stalled one left the page blank. The deferred scripts still
      // run only once they have loaded, so the app never renders unstyled.
      tags: [
        (tags) =>
          tags.map((tag) =>
            tag.tag === 'link' && tag.attrs?.rel === 'stylesheet'
              ? { ...tag, head: false }
              : tag
          ),
      ],
    },
    server: {
      host: '0.0.0.0',
      strictPort: false,
      proxy: devProxy,
    },
    output: {
      // Production optimizations
      minify: isProd,
      target: 'web',
      distPath: {
        root: 'dist',
      },
      // Rely on Rsbuild default legalComments ("linked" → per-chunk *.LICENSE.txt) in all modes.
      // Do not set "none" in production: that strips minifier-preserved third-party notices and
      // extracted license files, which some distributions require for open-source compliance.
    },
    performance: {
      // Remove console in production
      removeConsole: isProd ? ['log'] : false,
      buildCache: false,
    },
    tools: {
      rspack: {
        plugins: [
          tanstackRouter({
            target: 'react',
            // Dev: avoid per-route async chunks (reduces white flash on navigation + faster HMR feedback).
            // Prod: keep route-based code splitting.
            autoCodeSplitting: isProd,
          }),
        ],
        optimization: {
          // The chunk loader and its map of every chunk's file name in a file
          // of its own: the map changes with any chunk, so inside index.js it
          // would make every deploy re-download the whole entry.
          runtimeChunk: { name: 'runtime' },
        },
      },
    },
  }
})
