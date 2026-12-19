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
// Stands in for each image until the formatting symbols are stripped, so the
// placeholder text itself is never stripped.
const IMAGE_MARK = '\uE000'

/**
 * Get plain text preview (strip HTML tags and Markdown formatting). Each
 * image (a linked or bare Markdown image, or an `<img>` tag) becomes
 * `imagePlaceholder`.
 */
export function getPreviewText(
  content: string,
  maxLength: number = 60,
  imagePlaceholder: string = ''
): string {
  if (!content) return ''
  const plainText = content
    .replaceAll(/\[!\[[^\]]*\]\([^)]*\)\]\([^)]*\)/g, IMAGE_MARK) // Linked images
    .replaceAll(/!\[[^\]]*\]\([^)]*\)/g, IMAGE_MARK) // Markdown images
    .replaceAll(/<img\b[^>]*>/gi, IMAGE_MARK) // HTML images
    .replaceAll(/<[^>]*>/g, '') // Remove HTML tags
    .replaceAll(/[#*_]/g, '') // Remove Markdown formatting symbols
    .replaceAll(IMAGE_MARK, imagePlaceholder)
    .trim()
  return plainText.length > maxLength
    ? `${plainText.slice(0, maxLength)}...`
    : plainText
}
