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

/** What a model had before a save. */
export type PreviousPrice = Pick<
  ModelPricingEntry,
  'configured' | 'effective' | 'version'
>

function samePrice(a: PricingValues = {}, b: PricingValues = {}): boolean {
  return PRICING_KEYS.every((key) =>
    key === 'billing_setting.plugin_billing_expr'
      ? pluginExpressionsEqual(a[key], b[key])
      : a[key] === b[key]
  )
}

/** The versions of all models; one without a price has the empty version. */
export function pricingVersions(
  config: ModelPricingConfig
): (name: string) => string {
  const versions = new Map(
    config.entries.map((entry) => [entry.model_name, entry.version])
  )
  return (name) => versions.get(name) ?? config.empty_version
}

/** Whether both lists hold the same models with the same prices. */
export function sameModelPricing(
  first: ModelPricingConfig,
  second: ModelPricingConfig
): boolean {
  const versions = new Map(
    first.entries.map((entry) => [entry.model_name, entry.version])
  )
  return (
    first.entries.length === second.entries.length &&
    second.entries.every(
      (entry) => versions.get(entry.model_name) === entry.version
    ) &&
    JSON.stringify(first.problems) === JSON.stringify(second.problems)
  )
}

/**
 * What a save of these models replaced: the former price of each one that has
 * another price now. Without `now`, that is any of them.
 */
export function replacedPrices(
  names: string[],
  before: ModelPricingConfig,
  now: ModelPricingConfig | null
): Map<string, PreviousPrice> {
  const entries = new Map(
    before.entries.map((entry) => [entry.model_name, entry])
  )
  const unpriced = {
    configured: {},
    effective: {},
    version: before.empty_version,
  }
  const versionNow = now && pricingVersions(now)
  return new Map(
    names
      .map((name) => [name, entries.get(name) ?? unpriced] as const)
      .filter(([name, price]) => versionNow?.(name) !== price.version)
  )
}

/**
 * Puts unsaved price changes onto prices that were loaded again. A model whose
 * saved price changed meanwhile keeps that price, and is named in `dropped`
 * when the draft wanted another one. `own` are models this page changed itself:
 * they keep the draft, and those without one that get another price are named
 * in `late`.
 */
export function carryPriceDraft(props: {
  before: ModelPricingConfig
  /** The options the draft started from. */
  saved: PricingOptions
  draft: PricingOptions
  now: ModelPricingConfig
  own: ReadonlySet<string>
}): { draft: PricingOptions; dropped: string[]; late: string[] } {
  const versionNow = pricingVersions(props.now)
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
    if (versionNow(name) === change.expected_version || props.own.has(name)) {
      kept.set(name, {
        'billing_setting.plugin_billing_expr': {},
        ...wanted.get(name),
      })
    } else if (!samePrice(wanted.get(name), current.get(name))) {
      dropped.push(name)
    }
  }
  const late = [...props.own].filter(
    (name) => !kept.has(name) && !samePrice(wanted.get(name), current.get(name))
  )
  return { draft: applyModelPrices(props.now.options, kept), dropped, late }
}
