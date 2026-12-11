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
import type { SiteModelGroup, SiteModelName } from '../types'

/**
 * Site names pasted as text: split on new lines, commas, full-width commas
 * and semicolons; trimmed, empty parts dropped, duplicates dropped in
 * order.
 */
export function parsePastedNames(text: string): string[] {
  const names: string[] = []
  const seen = new Set<string>()
  for (const part of text.split(/[\r\n,，;；]+/)) {
    const name = part.trim()
    if (name === '' || seen.has(name)) continue
    seen.add(name)
    names.push(name)
  }
  return names
}

/** The key of a group: its real model, or a fixed key for undetected names. */
export function groupKey(group: SiteModelGroup) {
  return group.real_model === '' ? '\u0000undetected' : group.real_model
}

/** Whether a name can be added: auditable and not added yet. */
export function selectableName(name: SiteModelName) {
  return name.auditable && name.target == null
}

/**
 * The groups with the names matching query (case-insensitive substring of
 * the name or its group's real model); groups without a match are left
 * out.
 */
export function filterGroups(
  groups: SiteModelGroup[],
  query: string
): SiteModelGroup[] {
  const needle = query.trim().toLowerCase()
  if (needle === '') return groups
  const filtered: SiteModelGroup[] = []
  for (const group of groups) {
    if (group.real_model.toLowerCase().includes(needle)) {
      filtered.push(group)
      continue
    }
    const names = group.names.filter((name) =>
      name.name.toLowerCase().includes(needle)
    )
    if (names.length > 0) filtered.push({ ...group, names })
  }
  return filtered
}

export type PickerRow =
  | { kind: 'group'; key: string; group: SiteModelGroup }
  | { kind: 'name'; key: string; group: SiteModelGroup; name: SiteModelName }

/** The rows of the virtualized list: each group header, then its names unless collapsed. */
export function flattenRows(
  groups: SiteModelGroup[],
  collapsed: ReadonlySet<string>
): PickerRow[] {
  const rows: PickerRow[] = []
  for (const group of groups) {
    const key = groupKey(group)
    rows.push({ kind: 'group', key: `g:${key}`, group })
    if (collapsed.has(key)) continue
    for (const name of group.names) {
      rows.push({ kind: 'name', key: `n:${name.name}`, group, name })
    }
  }
  return rows
}

export type GroupSelection = 'all' | 'some' | 'none'

/** How many of a group's selectable names are selected. */
export function groupSelection(
  group: SiteModelGroup,
  selected: ReadonlySet<string>
): GroupSelection {
  const names = group.names.filter(selectableName)
  const count = names.filter((name) => selected.has(name.name)).length
  if (count === 0) return 'none'
  return count === names.length ? 'all' : 'some'
}

/**
 * The selection after clicking a group's box: every selectable name of the
 * group when not all of them were selected, else none of them.
 */
export function toggleGroup(
  selected: string[],
  group: SiteModelGroup
): string[] {
  const names = group.names.filter(selectableName).map((name) => name.name)
  const current = new Set(selected)
  if (names.every((name) => current.has(name))) {
    const remove = new Set(names)
    return selected.filter((name) => !remove.has(name))
  }
  return [...selected, ...names.filter((name) => !current.has(name))]
}

/** Every selectable name of the groups, in order. */
export function namesNotYetAdded(groups: SiteModelGroup[]): string[] {
  return groups.flatMap((group) =>
    group.names.filter(selectableName).map((name) => name.name)
  )
}
