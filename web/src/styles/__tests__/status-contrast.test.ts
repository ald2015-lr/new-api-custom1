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
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { afterAll, beforeAll, expect, it } from 'vitest'

import { THEME_PRESETS } from '@/lib/theme-customization'

type Oklch = [lightness: number, chroma: number, hue: number]

/** The share of a token laid over a surface, as in `bg-success/10`. */
const TINT = 10
/** What components/ui/sonner.tsx mixes into the background of a toast. */
const TOAST_TINT = { success: 16, warning: 18, info: 16 }

function mix(first: Oklch, percent: number, second: Oklch): Oklch {
  const share = percent / 100
  const turn = ((first[2] - second[2] + 540) % 360) - 180
  return [
    first[0] * share + second[0] * (1 - share),
    first[1] * share + second[1] * (1 - share),
    second[2] + turn * share,
  ]
}

/** Reads oklch(), var() and color-mix(in oklch, ...) as the theme uses them. */
function resolveColor(value: string): Oklch {
  const token = /^var\((--[\w-]+)\)$/.exec(value)
  if (token) {
    return resolveColor(
      getComputedStyle(document.body).getPropertyValue(token[1]).trim()
    )
  }
  const mixed =
    /^color-mix\(\s*in oklch,\s*(.+?) ([\d.]+)%,\s*(.+?)\s*\)$/.exec(value)
  if (mixed) {
    return mix(resolveColor(mixed[1]), Number(mixed[2]), resolveColor(mixed[3]))
  }
  const plain = /^oklch\(([\d.]+) ([\d.]+) ([\d.]+)\)$/.exec(value)
  if (!plain) throw new Error(`Unexpected color: ${value}`)
  return [Number(plain[1]), Number(plain[2]), Number(plain[3])]
}

/** WCAG relative luminance, with channels outside sRGB clipped. */
function luminance([lightness, chroma, hue]: Oklch): number {
  const angle = (hue * Math.PI) / 180
  const a = chroma * Math.cos(angle)
  const b = chroma * Math.sin(angle)
  const l = (lightness + 0.3963377774 * a + 0.2158037573 * b) ** 3
  const m = (lightness - 0.1055613458 * a - 0.0638541728 * b) ** 3
  const s = (lightness - 0.0894841775 * a - 1.291485548 * b) ** 3
  const clip = (channel: number) => Math.min(1, Math.max(0, channel))
  return (
    0.2126 * clip(4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s) +
    0.7152 * clip(-1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s) +
    0.0722 * clip(-0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s)
  )
}

function contrast(first: Oklch, second: Oklch): number {
  const values = [luminance(first), luminance(second)]
  return (Math.max(...values) + 0.05) / (Math.min(...values) + 0.05)
}

const styles = document.createElement('style')

beforeAll(() => {
  styles.textContent = ['theme.css', 'theme-presets.css']
    .map((file) =>
      readFileSync(resolve(import.meta.dirname, '..', file), 'utf8')
    )
    .join('\n')
  document.head.append(styles)
})

afterAll(() => {
  styles.remove()
  document.documentElement.className = ''
  delete document.body.dataset.themePreset
})

const themes = THEME_PRESETS.flatMap((preset) => [
  { preset: preset.value, mode: 'light' },
  { preset: preset.value, mode: 'dark' },
])

it.each(themes)(
  'shows status text of the $preset preset in $mode mode with a contrast of at least 4.5',
  ({ preset, mode }) => {
    document.documentElement.className = mode
    document.body.dataset.themePreset = preset

    for (const status of ['success', 'warning', 'info'] as const) {
      const text = resolveColor(`var(--${status})`)
      const popover = resolveColor('var(--popover)')
      const card = resolveColor('var(--card)')
      const surfaces = {
        background: resolveColor('var(--background)'),
        card,
        popover,
        muted: resolveColor('var(--muted)'),
        'tinted card': mix(text, TINT, card),
        toast: mix(text, TOAST_TINT[status], popover),
      }
      for (const [surface, color] of Object.entries(surfaces)) {
        expect(
          contrast(text, color),
          `${status} on ${surface}`
        ).toBeGreaterThanOrEqual(4.5)
      }
    }
  }
)
