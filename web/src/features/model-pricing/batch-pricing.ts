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
import { compileBillingExpression } from '@/features/pricing/lib/billing-expression/parser'
import {
  parseVisualBillingDocument,
  serializeVisualBillingDocument,
} from '@/features/pricing/lib/billing-expression/visual'
import { isNovelAIModel } from '@/features/pricing/lib/model-helpers'
import { roundPrice } from '@/features/system-settings/models/pricing-format'
import { mapSyncPriceAmounts } from '@/features/system-settings/models/upstream-price-adjustment'

import type { ModelPricingEntry } from './api'
import {
  modelPricingQuotaType,
  PRICING_KEYS,
  type PricingValues,
} from './pricing'

export type BatchTokenPrices = {
  input: number
  output: number
  /** Absent: cached tokens cost the input price. 0 makes them free. */
  cacheRead?: number
  cacheWrite?: number
}

/** One way to change many model prices at once. Every amount is in USD. */
export type BatchPriceEdit =
  | ({ kind: 'token' } & BatchTokenPrices)
  | { kind: 'request'; price: number }
  | { kind: 'multiply'; factor: number }
  | { kind: 'copy'; price: PricingValues }

/** What an administrator should know first; each text is a translation key. */
export const BATCH_PRICING_NOTICES = {
  draftReplaced:
    '{{count}} models already have an unsaved change. It will be replaced.',
  draftIgnored:
    '{{count}} models already have an unsaved change. It will be replaced, and the new price starts from the saved price.',
  rulesLost: '{{count}} models lose their tiers, time rules or request rules.',
  toRequest: '{{count}} models change from per-token to per-call billing.',
  toToken: '{{count}} models change from per-call to per-token billing.',
  mediaPricesLost:
    '{{count}} models lose their own image or audio prices. These tokens then cost the input or output price.',
  cachePricesLost:
    '{{count}} models lose a cache price. Those cached tokens then cost the input price.',
  builtinFixed:
    '{{count}} models follow the built-in price now. The new price is fixed and no longer follows updates.',
  outputForced:
    '{{count}} models are charged an output price fixed by their name, not the one in this list. Use Same price to set your own.',
  audioKept:
    '{{count}} models have a fixed audio input price, which the factor does not change.',
  novelAI:
    '{{count}} models are priced by the NovelAI price table. Their own price is not used while the table is on.',
} as const
export type BatchPricingNotice = keyof typeof BATCH_PRICING_NOTICES

type SkipReason = { reason: string; values?: Record<string, string> }
type SkippedModel = { name: string } & SkipReason

export type BatchPricingPlan = {
  /** The complete new price of every model that changes. */
  changes: Map<string, PricingValues>
  /** Models whose draft already has the new price. */
  unchanged: string[]
  /** Reasons are translation keys. */
  skipped: SkippedModel[]
  notices: Partial<Record<BatchPricingNotice, string[]>>
}

export type BatchPricingContext = {
  saved: ReadonlyMap<string, PricingValues>
  draft: ReadonlyMap<string, PricingValues>
  entries: ReadonlyMap<string, ModelPricingEntry>
  /** Models known to be priced by task usage from elsewhere than their entry. */
  taskModels: ReadonlySet<string>
  novelAIPricing: boolean
}

/**
 * The expression of one token price for every request. It charges exactly these
 * prices, while the billing engine replaces the output ratio of many model
 * names. An explicit 0 stays; an absent cache price is left out.
 */
export function tokenPriceExpression(prices: BatchTokenPrices): string | null {
  const terms = [
    ['p', prices.input],
    ['c', prices.output],
    ['cr', prices.cacheRead],
    ['cc', prices.cacheWrite],
  ] as const
  const result = serializeVisualBillingDocument({
    source: 'tier("base", p * 0)',
    root: {
      id: 'base',
      kind: 'tier',
      label: 'base',
      billingUnit: 'token',
      fixedPrice: '',
      prices: terms.flatMap(([variable, value]) =>
        value === undefined ? [] : [{ variable, value: String(value) }]
      ),
    },
  })
  return result.ok ? result.source : null
}

