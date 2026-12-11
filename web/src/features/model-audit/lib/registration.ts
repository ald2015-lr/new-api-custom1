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
import type { AuditTarget, RegistrationPlan } from '../types'
import { effectiveBaselineKey } from './status-rows'
import { geminiNameValid } from './target-form'

/** The site names whose effective baseline key is modelKey. */
export function namesSharingKey(targets: AuditTarget[], modelKey: string) {
  return targets
    .filter((target) => effectiveBaselineKey(target) === modelKey)
    .map((target) => target.public_name)
}

/** Default of "How many site names will use this model?": at least 1. */
export function defaultNamesCount(targets: AuditTarget[], modelKey: string) {
  return Math.max(1, namesSharingKey(targets, modelKey).length)
}

/**
 * FC questions for the names count: two FC batches for one name, three for
 * two or more (an e2e audit draws two eligible batches per layer), where q
 * is the method's FC batch size from the plan.
 */
export function fcQuestionsFor(namesCount: number, questionsPerBatch: number) {
  return (namesCount > 1 ? 3 : 2) * questionsPerBatch
}

/** Why "Start registration" is disabled for plan, if it is. */
export function registrationBlockers(plan: RegistrationPlan) {
  return {
    tooFewFCBatches: plan.fc_batches_max < 2,
    overCap: plan.cost_usd > plan.max_usd,
  }
}

/** The cap the "Raise the cap" action plans with: 1.3 times the estimate. */
export function raisedCap(costUsd: number) {
  return Math.ceil(costUsd * 1.3)
}

/** Site names sharing modelKey that the Gemini path cannot carry. */
export function geminiBlockedNames(targets: AuditTarget[], modelKey: string) {
  return namesSharingKey(targets, modelKey).filter(
    (name) => !geminiNameValid(name)
  )
}
