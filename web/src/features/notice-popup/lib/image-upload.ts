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
import { NOTICE_IMAGE_MAX_BYTES } from '../constants'

// The server's limits (controller/notice_popup.go) and the width a resized
// screenshot keeps: wide enough to stay legible on a tall capture.
const MAX_SIDE = 8192
const MAX_PIXELS = 25_000_000
const TARGET_WIDTH = 2048
const MAX_MB = NOTICE_IMAGE_MAX_BYTES / (1024 * 1024)
const SUPPORTED_TYPES = new Set([
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
])

export type NoticeImagePlan =
  | { kind: 'reject'; messageKey: string; params?: Record<string, number> }
  | { kind: 'as-is' }
  | { kind: 'resize'; width: number; height: number }

/** A notice image that cannot be uploaded; `messageKey` is an i18n key. */
export class NoticeImageError extends Error {
  messageKey: string
  params?: Record<string, number>

  constructor(messageKey: string, params?: Record<string, number>) {
    super(messageKey)
    this.name = 'NoticeImageError'
    this.messageKey = messageKey
    this.params = params
  }
}

/**
 * How to upload an image of this type, size in bytes and pixel size. GIFs
 * are never re-encoded (that would lose the animation); the server checks
 * their dimensions.
 */
export function planNoticeImageUpload(input: {
  type: string
  size: number
  width: number
  height: number
}): NoticeImagePlan {
  if (!SUPPORTED_TYPES.has(input.type)) {
    return {
      kind: 'reject',
      messageKey: 'Only PNG, JPEG, GIF and WebP images can be uploaded',
    }
  }
  if (input.type === 'image/gif') {
    if (input.size <= NOTICE_IMAGE_MAX_BYTES) return { kind: 'as-is' }
    return {
      kind: 'reject',
      messageKey: 'Image cannot exceed {{max}} MB',
      params: { max: MAX_MB },
    }
  }
  if (
    input.size <= NOTICE_IMAGE_MAX_BYTES &&
    input.width <= MAX_SIDE &&
    input.height <= MAX_SIDE &&
    input.width * input.height <= MAX_PIXELS
  ) {
    return { kind: 'as-is' }
  }
  const scale = Math.min(
    1,
    TARGET_WIDTH / input.width,
    MAX_SIDE / input.height,
    Math.sqrt(MAX_PIXELS / (input.width * input.height))
  )
  // The epsilon keeps a binding target exact: 9000 * (2048 / 9000) is
  // 2047.99… in floating point.
  return {
    kind: 'resize',
    width: Math.max(1, Math.floor(input.width * scale + 1e-6)),
    height: Math.max(1, Math.floor(input.height * scale + 1e-6)),
  }
}

/**
 * The file to upload for a notice image: the file itself when it fits, or a
 * resized WebP (JPEG where the browser cannot encode WebP). Re-encoding also
 * drops EXIF metadata. Throws NoticeImageError when it cannot be uploaded.
 */
export async function prepareNoticeImage(file: File): Promise<Blob> {
  let bitmap: ImageBitmap | null = null
  try {
    if (SUPPORTED_TYPES.has(file.type) && file.type !== 'image/gif') {
      bitmap = await createImageBitmap(file).catch(() => {
        throw new NoticeImageError('The image could not be read')
      })
    }
    const plan = planNoticeImageUpload({
      type: file.type,
      size: file.size,
      width: bitmap?.width ?? 0,
      height: bitmap?.height ?? 0,
    })
    if (plan.kind === 'reject') {
      throw new NoticeImageError(plan.messageKey, plan.params)
    }
    if (plan.kind === 'as-is' || !bitmap) return file

    const canvas = document.createElement('canvas')
    canvas.width = plan.width
    canvas.height = plan.height
    const context = canvas.getContext('2d')
    if (!context) throw new NoticeImageError('The image could not be read')
    context.drawImage(bitmap, 0, 0, plan.width, plan.height)
    const encode = (type: string, quality: number) =>
      new Promise<Blob | null>((resolve) =>
        canvas.toBlob(resolve, type, quality)
      )

    let blob = await encode('image/webp', 0.9)
    // Older Safari ignores the requested type and returns a PNG.
    const type = blob?.type === 'image/webp' ? 'image/webp' : 'image/jpeg'
    if (type === 'image/jpeg') blob = await encode(type, 0.9)
    if (blob && blob.size > NOTICE_IMAGE_MAX_BYTES) {
      blob = await encode(type, 0.75)
    }
    if (!blob) throw new NoticeImageError('The image could not be read')
    if (blob.size > NOTICE_IMAGE_MAX_BYTES) {
      throw new NoticeImageError(
        'The image is still larger than {{max}} MB after compression',
        { max: MAX_MB }
      )
    }
    return blob
  } finally {
    bitmap?.close()
  }
}
