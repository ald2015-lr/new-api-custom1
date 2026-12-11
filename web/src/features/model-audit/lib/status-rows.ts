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
import type { AuditTarget, ModelStatusRow, ProbeBatch } from '../types'

/** The model key whose baseline audits target ('' = its own key). */
export function effectiveBaselineKey(target: {
  model_key: string
  baseline_model_key: string
}) {
  return target.baseline_model_key || target.model_key
}

/**
 * A legacy target is keyed by the real model under another public name
 * and shares no baseline key: it can be switched to per-name keying.
 */
export function isLegacyTarget(target: AuditTarget) {
  return target.model_key !== target.public_name && !target.baseline_model_key
}

export type BankLevel = { eligible: number; days: number }
export type BankLevels = { kbf?: BankLevel; fc?: BankLevel }

function readBankLevel(value: unknown): BankLevel | undefined {
  if (!value || typeof value !== 'object') return undefined
  const level = value as Record<string, unknown>
  if (typeof level.eligible !== 'number' || typeof level.days !== 'number') {
    return undefined
  }
  return { eligible: level.eligible, days: level.days }
}

/** The `bank` member of a status row's notes, null when absent. */
export function parseBankNote(notes: unknown): BankLevels | null {
  if (!notes || typeof notes !== 'object') return null
  const bank = (notes as Record<string, unknown>).bank
  if (!bank || typeof bank !== 'object') return null
  const levels = bank as Record<string, unknown>
  return { kbf: readBankLevel(levels.kbf), fc: readBankLevel(levels.fc) }
}

export type StatusRow = {
  target: AuditTarget
  /** The e2e status row of the target's model key. */
  status: ModelStatusRow | undefined
  baselineKey: string
  /** Site names whose baseline key is this row's, this one included. */
  sharingNames: string[]
  bank: BankLevels | null
}

/** One row per audit target, joined with its e2e status by model key. */
export function buildStatusRows(
  targets: AuditTarget[],
  statuses: ModelStatusRow[]
): StatusRow[] {
  const byKey = new Map<string, ModelStatusRow>()
  for (const status of statuses) {
    if (status.path === 'e2e') byKey.set(status.model_key, status)
  }
  const namesByBaseline = new Map<string, string[]>()
  for (const target of targets) {
    const key = effectiveBaselineKey(target)
    const names = namesByBaseline.get(key)
    if (names) names.push(target.public_name)
    else namesByBaseline.set(key, [target.public_name])
  }
  return targets.map((target) => {
    const status = byKey.get(target.model_key)
    const baselineKey = effectiveBaselineKey(target)
    return {
      target,
      status,
      baselineKey,
      sharingNames: namesByBaseline.get(baselineKey) ?? [],
      bank: status ? parseBankNote(status.notes) : null,
    }
  })
}

/**
 * Whether a low bank is only waiting for its batches to activate: the
 * baseline has committed batches and fewer than two active ones in the KBF
 * or FC layer (activation waits for a Rekor anchor, up to a day).
 */
export function waitsForAnchoring(batches: ProbeBatch[]) {
  const committed = batches.some((batch) => batch.status === 'committed')
  if (!committed) return false
  const active = (layer: string) =>
    batches.filter((b) => b.layer === layer && b.status === 'active').length
  return active('kbf') < 2 || active('fc') < 2
}
