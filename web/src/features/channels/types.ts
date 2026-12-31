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
import { z } from 'zod'

import type { ModerationProbeResult } from '@/lib/content-moderation'

// ============================================================================
// Channel Schema & Types
// ============================================================================

export const channelInfoSchema = z.object({
  is_multi_key: z.boolean().default(false),
  multi_key_size: z.number().default(0),
  multi_key_status_list: z.record(z.string(), z.number()).optional(),
  multi_key_disabled_reason: z.record(z.string(), z.string()).optional(),
  multi_key_disabled_time: z.record(z.string(), z.number()).optional(),
  multi_key_polling_index: z.number().default(0),
  multi_key_mode: z.enum(['random', 'polling']).default('random'),
})

export type ChannelInfo = z.infer<typeof channelInfoSchema>

/** One limit of a balance, such as a usage window that resets. */
const channelBalanceWindowSchema = z.object({
  name: z.union([z.string(), z.record(z.string(), z.string())]),
  used: z.number(),
  limit: z.number(),
  unit: z.string().nullish(),
  /** Unix seconds. */
  resetAt: z.number().nullish(),
})

const channelBalanceResultSchema = z.object({
  /** In `currency`; null when the upstream reports only windows. */
  amount: z.number().nullish(),
  currency: z.string().nullish(),
  unlimited: z.boolean().nullish(),
  windows: z.array(channelBalanceWindowSchema).nullish(),
  /** The last failed query, kept beside the last good result. */
  error: z.string().nullish(),
})

export const channelBalanceDetailSchema = channelBalanceResultSchema.extend({
  /** The balance of each key of a multi-key channel, by key index. */
  keys: z.record(z.string(), channelBalanceResultSchema).nullish(),
})

// ============================================================================
// NovelAI account readings (the console's view of each key's account)
// ============================================================================

/** The V5 state of a NovelAI key, derived on the server from its reading. */
export type NovelAIV5State =
  | 'available'
  | 'low'
  | 'used_up'
  | 'inactive'
  | 'unknown'
  | 'none'
  | 'read_failed'
  | 'unread'

/** The V5 allowance NovelAI reported: usage.percent and the bought share. */
export interface NovelAIUsageReading {
  percent: number
  purchased_percent: number
  negative: boolean
  seconds_per_percent?: number
}

/** The last reading of one key, by its 0-based index; never the key. */
export interface NovelAIKeyView {
  index: number
  enabled: boolean
  state: NovelAIV5State
  estimated?: boolean
  stale?: boolean
  contradiction?: boolean
  read_at?: number
  source?: string
  tier?: number
  active?: boolean
  grace_period?: boolean
  expires_at?: number
  anlas?: number
  anlas_fixed?: number
  anlas_purchased?: number
  anlas_low?: boolean
  usage?: NovelAIUsageReading
  recover_at?: number
  /** The last failed read in English, without the key. */
  error?: string
  error_at?: number
  /** The same failure as a locale key and its params, when it has one. */
  error_key?: string
  error_params?: Record<string, unknown>
}

/** A NovelAI channel's keys summed up; the counts are of enabled keys. */
export interface NovelAIAccountSummary {
  state: NovelAIV5State
  keys_total: number
  keys_enabled: number
  keys_available: number
  keys_used_up: number
  keys_low: number
  keys_inactive: number
  keys_unknown: number
  /** Keys whose last read failed, never read or keeping an older reading. */
  keys_read_failed: number
  keys_unread: number
  /** Keys on an active subscription below Opus: no V5 allowance. */
  keys_none: number
  keys_anlas_low: number
  keys_stale_attention: number
  anlas?: number
  anlas_keys: number
  recover_at?: number
  oldest_read_at?: number
  latest_read_at?: number
  /** The oldest reading of the keys keys_stale_attention counts. */
  stale_read_at?: number
  /** The one key of a single-key channel. */
  key?: NovelAIKeyView
}

/** The limits the console names, as the server applies them. */
export interface NovelAIThresholds {
  free_margin_percent: number
  low_percent: number
  stale_hours: number
  anlas_low_below: number
}

