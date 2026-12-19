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
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import {
  NoticeImageError,
  planNoticeImageUpload,
  prepareNoticeImage,
} from '../lib/image-upload'

const MiB = 1024 * 1024

describe('planNoticeImageUpload', () => {
  test('an SVG is refused as an unsupported type', () => {
    expect(
      planNoticeImageUpload({
        type: 'image/svg+xml',
        size: 1000,
        width: 10,
        height: 10,
      })
    ).toEqual({
      kind: 'reject',
      messageKey: 'Only PNG, JPEG, GIF and WebP images can be uploaded',
    })
  })

  test('a GIF within 2 MiB is uploaded as it is', () => {
    expect(
      planNoticeImageUpload({
        type: 'image/gif',
        size: MiB,
        width: 0,
        height: 0,
      })
    ).toEqual({ kind: 'as-is' })
  })

  test('a GIF over 2 MiB is refused instead of re-encoded', () => {
    expect(
      planNoticeImageUpload({
        type: 'image/gif',
        size: 3 * MiB,
        width: 0,
        height: 0,
      })
    ).toEqual({
      kind: 'reject',
      messageKey: 'Image cannot exceed {{max}} MB',
      params: { max: 2 },
    })
  })

  test('a PNG within every limit is uploaded as it is', () => {
    expect(
      planNoticeImageUpload({
        type: 'image/png',
        size: MiB,
        width: 1200,
        height: 3000,
      })
    ).toEqual({ kind: 'as-is' })
  })

  test.each([
    ['a 3 MiB PNG of 2560x6000', 'image/png', 3 * MiB, 2560, 6000, 2048, 4800],
    ['a wide PNG of 9000x1000', 'image/png', MiB, 9000, 1000, 2048, 227],
    ['a JPEG of 6000x5000', 'image/jpeg', MiB, 6000, 5000, 2048, 1706],
  ])(
    '%s is resized to 2048 pixels wide',
    (_, type, size, width, height, resizedWidth, resizedHeight) => {
      expect(planNoticeImageUpload({ type, size, width, height })).toEqual({
        kind: 'resize',
        width: resizedWidth,
        height: resizedHeight,
      })
    }
  )
})

describe('prepareNoticeImage', () => {
  let encoded: Array<{ type: string; size: number }>
  const toBlobCalls: Array<{ type: string; quality: number }> = []

  beforeEach(() => {
    encoded = []
    toBlobCalls.length = 0
    vi.stubGlobal(
      'createImageBitmap',
      vi.fn(async () => ({ width: 2560, height: 6000, close: vi.fn() }))
    )
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({
      drawImage: vi.fn(),
    } as unknown as CanvasRenderingContext2D)
    vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation(
      (callback, type = 'image/png', quality = 0.92) => {
        toBlobCalls.push({ type, quality: Number(quality) })
        const next = encoded.shift() ?? { type, size: 1000 }
        callback(new Blob([new Uint8Array(next.size)], { type: next.type }))
      }
    )
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  function largePng() {
    return new File([new Uint8Array(3 * MiB)], 'shot.png', {
      type: 'image/png',
    })
  }

  test('an image that needs resizing comes back as WebP', async () => {
    encoded = [{ type: 'image/webp', size: MiB }]

    const blob = await prepareNoticeImage(largePng())

    expect(blob.type).toBe('image/webp')
    expect(toBlobCalls).toEqual([{ type: 'image/webp', quality: 0.9 }])
  })

  test('a browser that cannot encode WebP gets a JPEG instead', async () => {
    encoded = [
      { type: 'image/png', size: MiB },
      { type: 'image/jpeg', size: MiB },
    ]

    const blob = await prepareNoticeImage(largePng())

    expect(blob.type).toBe('image/jpeg')
    expect(toBlobCalls.at(-1)).toEqual({ type: 'image/jpeg', quality: 0.9 })
  })

  test('a result still over 2 MiB after a second, stronger compression is refused', async () => {
    encoded = [
      { type: 'image/webp', size: 3 * MiB },
      { type: 'image/webp', size: 3 * MiB },
    ]

    const error = await prepareNoticeImage(largePng()).catch(
      (reason: unknown) => reason
    )

    expect(error).toBeInstanceOf(NoticeImageError)
    expect(error).toMatchObject({
      messageKey: 'The image is still larger than {{max}} MB after compression',
      params: { max: 2 },
    })
    expect(toBlobCalls).toEqual([
      { type: 'image/webp', quality: 0.9 },
      { type: 'image/webp', quality: 0.75 },
    ])
  })
})