/**
 * The price another model gets when this one is copied, or null while it still
 * has old token ratios: the billing engine forces output ratios by model name,
 * so those must be converted to an expression first.
 */
export function copiedModelPrice(values: PricingValues): PricingValues | null {
  const expression = values['billing_setting.billing_expr']
  if (values['billing_setting.billing_mode'] === 'tiered_expr' && expression) {
    // A plain per-call expression charges an image request once, however many
    // images it makes. The per-call price it stands for charges every image.
    const document = parseVisualBillingDocument(String(expression))
    if (
      document?.root.kind === 'tier' &&
      document.root.billingUnit === 'request' &&
      !document.imageCount
    ) {
      return requestPrice(Number(document.root.fixedPrice))
    }
    return expressionPrice(String(expression))
  }
  if (values.ModelPrice !== undefined) {
    return requestPrice(Number(values.ModelPrice))
  }
  return null
}

export function expressionPrice(expression: string): PricingValues {
  return {
    'billing_setting.billing_mode': 'tiered_expr',
    'billing_setting.billing_expr': expression,
  }
}

function requestPrice(price: number): PricingValues {
  return { 'billing_setting.billing_mode': 'ratio', ModelPrice: price }
}

/** Whether requests to this model find any price of its own or built in. */
export function hasModelPrice(values?: PricingValues): boolean {
  if (!values) return false
  if (values['billing_setting.billing_mode'] === 'tiered_expr') {
    return Boolean(values['billing_setting.billing_expr'])
  }
  return values.ModelPrice !== undefined || values.ModelRatio !== undefined
}

/**
 * The name whose old ratios and per-call price the billing engine charges for
 * a model. Mirrors FormatMatchingModelName in setting/ratio_setting: a few
 * families share one "-*" row. Expressions are never shared; the engine looks
 * them up under the exact model name.
 */
function sharedPriceName(name: string): string {
  const gizmo = /^gpt-4o?-gizmo/.exec(name)?.[0]
  if (gizmo) return `${gizmo}-*`
  const gemini = /^gemini-2\.5-(?:flash-lite|flash|pro)/.exec(name)?.[0]
  return gemini && name.includes('-thinking-') ? `${gemini}-thinking-*` : name
}

/**
 * Why the billing engine would never charge this price of a model, or null. It
 * would be shown and saved while requests cost something else or are refused.
 */
function ignoredPriceReason(
  name: string,
  price: PricingValues
): SkipReason | null {
  const expression = price['billing_setting.billing_mode'] === 'tiered_expr'
  if (name.startsWith('mj_') || name === 'swap_face') {
    return expression || price.ModelPrice === undefined
      ? { reason: 'Midjourney models are charged only by a price per call.' }
      : null
  }
  if (expression) {
    return name.endsWith('-*')
      ? {
          reason:
            'This row stands for several models. The server reads only a price per call or old ratios from it, so a price per token or an expression would not count.',
        }
      : null
  }
  const shared = sharedPriceName(name)
  return shared === name
    ? null
    : {
        reason:
          'The server charges this model the price of the row {{name}}. Change that row, or set a price per token here.',
        values: { name: shared },
      }
}

/** Task models charge usage a plugin reports, such as seconds or images. */
export function isTaskPricedModel(
  name: string,
  context: Pick<BatchPricingContext, 'saved' | 'entries' | 'taskModels'>
): boolean {
  const entry = context.entries.get(name)
  if (
    context.taskModels.has(name) ||
    Object.keys(entry?.usage_schema ?? {}).length > 0 ||
    Boolean(entry?.plugin_variants?.length)
  ) {
    return true
  }
  const compiled = compileBillingExpression(
    String(context.saved.get(name)?.['billing_setting.billing_expr'] ?? '')
  )
  return compiled.status === 'ready' && compiled.functions.has('u')
}

/**
 * Works out what an edit does to each model without changing anything. A
 * factor always starts from the saved price, so applying it twice does not
 * compound.
 */