/** GET /api/channel/:id/novelai_account */
export interface NovelAIAccountDetail extends NovelAIAccountSummary {
  keys: NovelAIKeyView[]
  thresholds: NovelAIThresholds
}

/** GET /api/channel/novelai_usage: enabled keys of enabled NovelAI channels. */
export interface NovelAIUsage {
  channels: number
  keys: number
  used_up_channels: number
  used_up_keys: number
  low_channels: number
  low_keys: number
  inactive_channels: number
  inactive_keys: number
  unknown_keys: number
  read_failed_channels: number
  read_failed_keys: number
  unread_keys: number
  anlas_low_keys: number
  stale_attention_keys: number
  recover_at?: number
  latest_read_at?: number
  thresholds: NovelAIThresholds
}

export type ChannelBalanceWindow = z.infer<typeof channelBalanceWindowSchema>
export type ChannelBalanceResult = z.infer<typeof channelBalanceResultSchema>
export type ChannelBalanceDetail = z.infer<typeof channelBalanceDetailSchema>

export const channelSchema = z.object({
  id: z.number(),
  type: z.number(),
  key: z.string(),
  openai_organization: z.string().nullish(),
  test_model: z.string().nullish(),
  status: z.number(), // 1: enabled, 0: manual disabled, 2: auto disabled
  name: z.string(),
  weight: z.number().nullish(),
  created_time: z.number(),
  test_time: z.number(),
  response_time: z.number(), // in milliseconds
  base_url: z.string().nullish(),
  other: z.string().default(''),
  balance: z.number().default(0), // in USD; a NovelAI channel's is its account's Anlas
  balance_updated_time: z.number(),
  balance_detail: channelBalanceDetailSchema.nullish(),
  /** A NovelAI channel's keys summed up (GET /api/channel/ lists). */
  novelai_account: z
    .custom<NovelAIAccountSummary>(
      (value) => value == null || typeof value === 'object'
    )
    .nullish(),
  models: z.string().default(''),
  group: z.string().default('default'),
  /** Left out for viewers without log_totals:read. */
  used_quota: z.number().optional(),
  model_mapping: z.string().nullish(),
  status_code_mapping: z.string().nullish(),
  priority: z.number().nullish(),
  auto_ban: z.number().nullish(),
  other_info: z.string().default(''),
  tag: z.string().nullish(),
  setting: z.string().nullish(),
  param_override: z.string().nullish(),
  has_param_override: z.boolean().optional(),
  header_override: z.string().nullish(),
  remark: z.string().default(''),
  max_input_tokens: z.number().default(0),
  channel_info: channelInfoSchema.default({
    is_multi_key: false,
    multi_key_size: 0,
    multi_key_polling_index: 0,
    multi_key_mode: 'random',
  }),
  settings: z.string().default('{}'), // other_settings JSON
})

export type Channel = z.infer<typeof channelSchema>

// ============================================================================
// Channel Settings Types
// ============================================================================

export interface ChannelSettings {
  task_plugin_key?: string
  task_extend_plugin_keys?: string[]
  /** Request processing instance ids, in the order they run. */
  request_plugins?: string[]
  force_format?: boolean
  thinking_to_content?: boolean
  proxy?: string
  pass_through_body_enabled?: boolean
  responses_websocket_enabled?: boolean
  system_prompt?: string
  system_prompt_override?: boolean
  http_protocol?: 'auto' | 'http1' | string
  http2_connection_shards?: number
  tls_insecure_skip_verify?: boolean
  no_charge_empty_failure?: boolean
}

