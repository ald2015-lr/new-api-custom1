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
import type { AuditTarget, ProbeBatch } from '../types'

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
