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
import {
  SORT_OPTIONS,
  MODEL_ORDER_SORTS,
  FILTER_ALL,
  QUOTA_TYPES,
  QUOTA_TYPE_VALUES,
  ENDPOINT_TYPES,
  type QuotaTypeOption,
  type SortOption,
} from '../constants'
import type { ModelOrder, PricingModel } from '../types'
import { compileBillingExpression } from './billing-expression/parser'
import { visitExpression } from './billing-expression/types'
import {
  getCardExamplePrice,
  getDynamicPricingSummary,
  hasProviderGroups,
  hasTaskUsageSchema,
  isUnconfiguredTaskUsageModel,
} from './dynamic-price'
import { getDisplayGroupRatio, isTokenBasedModel } from './model-helpers'
import { queryForms } from './model-name-fold'
import type {
  ModelSquareFilterSections,
  ModelSquareIndex,
} from './model-variants'
import { withBasePricing } from './plugin-pricing'
import { calculateTokenPrice } from './price'

// ----------------------------------------------------------------------------
// Filter Utilities
// ----------------------------------------------------------------------------

/**
 * Filter models by search query: a substring of the name, description, tags
 * or vendor. With the Model Square index and its version fold on, a model
 * also matches when a folded form of the query is part of its family key or
 * of its folded name, so either spelling of a version finds both
 * (claude-opus-4-5 and claude-opus-4.5, a dated name typed in the other
 * spelling, a [line] tag in any case).
 */
export function filterBySearch(
  models: PricingModel[],
  query: string,
  index?: ModelSquareIndex
): PricingModel[] {
  if (!query) return models

  const lowerQuery = query.toLowerCase()
  const forms = index?.settings.version_spelling_fold_enabled
    ? queryForms(query)
    : []
  const matchesFolded = (model: PricingModel) => {
    if (forms.length === 0) return false
    const parsed = index?.byName.get(model.model_name)
    return (
      parsed !== undefined &&
      forms.some(
        (form) =>
          parsed.key.includes(form) ||
          parsed.foldedName.includes(form) ||
          parsed.searchText.includes(form)
      )
    )
  }
  return models.filter(
    (m) =>
      m.model_name?.toLowerCase().includes(lowerQuery) ||
      m.description?.toLowerCase().includes(lowerQuery) ||
      m.tags?.toLowerCase().includes(lowerQuery) ||
      m.vendor_name?.toLowerCase().includes(lowerQuery) ||
      matchesFolded(m)
  )
}

/**
 * Filter models by vendor
 */
export function filterByVendor(
  models: PricingModel[],
  vendor: string
): PricingModel[] {
  if (vendor === FILTER_ALL) return models
  return models.filter((m) => m.vendor_name === vendor)
}

/**
 * Filter models by group
 */
export function filterByGroup(
  models: PricingModel[],
  group: string
): PricingModel[] {
  if (group === FILTER_ALL) return models
  return models.filter((m) => m.enable_groups?.includes(group))
}

/** Pricing category of the active configuration, shared by filters and counts. */
export function getModelQuotaType(
  listedModel: PricingModel,
  selectedGroup?: string
): Exclude<QuotaTypeOption, 'all'> | undefined {
  const model = withBasePricing(listedModel, selectedGroup)
  // Task-usage models retain their own category.
  if (model.price_unavailable || hasTaskUsageSchema(model)) {
    return QUOTA_TYPES.TASK
  }

  if (model.billing_mode === 'tiered_expr' && model.billing_expr) {
    const compiled = compileBillingExpression(model.billing_expr)
    if (compiled.status === 'ready') {
      if (!compiled.functions.has('fixed')) return QUOTA_TYPES.TOKEN

      // Only models whose pricing leaves are all fixed count as per-request.
      let hasTokenPricing = false
      visitExpression(compiled.ast, (node) => {
        if (node.kind !== 'call' || node.name !== 'tier') return
        const price = node.args[1]
        if (price.kind !== 'call' || price.name !== 'fixed') {
          hasTokenPricing = true
        }
      })
      return hasTokenPricing ? QUOTA_TYPES.TOKEN : QUOTA_TYPES.REQUEST
    }
  }

  // Preserve legacy classification when the expression cannot be parsed.
  if (model.quota_type === QUOTA_TYPE_VALUES.TOKEN) return QUOTA_TYPES.TOKEN
  if (model.quota_type === QUOTA_TYPE_VALUES.REQUEST) {
    return QUOTA_TYPES.REQUEST
  }
  return undefined
}