export interface ChannelOtherSettings {
  azure_responses_version?: string
  vertex_key_type?: 'json' | 'api_key'
  vertex_project_id?: string
  vertex_api_version?: 'v1' | 'v1beta1'
  openrouter_enterprise?: boolean
  aws_key_type?: 'ak_sk' | 'api_key'
  aws_api_type?: 'invoke_model' | 'mantle'
  allow_service_tier?: boolean
  disable_store?: boolean
  allow_safety_identifier?: boolean
  allow_include_obfuscation?: boolean
  allow_inference_geo?: boolean
  allow_speed?: boolean
  claude_beta_query?: boolean
  ollama_openai_chat?: boolean
  novelai_presets_disabled?: boolean
  novelai_hd_disabled?: boolean
  novelai_upscale_enabled?: boolean
  // NovelAI: once the account is out of Anlas, generate in a form that
  // spends none instead of failing; off when unset.
  novelai_free_fallback?: boolean
  // NovelAI: returned verbatim in place of the built-in error when the
  // account is out of Anlas; the built-in message when unset.
  novelai_no_anlas_message?: string
  novelai_queue_limit?: number
  // MiniMax: the voice ID each voice name of an OpenAI-format speech request
  // is sent as, over the built-in table ("default" for a request without a
  // voice); the built-in table alone when unset.
  minimax_voice_mapping?: Record<string, string>
  // Hide an upstream's out-of-balance error behind the channel's message
  // and status (any channel type); off when unset.
  upstream_quota_error_mask_enabled?: boolean
  upstream_quota_error_message?: string
  upstream_quota_error_status_code?: number
  // Free key mode of a Gemini (AI Studio) channel; off when unset. An unset
  // token counter, attempt count or model list means the server's default.
  gemini_free_key_enabled?: boolean
  gemini_free_key_reveal_tier_errors?: boolean
  gemini_free_key_token_counter?: '' | 'count_tokens' | 'local'
  gemini_free_key_max_attempts?: number
  gemini_free_key_model_limits?: GeminiFreeKeyModelLimit[]
  // Thinking suffixes on the model names of a Gemini (AI Studio) channel;
  // off when unset.
  gemini_thinking_suffix_enabled?: boolean
  // Content moderation of an OpenAI channel; off when unset. An unset or 0
  // limit means the server's default. An unset preset list was never saved
  // (the console selects the default presets on the first enable); an
  // empty one means no preset.
  moderation_enabled?: boolean
  moderation_fail_open?: boolean
  moderation_categories?: string[]
  moderation_skip_images?: boolean
  moderation_max_chars?: number
  moderation_timeout_seconds?: number
  moderation_rule_presets?: string[]
  moderation_rules?: ModerationRule[]
  // An OpenAI channel sets safety_identifier to a hashed user ID; off when
  // unset, independent of moderation.
  send_safety_identifier?: boolean
  disable_task_polling_sleep?: boolean
  upstream_model_update_check_enabled?: boolean
  upstream_model_update_auto_sync_enabled?: boolean
  upstream_model_update_ignored_models?: string[]
  upstream_model_update_last_check_time?: number
  upstream_model_update_last_detected_models?: string[]
  advanced_custom?: AdvancedCustomConfig
  /** The values of the bound plugin's channel settings (type 61). */
  plugin_config?: Record<string, unknown>
  plugin_routes?: Record<string, boolean>
}

/** A custom content moderation rule of an OpenAI channel. */
export interface ModerationRule {
  name?: string
  type: 'keyword' | 'regex'
  pattern: string
  /** False or unset: the keyword or regular expression ignores case. */
  case_sensitive?: boolean
}

/**
 * Free-tier limits of one model on a Gemini channel in free key mode, per
 * key: -1 is unlimited and 0 means the free tier does not offer the model.
 * The aliases share the model's limits and counts.
 */
export interface GeminiFreeKeyModelLimit {
  model: string
  aliases?: string[]
  rpm: number
  tpm: number
  rpd: number
}

export interface AdvancedCustomConfig {
  advanced_routes?: AdvancedCustomRoute[]
}

export interface AdvancedCustomRoute {
  incoming_path?: string
  upstream_path?: string
  converter?: AdvancedCustomConverter
  models?: string[]
  auth?: AdvancedCustomRouteAuth
  pass_through_body_enabled?: boolean
}

export interface AdvancedCustomRouteAuth {
  type?: AdvancedCustomAuthType
  name?: string
  value?: string
}

export type AdvancedCustomConverter =
  | 'none'
  | 'anthropic_messages_to_openai_chat_completions'
  | 'openai_chat_completions_to_anthropic_messages'
  | 'openai_chat_completions_to_openai_responses'
  | 'openai_responses_to_openai_chat_completions'
  | 'openai_responses_to_gemini_generate_content'
  | 'openai_responses_to_claude_messages'
  | 'gemini_generate_content_to_openai_chat_completions'
  | 'openai_chat_completions_to_gemini_generate_content'
  | 'claude_messages_to_openai_responses'
  | 'gemini_generate_content_to_openai_responses'