export function planBatchPricing(
  edits: Iterable<readonly [string, BatchPriceEdit]>,
  context: BatchPricingContext
): BatchPricingPlan {
  const plan: BatchPricingPlan = {
    changes: new Map(),
    unchanged: [],
    skipped: [],
    notices: {},
  }
  for (const [name, edit] of edits) {
    let next = editedPrice(name, edit, context)
    if ('price' in next) {
      next = ignoredPriceReason(name, next.price) ?? next
    }
    if ('reason' in next) {
      plan.skipped.push({ name, ...next })
      continue
    }
    const draft = context.draft.get(name)
    if (activePrice(next.price) === activePrice(draft)) {
      plan.unchanged.push(name)
      continue
    }
    plan.changes.set(name, next.price)
    const notices = priceNotices(name, edit, next.price, context)
    if (activePrice(context.saved.get(name)) !== activePrice(draft)) {
      notices.unshift(
        edit.kind === 'multiply' ? 'draftIgnored' : 'draftReplaced'
      )
    }
    for (const notice of notices) {
      plan.notices[notice] ??= []
      plan.notices[notice].push(name)
    }
  }
  return plan
}

function editedPrice(
  name: string,
  edit: BatchPriceEdit,
  context: BatchPricingContext
): { price: PricingValues } | SkipReason {
  if (edit.kind === 'multiply') {
    return multipliedPrice(context.saved.get(name), edit.factor)
  }
  if (isTaskPricedModel(name, context)) {
    return {
      reason: 'Task models are priced by usage. Set their price in the editor.',
    }
  }
  const invalid = { reason: 'Enter a finite, non-negative price.' }
  if (edit.kind === 'copy') return { price: edit.price }
  if (edit.kind === 'request') {
    return Number.isFinite(edit.price) && edit.price >= 0
      ? { price: requestPrice(edit.price) }
      : invalid
  }
  const expression = tokenPriceExpression(edit)
  return expression === null ? invalid : { price: expressionPrice(expression) }
}

function multipliedPrice(
  saved: PricingValues | undefined,
  factor: number
): { price: PricingValues } | SkipReason {
  const providerPrices = saved?.['billing_setting.plugin_billing_expr']
  if (Object.keys(providerPrices ?? {}).length > 0) {
    return {
      reason: 'Its providers have their own prices. Change them in the editor.',
    }
  }
  if (!saved || !hasModelPrice(saved)) {
    return { reason: 'There is no saved price to multiply.' }
  }
  const scaled = mapSyncPriceAmounts(
    {
      billing_mode: saved['billing_setting.billing_mode'],
      billing_expr: saved['billing_setting.billing_expr'],
      model_price: saved.ModelPrice,
      model_ratio: saved.ModelRatio,
    },
    (amount) => {
      const price = roundPrice(amount * factor)
      const valid =
        Number.isFinite(price) && price >= 0 && (price > 0 || amount === 0)
      return valid ? price : null
    }
  )
  if (scaled.error !== undefined) {
    const outOfRange = 'The adjusted price is outside the supported range.'
    return {
      reason:
        scaled.error === outOfRange
          ? outOfRange
          : 'This price uses a formula that a factor cannot change. Edit it in the editor.',
    }
  }
  const price = { ...saved }
  if (saved['billing_setting.billing_mode'] === 'tiered_expr') {
    price['billing_setting.billing_expr'] = scaled.values.billing_expr
  } else if (saved.ModelPrice !== undefined) {
    price.ModelPrice = scaled.values.model_price
  } else {
    price.ModelRatio = scaled.values.model_ratio
  }
  return { price }
}

// The part of a stored price that is charged. Old ratios kept next to an
// expression, or token ratios next to a per-call price, are not.
function activePrice(values?: PricingValues): string {
  if (!values || !hasModelPrice(values)) return ''
  if (values['billing_setting.billing_mode'] === 'tiered_expr') {
    return `expression ${values['billing_setting.billing_expr']}`
  }
  if (values.ModelPrice !== undefined) return `request ${values.ModelPrice}`
  return `token ${PRICING_KEYS.filter((key) => !key.includes('.'))
    .map((key) => values[key] ?? '')
    .join(' ')}`
}