/**
 * Filter models by quota type
 */
export function filterByQuotaType(
  models: PricingModel[],
  quotaType: string,
  selectedGroup?: string
): PricingModel[] {
  if (quotaType === QUOTA_TYPES.ALL) return models
  return models.filter(
    (model) => getModelQuotaType(model, selectedGroup) === quotaType
  )
}

/**
 * Filter models by endpoint type
 */
export function filterByEndpointType(
  models: PricingModel[],
  endpointType: string
): PricingModel[] {
  if (endpointType === ENDPOINT_TYPES.ALL) return models
  return models.filter((m) =>
    m.supported_endpoint_types?.includes(endpointType)
  )
}

export type SortPriceKind = 'input' | 'output' | 'request'

export type PriceSort = { kind: SortPriceKind; dir: 1 | -1 }

const PRICE_SORTS: Partial<Record<SortOption, PriceSort>> = {
  [SORT_OPTIONS.INPUT_PRICE_LOW]: { kind: 'input', dir: 1 },
  [SORT_OPTIONS.INPUT_PRICE_HIGH]: { kind: 'input', dir: -1 },
  [SORT_OPTIONS.OUTPUT_PRICE_LOW]: { kind: 'output', dir: 1 },
  [SORT_OPTIONS.OUTPUT_PRICE_HIGH]: { kind: 'output', dir: -1 },
  [SORT_OPTIONS.REQUEST_PRICE_LOW]: { kind: 'request', dir: 1 },
  [SORT_OPTIONS.REQUEST_PRICE_HIGH]: { kind: 'request', dir: -1 },
}

/** Price kind and direction of a sort option; undefined for other sorts. */
export function getPriceSort(sortBy: string): PriceSort | undefined {
  return PRICE_SORTS[sortBy as SortOption]
}

/**
 * USD price shown on the model card: input/output per 1M tokens, request
 * per call (task models use their first usage example). Undefined when the
 * model has no price of that kind.
 */
export function getSortPrice(
  listedModel: PricingModel,
  kind: SortPriceKind,
  selectedGroup?: string
): number | undefined {
  const model = withBasePricing(listedModel, selectedGroup)
  if (model.price_unavailable) return undefined
  const allGroups = !selectedGroup || selectedGroup === FILTER_ALL
  const useProviderGroups = allGroups && hasProviderGroups(model)
  // Provider summaries already include each provider's ratio. A selected
  // group has the same multiplier for all models, so keep its base ordering.
  const ratio =
    allGroups && !useProviderGroups ? getDisplayGroupRatio(model) : 1
  const options = { tokenUnit: 'M' as const, useProviderGroups }
  if (kind === 'request') {
    const example = getCardExamplePrice(model, options)
    if (example) return example.total * ratio
  }
  const summary = getDynamicPricingSummary(model, options)
  if (summary) {
    const field = kind === 'input' ? 'inputPrice' : 'outputPrice'
    const price = summary.entries.find((entry) =>
      kind === 'request'
        ? entry.field === 'fixedPrice' || entry.field === 'modelPrice'
        : entry.field === field && entry.unit === 'token'
    )
    return price && price.value * ratio
  }
  if (kind === 'request') {
    if (isTokenBasedModel(model) || model.model_price === undefined) {
      return undefined
    }
    return model.model_price * ratio
  }
  if (!isTokenBasedModel(model) || isUnconfiguredTaskUsageModel(model)) {
    return undefined
  }
  return calculateTokenPrice(model, kind, ratio)
}

function compareModelNames(a: PricingModel, b: PricingModel): number {
  return (a.model_name || '').localeCompare(b.model_name || '')
}

/**
 * Orders models for the usage sorts of the model square: most used first,
 * equal usage in plain string order like the server's list, and models
 * without usage by name like the rest of the square.
 */
export function compareModelUsage(
  a: { name: string; usage: number },
  b: { name: string; usage: number }
): number {
  if (a.usage !== b.usage) return b.usage - a.usage
  if (a.usage === 0) return a.name.localeCompare(b.name)
  if (a.name === b.name) return 0
  return a.name < b.name ? -1 : 1
}

/**
 * Compare two sort prices in the given direction. A missing price stays last
 * in both directions.
 */