export type AdvancedCustomAuthType = 'none' | 'header' | 'query'

// ============================================================================
// API Response Types
// ============================================================================

export interface GetChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    page: number
    page_size: number
    type_counts?: Record<string, number>
  }
}

export interface SearchChannelsResponse {
  success: boolean
  message?: string
  data?: {
    items: Channel[]
    total: number
    type_counts?: Record<string, number>
  }
}

export interface GetChannelResponse {
  success: boolean
  message?: string
  data?: Channel
}

export interface ChannelOpsResponse {
  success: boolean
  message?: string
  data?: {
    retry_times: number
    request_policy?: {
      automatic_disable: boolean
      source: string
    }
  }
}

export interface ChannelTestResponse {
  success: boolean
  message?: string
  error_code?: string
  time?: number
  data?: {
    response_time?: number
    error?: string
  }
}

export interface ChannelModerationProbeResponse {
  success: boolean
  message?: string
  data?: ModerationProbeResult
}

export interface ChannelBalanceResponse {
  success: boolean
  message?: string
  balance?: number
  balance_detail?: ChannelBalanceDetail | null
  currency?: string
  raw_response?: string
  /** A NovelAI channel: its keys after the update, and what was read. */
  novelai_account?: NovelAIAccountSummary
  keys_total?: number
  keys_read?: number
  keys_failed?: number
  keys_skipped?: number
}

export interface FetchModelsResponse {
  success: boolean
  message?: string
  data?: string[]
}

export interface CopyChannelResponse {
  success: boolean
  message?: string
  data?: {
    id: number
    already_added?: boolean
  }
}

// ============================================================================
// Channel Quota Limit Types
// ============================================================================

/**
 * Quota and request-count caps for one channel. Quota values are raw quota
 * units; a 0 limit means that dimension is not capped.
 */
export interface ChannelQuotaLimit {
  channel_id: number
  limit_quota: number
  /** Maximum number of billed requests; 0 means no count limit. */
  limit_count: number
  daily_reset: boolean
  message: string
  // The used amounts are left out for viewers without log_totals:read.
  used_quota?: number
  /** Usage counted against the limit; already accounts for the daily reset. */
  current_used?: number
  used_count?: number
  /** Requests counted against the limit; already accounts for the daily reset. */
  current_used_count?: number
  /** True when either the quota or the request-count limit is reached. */
  exhausted: boolean
  period_start: number
  updated_at: number
}

export interface ChannelQuotaLimitsResponse {
  success: boolean
  message?: string
  data?: ChannelQuotaLimit[]
}

export interface ChannelQuotaLimitResponse {
  success: boolean
  message?: string
  data?: ChannelQuotaLimit | null
}

export interface UpdateChannelQuotaLimitParams {
  /** 0 together with limit_count 0 removes the limit. */
  limit_quota: number
  /** Non-negative integer; 0 means no count limit. */
  limit_count: number
  daily_reset: boolean
  /** Empty uses the default exhausted message. */
  message: string
}

// ============================================================================
// Gemini Free Key Usage Types
// ============================================================================

/**
 * Why a key, or one model of a key, is paused: minute (a per-minute limit),
 * day (the daily quota), not_free (the free tier does not offer the model),
 * key_error (Google refused the key) or unknown (a 429 without details).
 * Empty when it is not paused.
 */
export type GeminiFreeKeyCooldownReason =
  | ''
  | 'minute'
  | 'day'
  | 'not_free'
  | 'key_error'
  | 'unknown'

/**
 * Usage of one model (its limits' row) on one key; a limit of -1 is unlimited.
 * The used amounts are left out for viewers without log_totals:read.
 */
export interface GeminiFreeKeyModelUsage {
  model: string
  rpm_used?: number
  rpm_limit: number
  tpm_used?: number
  tpm_limit: number
  rpd_used?: number
  rpd_limit: number
  /** Unix seconds; 0 when the model is not paused on this key. */
  cooldown_until: number
  cooldown_reason: GeminiFreeKeyCooldownReason
}