function priceNotices(
  name: string,
  edit: BatchPriceEdit,
  price: PricingValues,
  context: BatchPricingContext
): BatchPricingNotice[] {
  const notices: BatchPricingNotice[] = []
  if (context.novelAIPricing && isNovelAIModel(name)) notices.push('novelAI')
  const saved = context.saved.get(name)
  if (!saved || !hasModelPrice(saved)) return notices
  const entry = context.entries.get(name)
  if (
    entry &&
    saved['billing_setting.billing_mode'] === 'tiered_expr' &&
    entry.configured['billing_setting.billing_expr'] === undefined
  ) {
    notices.push('builtinFixed')
  }
  const before = separatePrices(saved, entry)
  if (edit.kind === 'multiply') {
    if (before.has('audio') && fixedAudioInputPrice(saved, entry)) {
      notices.push('audioKept')
    }
    if (hasForcedOutputPrice(saved, entry)) notices.push('outputForced')
    return notices
  }
  if (saved['billing_setting.billing_mode'] === 'tiered_expr') {
    const document = parseVisualBillingDocument(
      String(saved['billing_setting.billing_expr'])
    )
    if (document?.root.kind !== 'tier') notices.push('rulesLost')
  }
  const wasRequest = modelPricingQuotaType(saved) === 1
  const isRequest = modelPricingQuotaType(price) === 1
  if (wasRequest !== isRequest) {
    notices.push(isRequest ? 'toRequest' : 'toToken')
  }
  if (isRequest) return notices
  const after = separatePrices(price)
  if (['image', 'audio'].some((kind) => before.has(kind) && !after.has(kind))) {
    notices.push('mediaPricesLost')
  }
  if (
    ['cacheRead', 'cacheWrite'].some(
      (kind) => before.has(kind) && !after.has(kind)
    )
  ) {
    notices.push('cachePricesLost')
  }
  return notices
}

// The billing engine replaces the configured output ratio of some model names;
// price lists show the configured one.
function hasForcedOutputPrice(
  values: PricingValues,
  entry?: ModelPricingEntry
): boolean {
  return (
    values['billing_setting.billing_mode'] !== 'tiered_expr' &&
    values.ModelPrice === undefined &&
    values.CompletionRatio !== undefined &&
    entry?.effective.CompletionRatio !== undefined &&
    entry.effective.CompletionRatio !== values.CompletionRatio
  )
}

// Gemini audio input has a USD price of its own that no ratio changes while
// the model keeps its old ratios.
function fixedAudioInputPrice(
  values: PricingValues,
  entry?: ModelPricingEntry
): boolean {
  return (
    values['billing_setting.billing_mode'] !== 'tiered_expr' &&
    values.ModelPrice === undefined &&
    entry?.billing_details?.audio_input_price !== undefined &&
    entry.billing_details.audio_output_price === undefined
  )
}

// Token categories with a price other than the input or output price.
function separatePrices(
  values: PricingValues,
  entry?: ModelPricingEntry
): Set<string> {
  const kinds = new Set<string>()
  if (values['billing_setting.billing_mode'] === 'tiered_expr') {
    const compiled = compileBillingExpression(
      String(values['billing_setting.billing_expr'])
    )
    if (compiled.status !== 'ready') return kinds
    for (const variable of compiled.variables) {
      if (variable.startsWith('img')) kinds.add('image')
      if (variable === 'ai' || variable === 'ao') kinds.add('audio')
      if (variable === 'cr') kinds.add('cacheRead')
      if (variable.startsWith('cc')) kinds.add('cacheWrite')
    }
    return kinds
  }
  if (values.ModelPrice !== undefined) return kinds
  if ((values.ImageRatio ?? 1) !== 1) kinds.add('image')
  if ((values.CacheRatio ?? 1) !== 1) kinds.add('cacheRead')
  if (values.CreateCacheRatio !== undefined) kinds.add('cacheWrite')
  if (
    values.AudioRatio !== undefined ||
    values.AudioCompletionRatio !== undefined ||
    fixedAudioInputPrice(values, entry)
  ) {
    kinds.add('audio')
  }
  return kinds
}
