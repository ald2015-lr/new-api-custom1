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
import type { TFunction } from 'i18next'

import type { StatusVariant } from '@/components/status-badge'

import {
  DETECTED_MODELS,
  QUICK_CHECK_FAMILIES,
  QUICK_CHECK_STATUSES,
  QUICK_CHECK_VERDICTS,
  codeLabel,
  codeVariant,
} from '../constants'
import type { QuickCheckBrief, QuickCheckEstimate } from '../types'
import { raisedCap } from './registration'

/** Verdicts that point at another model than the name claims. */
const OTHER_VERDICTS = new Set([
  'other_family',
  'other_generation',
  'other_submodel',
  'named_other',
])

/**
 * The badge colour of a finished quick check: a strong finding is
 * destructive, a weak other-model reading a warning, a consistent reading
 * success (never proof: the probe texts are public), no reading muted.
 */
function verdictTone(verdict: string, strength: string): StatusVariant {
  if (strength === 'strong') return 'danger'
  if (OTHER_VERDICTS.has(verdict)) return 'warning'
  if (verdict === 'consistent') return 'success'
  return 'neutral'
}

/** A check's chip: its verdict once it succeeded, else its status. */
export function quickCheckChip(
  t: TFunction,
  check: QuickCheckBrief
): { label: string; variant: StatusVariant } {
  if (check.status !== 'succeeded') {
    return {
      label: codeLabel(t, QUICK_CHECK_STATUSES, check.status),
      variant: codeVariant(QUICK_CHECK_STATUSES, check.status),
    }
  }
  return {
    label: codeLabel(t, QUICK_CHECK_VERDICTS, check.verdict),
    variant: verdictTone(check.verdict, check.strength),
  }
}

/**
 * What a check detected, for display: a display code's label, a named
 * model id as is, else the family's label; '' when nothing was detected.
 */
export function detectedText(
  t: TFunction,
  check: { detected_model: string; detected_family: string }
) {
  if (check.detected_model) {
    return codeLabel(t, DETECTED_MODELS, check.detected_model)
  }
  if (check.detected_family) {
    return codeLabel(t, QUICK_CHECK_FAMILIES, check.detected_family)
  }
  return ''
}

/** What the name claims: its model, else its family's label. */
export function claimText(
  t: TFunction,
  check: { claimed_model: string; claimed_family: string }
) {
  if (check.claimed_model) return check.claimed_model
  return check.claimed_family
    ? codeLabel(t, QUICK_CHECK_FAMILIES, check.claimed_family)
    : ''
}

export type ChannelSummary = {
  total: number
  /** Finished checks per verdict, in the verdict table's order. */
  counts: { verdict: string; count: number }[]
}

/** The per-channel results of a name, counted by verdict. */
export function channelSummary(briefs: QuickCheckBrief[]): ChannelSummary {
  const byVerdict = new Map<string, number>()
  for (const brief of briefs) {
    const verdict = brief.status === 'succeeded' ? brief.verdict : brief.status
    byVerdict.set(verdict, (byVerdict.get(verdict) ?? 0) + 1)
  }
  const order = [
    ...Object.keys(QUICK_CHECK_VERDICTS),
    ...Object.keys(QUICK_CHECK_STATUSES),
  ]
  const counts = [...byVerdict.entries()]
    .map(([verdict, count]) => ({ verdict, count }))
    .sort((a, b) => order.indexOf(a.verdict) - order.indexOf(b.verdict))
  return { total: briefs.length, counts }
}

/**
 * One estimate of several partial ones (a request too large for one call):
 * items and totals summed, today's budget and the account read from the
 * first part, whether the sum fits and the account covers it recomputed.
 */
export function mergeEstimates(
  parts: QuickCheckEstimate[]
): QuickCheckEstimate {
  if (parts.length === 1) return parts[0]
  const first = parts[0]
  const total = parts.reduce((sum, part) => sum + part.total_usd, 0)
  const budget = first.budget
  const needed = budget.spent_today_usd + budget.reserved_today_usd + total
  const fits = needed <= budget.cap_usd + 0.005
  const account = first.audit_account
  return {
    items: parts.flatMap((part) => part.items),
    total_requests_max: parts.reduce(
      (sum, part) => sum + part.total_requests_max,
      0
    ),
    total_usd: total,
    unknown_price_names: parts.reduce(
      (sum, part) => sum + part.unknown_price_names,
      0
    ),
    budget,
    fits_today: fits,
    raise_cap_to_usd: fits ? undefined : raisedCap(needed),
    over_cap_names: parts.reduce(
      (sum, part) => sum + (part.over_cap_names ?? 0),
      0
    ),
    audit_account: account
      ? { ...account, covers: account.balance_usd >= total }
      : undefined,
  }
}