export interface GeminiFreeKeyUsageKey {
  index: number
  /** The key's last 4 characters, never the whole key. */
  key_hint: string
  enabled: boolean
  /** Unix seconds; 0 when the whole key is not paused. */
  cooldown_until: number
  cooldown_reason: GeminiFreeKeyCooldownReason
  models: GeminiFreeKeyModelUsage[]
}

/** GET /api/channel/:id/gemini_free_key_usage */
export interface GeminiFreeKeyUsage {
  enabled: boolean
  /** The time zone of the daily reset, America/Los_Angeles. */
  timezone: string
  /** Unix seconds of the next daily reset. */
  next_reset_at: number
  keys: GeminiFreeKeyUsageKey[]
}

// ============================================================================
// Multi-Key Management Types
// ============================================================================

export interface KeyStatus {
  index: number
  status: number // 1: enabled, 2: manual disabled, 3: auto disabled
  disabled_time?: number
  reason?: string
  key_preview?: string
}

export type MultiKeyConfirmAction = {
  type:
    | 'enable'
    | 'disable'
    | 'delete'
    | 'enable-all'
    | 'disable-all'
    | 'delete-disabled'
  keyIndex?: number
}

export interface MultiKeyStatusResponse {
  success: boolean
  message?: string
  data?: {
    keys: KeyStatus[]
    total: number
    page: number
    page_size: number
    total_pages: number
    enabled_count: number
    manual_disabled_count: number
    auto_disabled_count: number
  }
}

// ============================================================================
// API Request Parameters
// ============================================================================

export type ChannelSortBy =
  | 'id'
  | 'name'
  | 'priority'
  | 'balance'
  | 'response_time'
  | 'test_time'

export type ChannelSortOrder = 'asc' | 'desc'

export interface GetChannelsParams {
  p?: number
  page_size?: number
  status?: string // 'enabled', 'disabled', or empty for all
  type?: number
  group?: string
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
  /** NovelAI channels whose V5 allowance needs attention. */
  novelai_v5?: string
}

export interface SearchChannelsParams {
  keyword?: string
  group?: string
  model?: string
  status?: string
  type?: number
  id_sort?: boolean
  tag_mode?: boolean
  sort_by?: ChannelSortBy
  sort_order?: ChannelSortOrder
  p?: number
  page_size?: number
  novelai_v5?: string
}

export interface ChannelTestParams {
  test_model?: string
}

export interface CopyChannelParams {
  suffix?: string
  reset_balance?: boolean
}

export interface MultiKeyManageParams {
  channel_id: number
  action:
    | 'get_key_status'
    | 'disable_key'
    | 'enable_key'
    | 'enable_all_keys'
    | 'disable_all_keys'
    | 'delete_key'
    | 'delete_disabled_keys'
  key_index?: number
  /** With key_index: the length of the key list it was chosen from. */
  key_count?: number
  page?: number
  page_size?: number
  status?: number // 1=enabled, 2=manual_disabled, 3=auto_disabled
}

export interface BatchDeleteParams {
  ids: number[]
}

export interface BatchSetTagParams {
  ids: number[]
  tag: string | null
}

export interface TagOperationParams {
  tag: string
  new_tag?: string
  priority?: number
  weight?: number
  model_mapping?: string
  models?: string
  groups?: string
}

// ============================================================================
// Form Data Types
// ============================================================================

export interface ChannelFormData {
  name: string
  type: number
  base_url: string
  key: string
  openai_organization?: string
  models: string
  group: string
  model_mapping?: string
  priority?: number
  weight?: number
  test_model?: string
  auto_ban?: number
  status: number
  status_code_mapping?: string
  tag?: string
  remark?: string
  setting?: string
  param_override?: string
  header_override?: string
  settings?: string
  other?: string
  // Multi-key specific
  multi_key_mode?: 'single' | 'batch' | 'multi_to_single'
  multi_key_type?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
}

// ============================================================================
// Add Channel Request (special structure)
// ============================================================================

export interface AddChannelRequest {
  mode: 'single' | 'batch' | 'multi_to_single'
  multi_key_mode?: 'random' | 'polling'
  batch_add_set_key_prefix_2_name?: boolean
  channel: Partial<Channel>
}
