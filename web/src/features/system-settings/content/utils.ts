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
export function formatJsonForEditor(value: string, fallback = '[]') {
  const target = value && value.trim() ? value : fallback
  try {
    const parsed = JSON.parse(target)
    return JSON.stringify(parsed, null, 2)
  } catch {
    return target
  }
}

export function normalizeJsonString(value: string, fallback = '[]') {
  const target = value && value.trim() ? value : fallback
  try {
    const parsed = JSON.parse(target)
    return JSON.stringify(parsed)
  } catch {
    return target.trim()
  }
}

export const ANNOUNCEMENT_MAX_LENGTH_DEFAULT = 2000
export const ANNOUNCEMENT_MAX_LENGTH_MIN = 1
export const ANNOUNCEMENT_MAX_LENGTH_MAX = 20000

/**
 * The announcement length limit the server applies: the saved value when it
 * is an integer within the allowed range, otherwise the default.
 */
export function effectiveAnnouncementMaxLength(saved: unknown): number {
  if (
    typeof saved === 'number' &&
    Number.isInteger(saved) &&
    saved >= ANNOUNCEMENT_MAX_LENGTH_MIN &&
    saved <= ANNOUNCEMENT_MAX_LENGTH_MAX
  ) {
    return saved
  }
  return ANNOUNCEMENT_MAX_LENGTH_DEFAULT
}

/**
 * The id the server publishes a saved announcement by: its `id` when that is
 * a positive safe integer, otherwise its 1-based position in the stored list.
 */
export function effectiveAnnouncementId(id: unknown, index: number): number {
  if (typeof id === 'number' && Number.isSafeInteger(id) && id >= 1) return id
  return index + 1
}

/**
 * Gives every stored announcement its effective id. A later item whose id
 * repeats an earlier one gets the next id above the largest, so a save
 * stores unique ids; `renumbered` says whether that happened.
 */
export function assignAnnouncementIds<T extends { id?: unknown }>(
  items: T[]
): { items: Array<T & { id: number }>; renumbered: boolean } {
  const ids = items.map((item, index) =>
    effectiveAnnouncementId(item.id, index)
  )
  let nextId = Math.max(0, ...ids) + 1
  const used = new Set<number>()
  let renumbered = false
  const assigned = items.map((item, index) => {
    let id = ids[index]
    if (used.has(id)) {
      id = nextId
      nextId += 1
      renumbered = true
    }
    used.add(id)
    return { ...item, id }
  })
  return { items: assigned, renumbered }
}

export type AnnouncementType =
  | 'default'
  | 'ongoing'
  | 'success'
  | 'warning'
  | 'error'

export type Announcement = {
  id: number
  content: string
  publishDate: string
  type: AnnouncementType
  extra?: string
}

export type AnnouncementFormValues = Omit<Announcement, 'id'>

export const ANNOUNCEMENT_TYPE_OPTIONS = [
  {
    value: 'default',
    label: 'Default',
    color: 'bg-gray-500',
    badgeVariant: 'neutral',
  },
  {
    value: 'ongoing',
    label: 'Ongoing',
    color: 'bg-blue-500',
    badgeVariant: 'info',
  },
  {
    value: 'success',
    label: 'Success',
    color: 'bg-green-500',
    badgeVariant: 'success',
  },
  {
    value: 'warning',
    label: 'Warning',
    color: 'bg-orange-500',
    badgeVariant: 'warning',
  },
  {
    value: 'error',
    label: 'Error',
    color: 'bg-red-500',
    badgeVariant: 'danger',
  },
] as const
