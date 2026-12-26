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
import { pluginExpressionsEqual } from '@/features/pricing/lib/plugin-pricing'

import {
  buildPricingChanges,
  type ModelPricingChange,
  type ModelPricingConfig,
  type ModelPricingEntry,
} from './api'
import {
  applyModelPrices,
  PRICING_KEYS,
  pricingValuesByModel,
  type PricingOptions,
  type PricingValues,
} from './pricing'

/**
 * A save the server gave no answer to, for example after a proxy timeout: it
 * may have been stored. 'all' is one where the server works out the prices
 * itself, a reset or a conversion of all models.
 */
export type UnansweredSave = ModelPricingChange[] | 'all'

function entriesByName(
  config: ModelPricingConfig
): Map<string, ModelPricingEntry> {
  return new Map(config.entries.map((entry) => [entry.model_name, entry]))
}

function samePrice(a: PricingValues = {}, b: PricingValues = {}): boolean {
  return PRICING_KEYS.every((key) =>
    key === 'billing_setting.plugin_billing_expr'
      ? pluginExpressionsEqual(a[key], b[key])
      : a[key] === b[key]
  )
}

/**
 * The models that have the price an unanswered save gave them, as the prices
 * loaded afterwards show. Empty when it was not stored: a save is all or
 * nothing.
 */
export function modelsStoredBy(
  save: UnansweredSave,
  before: ModelPricingConfig,
  now: ModelPricingConfig
): string[] {
  const entries = entriesByName(now)
  const versionNow = (name: string) =>
    entries.get(name)?.version ?? now.empty_version
  if (save === 'all') {
    return before.entries
      .filter((entry) => versionNow(entry.model_name) !== entry.version)
      .map((entry) => entry.model_name)
  }
  return save
    .filter(
      (change) =>
        versionNow(change.model_name) !== change.expected_version &&
        samePrice(entries.get(change.model_name)?.configured, change.pricing)
    )
    .map((change) => change.model_name)
}

/**
 * Puts unsaved price changes onto prices that were loaded again. A model whose
 * saved price changed meanwhile keeps that price, and is named in `dropped`
 * when the draft wanted another one; `own` are models this page changed itself.
 */
export function carryPriceDraft(props: {
  before: ModelPricingConfig
  /** The options the draft started from. */
  saved: PricingOptions
  draft: PricingOptions
  now: ModelPricingConfig
  own: ReadonlySet<string>
}): { draft: PricingOptions; dropped: string[] } {
  const entries = entriesByName(props.now)
  const wanted = pricingValuesByModel(props.draft)
  const current = pricingValuesByModel(props.now.options)
  const kept = new Map<string, PricingValues>()
  const dropped: string[] = []
  for (const change of buildPricingChanges(
    props.before,
    props.saved,
    props.draft
  )) {
    const name = change.model_name
    const version = entries.get(name)?.version ?? props.now.empty_version
    if (version === change.expected_version || props.own.has(name)) {
      kept.set(name, {
        'billing_setting.plugin_billing_expr': {},
        ...wanted.get(name),
      })
    } else if (!samePrice(wanted.get(name), current.get(name))) {
      dropped.push(name)
    }
  }
  return { draft: applyModelPrices(props.now.options, kept), dropped }
}