export function compareSortPrices(
  a: number | undefined,
  b: number | undefined,
  dir: PriceSort['dir']
): number {
  if (a === undefined || b === undefined) {
    return Number(a === undefined) - Number(b === undefined)
  }
  return dir * (a - b)
}

/**
 * Sort models by specified option
 */
export function sortModels(
  models: PricingModel[],
  sortBy: string,
  modelOrder?: ModelOrder,
  selectedGroup?: string
): PricingModel[] {
  const sorted = [...models]

  const priceSort = getPriceSort(sortBy)
  if (priceSort) {
    // Extracting the price parses the billing expression, so compute once
    const price = new Map(
      sorted.map((m) => [m, getSortPrice(m, priceSort.kind, selectedGroup)])
    )
    sorted.sort((a, b) =>
      compareSortPrices(price.get(a), price.get(b), priceSort.dir)
    )
    return sorted
  }

  if (MODEL_ORDER_SORTS.has(sortBy)) {
    // Models missing from the order follow it by name
    const order = modelOrder?.[sortBy as keyof ModelOrder] ?? []
    const rank = new Map(order.map((name, index) => [name, index]))
    sorted.sort(
      (a, b) =>
        (rank.get(a.model_name) ?? order.length) -
          (rank.get(b.model_name) ?? order.length) || compareModelNames(a, b)
    )
    return sorted
  }

  switch (sortBy) {
    case SORT_OPTIONS.NAME:
      sorted.sort(compareModelNames)
      break
  }

  return sorted
}

export type FilterValues = {
  group: string
  vendor: string
  tag: string
  quotaType: string
  endpointType: string
}

/**
 * The filters that apply: a section the Model Square hides is not applied, so
 * a stale URL parameter or a value chosen before an admin hid the section is
 * ignored (the value itself is kept).
 */
export function effectiveFilterValues(
  state: Partial<FilterValues>,
  sections: ModelSquareFilterSections
): FilterValues {
  return {
    group: sections.groups ? state.group || FILTER_ALL : FILTER_ALL,
    vendor: sections.vendors ? state.vendor || FILTER_ALL : FILTER_ALL,
    tag: sections.tags ? state.tag || FILTER_ALL : FILTER_ALL,
    quotaType: sections.quota_types
      ? state.quotaType || QUOTA_TYPES.ALL
      : QUOTA_TYPES.ALL,
    endpointType: sections.endpoint_types
      ? state.endpointType || ENDPOINT_TYPES.ALL
      : ENDPOINT_TYPES.ALL,
  }
}

/**
 * Apply all filters and sorting to models. The index (Model Square grouping
 * on) lets the search match folded spellings.
 */
export function filterAndSortModels(
  models: PricingModel[],
  filters: {
    search: string
    vendor: string
    group: string
    quotaType: string
    endpointType: string
    tag: string
    sortBy: string
    modelOrder?: ModelOrder
  },
  index?: ModelSquareIndex
): PricingModel[] {
  let result = filterBySearch(models, filters.search, index)
  result = filterByVendor(result, filters.vendor)
  result = filterByGroup(result, filters.group)
  result = filterByQuotaType(result, filters.quotaType, filters.group)
  result = filterByEndpointType(result, filters.endpointType)
  result = filterByTag(result, filters.tag)
  result = sortModels(result, filters.sortBy, filters.modelOrder, filters.group)

  return result
}

/**
 * Parse tags from comma-separated string
 */
export function parseTags(tagsString?: string): string[] {
  if (!tagsString) return []
  return tagsString
    .split(/[,;|\s]+/)
    .map((t) => t.trim())
    .filter(Boolean)
}

/**
 * Extract all unique tags from models
 */
export function extractAllTags(models: PricingModel[]): string[] {
  const tagSet = new Set<string>()

  models.forEach((model) => {
    if (model.tags) {
      const tags = parseTags(model.tags)
      tags.forEach((tag) => {
        tagSet.add(tag.toLowerCase())
      })
    }
  })

  return [...tagSet].sort((a, b) => a.localeCompare(b))
}

/**
 * Filter models by tag
 */
export function filterByTag(
  models: PricingModel[],
  tag: string
): PricingModel[] {
  if (tag === FILTER_ALL) return models

  const tagLower = tag.toLowerCase()
  return models.filter((m) => {
    if (!m.tags) return false
    const modelTags = parseTags(m.tags).map((t) => t.toLowerCase())
    return modelTags.includes(tagLower)
  })
}
