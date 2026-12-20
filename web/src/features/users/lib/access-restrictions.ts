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
import type { UserAccessRestrictions } from '../types'

// The server (model.MatchDeniedModel) runs the same matcher against the same
// vector table; keep the two in step.

/**
 * Lower-cases A-Z only. Go and JavaScript lower-case some other letters
 * differently, so every other character compares exactly in both.
 */
function foldAsciiCase(value: string): string {
  return value.replaceAll(/[A-Z]/g, (letter) => letter.toLowerCase())
}

/** Whole-name match where `*` is any run of characters (including none). */
function matchesWildcard(pattern: string, name: string): boolean {
  let p = 0
  let n = 0
  let star = -1
  let mark = 0
  while (n < name.length) {
    if (p < pattern.length && pattern[p] === '*') {
      star = p
      mark = n
      p++
    } else if (p < pattern.length && pattern[p] === name[n]) {
      p++
      n++
    } else if (star >= 0) {
      p = star + 1
      mark++
      n = mark
    } else {
      return false
    }
  }
  while (p < pattern.length && pattern[p] === '*') p++
  return p === pattern.length
}

/**
 * The first rule (in list order) that denies `modelName`, or null. A rule
 * without `*` matches as a substring; a rule with `*` matches the whole name.
 * Empty rules are skipped and an empty name is never denied.
 */
export function matchDeniedModel(
  rules: readonly string[],
  modelName: string
): string | null {
  if (modelName === '') return null
  const name = foldAsciiCase(modelName)
  for (const rule of rules) {
    if (rule === '') continue
    const pattern = foldAsciiCase(rule)
    const denied = pattern.includes('*')
      ? matchesWildcard(pattern, name)
      : name.includes(pattern)
    if (denied) return rule
  }
  return null
}

/** Whether a rule made only of `*` denies every model. */
export function blocksEveryModel(rules: readonly string[]): boolean {
  return rules.some((rule) => /^\*+$/.test(rule))
}

/** Whether the user has at least one denied group or model rule. */
export function isUserRestricted(
  restrictions?: UserAccessRestrictions
): boolean {
  if (!restrictions) return false
  return (
    restrictions.denied_groups.length + restrictions.denied_models.length > 0
  )
}

/**
 * What the server returns for a stored value it cannot read: every model is
 * denied until an administrator saves the restrictions again.
 */
export const UNREADABLE_ACCESS_RESTRICTIONS: UserAccessRestrictions = {
  denied_groups: [],
  denied_models: ['*'],
}

/** Whether two sets of restrictions hold the same entries in the same order. */
export function sameAccessRestrictions(
  a: UserAccessRestrictions,
  b: UserAccessRestrictions
): boolean {
  return (
    JSON.stringify(a.denied_groups) === JSON.stringify(b.denied_groups) &&
    JSON.stringify(a.denied_models) === JSON.stringify(b.denied_models)
  )
}
