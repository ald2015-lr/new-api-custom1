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
import type { TopupWindow } from '@/lib/topup-window'

// ----------------------------------------------------------------------------
// Pricing Types
// ----------------------------------------------------------------------------

export type PricingVendor = {
  id: number
  name: string
  icon?: string
  description?: string
}

export type BillingUsageUnit = 'second' | 'count' | 'token' | 'credit'

export type BillingUsageFieldSchema = {
  type?: 'number' | 'boolean'
  unit?: BillingUsageUnit
  maxSeconds?: number
  unitLabel?: string | Record<string, string>
  enum?: string[]
  enumLabels?: Record<string, string | Record<string, string>>
  description?: string | Record<string, string>
}

export type BillingUsageSchema = Record<string, BillingUsageFieldSchema>

export type BillingUsageExample = {
  label: string
  facts: Record<string, string | number>
}

export type BillingPluginVariant = {
  enable_groups?: string[]
  plugin_key: string
  plugin_name: string
  icon?: string
  billing_expr: string
  billing_mode?: 'ratio' | 'tiered_expr'
  billing_usage_schema: BillingUsageSchema
  billing_usage_examples?: BillingUsageExample[]
}

export type PricingModel = {
  billing_plugin_variants?: BillingPluginVariant[]
  billing_plugin_usage_schemas?: Record<string, BillingUsageSchema>
  // Requests outside the plugin variants still pay the model-level price.
  ordinary_pricing?: boolean
  ordinary_pricing_groups?: string[]
  price_unavailable?: boolean
  id: number
  model_name: string
  description?: string
  icon?: string
  vendor_id?: number
  vendor_name?: string
  vendor_icon?: string
  vendor_description?: string
  quota_type: number
  model_ratio: number
  completion_ratio: number
  model_price?: number
  cache_ratio?: number | null
  create_cache_ratio?: number | null
  image_ratio?: number | null
  audio_ratio?: number | null
  audio_completion_ratio?: number | null
  enable_groups: string[]
  tags?: string
  supported_endpoint_types?: string[]
  key?: string
  group_ratio?: Record<string, number>
  /** Billing mode (e.g. "tiered_expr") used to flag dynamic pricing */
  billing_mode?: string
  /** Raw expression describing dynamic / tiered billing */
  billing_expr?: string
  /** Task-plugin usage facts and their billing units. */
  billing_usage_schema?: BillingUsageSchema
  /** Display-only labeled usage vectors for pricing examples. */
  billing_usage_examples?: BillingUsageExample[]
  /** Pricing version returned by backend, useful for cache busting */
  pricing_version?: string
  /**
   * Optional model metadata fields reserved for backend-provided catalog data.
   * Keep them data-driven; do not synthesize display values on the client.
   */
  context_length?: number
  max_output_tokens?: number
  knowledge_cutoff?: string
  release_date?: string
  parameter_count?: string
  input_modalities?: Modality[]
  output_modalities?: Modality[]
  capabilities?: ModelCapability[]
}

/** Input/output modalities supported by a model. */
export type Modality = 'text' | 'image' | 'audio' | 'video' | 'file'

/** Functional capabilities a model exposes. */
export type ModelCapability =
  | 'function_calling'
  | 'streaming'
  | 'vision'
  | 'json_mode'
  | 'structured_output'
  | 'reasoning'
  | 'tools'
  | 'system_prompt'
  | 'web_search'
  | 'code_interpreter'
  | 'caching'
  | 'embeddings'

/** Public requirement of a recharge-gated group. */
export type GroupAccessRequirement = TopupWindow & {
  /** Cumulative top-up required, in top-up units. 0 with whitelist_only. */
  min_topup: number
  whitelist_only: boolean
}

/**
 * The NovelAI price table in USD, before group ratios. The nai-diffusion-*
 * models list the price of one image within the free size; a request is
 * billed by what it generates at these prices.
 */
export type NovelAIPricing = {
  enabled: boolean
  /** One image on V4.5, V4, V3 or Furry. */
  unlimited_image: number
  v5_medium_image: number
  /** One V5 image at up to 23 steps. */
  v5_image: number
  /** One V5 image at 24 to 28 steps. */
  v5_long_image: number
  /** Per reference image, per generated image. */
  precise_reference: number
  upscale: number
  /** Per Anlas of any other work NovelAI charges Anlas for. */
  anlas: number
  /**
   * The lowest group ratio a NovelAI bill applies (0 keeps a free group
   * free); absent on older backends.
   */
  min_group_ratio?: number
}

/** Model names in each server-ordered sort; unlisted models follow by name. */
export type ModelOrder = Record<'recommended' | 'requests' | 'tokens', string[]>

export type PricingData = {
  success: boolean
  message?: string
  data: PricingModel[]
  vendors: PricingVendor[]
  group_ratio: Record<string, number>
  usable_group: Record<string, { desc: string; ratio: number }>
  supported_endpoint: Record<string, string>
  auto_groups: string[]
  /** Every recharge-gated group; absent on older backends. */
  group_access?: Record<string, GroupAccessRequirement>
  /** Groups that do not charge users; absent on older backends. */
  free_groups?: string[]
  /**
   * Model Square display settings; absent on older backends, which means
   * grouping on with the built-in variant rules.
   */
  model_square?: {
    variant_grouping_enabled: boolean
    /** Absent on older backends: version spellings are merged. */
    version_spelling_fold_enabled?: boolean
    /** Absent on older backends: dated snapshots are merged. */
    snapshot_fold_enabled?: boolean
    variant_rules: { suffix: string; label: string; description?: string }[]
    /** Absent on older backends: no base model is merged by name. */
    family_bases?: string[]
    /**
     * Filter sections shown in the sidebar; absent on older backends, which
     * means model tags and endpoint types hidden, the rest shown.
     */
    filter_sections?: {
      groups?: boolean
      vendors?: boolean
      tags?: boolean
      quota_types?: boolean
      endpoint_types?: boolean
    }
  }
  model_order?: ModelOrder
  /** Present while the table prices NovelAI requests; absent on older backends. */
  novelai_pricing?: NovelAIPricing
}

export type TokenUnit = 'M' | 'K'
export type PriceType =
  | 'input'
  | 'output'
  | 'cache'
  | 'create_cache'
  | 'image'
  | 'audio_input'
  | 'audio_output'
export type QuotaType = 0 | 1 // 0: token-based, 1: per-request
