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
import type { StatusBadgeProps } from '@/components/status-badge'
import {
  BILLING_PRICING_VARS,
  normalizeTierLabel,
  parseTiersFromExpr,
  splitBillingExprAndRequestRules,
  type ParsedTier,
} from '@/features/pricing/lib/billing-expr'
import {
  getCachePriceLabels,
  getTierCachePricingMode,
} from '@/features/pricing/lib/cache-pricing'
import { translateServerText } from '@/lib/server-error-message'

import type { UsageLog } from '../data/schema'
import type { LogOtherData, RejectTexts } from '../types'
import { authAuditTypedValue, authAuditValueLabel } from './auth-audit'
import { buildQuotaAuditOperation } from './quota-audit-operation'

export { normalizeTierLabel }

const PARAM_OVERRIDE_ACTION_MAP: Record<string, string> = {
  set: 'Set',
  delete: 'Delete',
  copy: 'Copy',
  move: 'Move',
  append: 'Append',
  prepend: 'Prepend',
  trim_prefix: 'Trim Prefix',
  trim_suffix: 'Trim Suffix',
  ensure_prefix: 'Ensure Prefix',
  ensure_suffix: 'Ensure Suffix',
  trim_space: 'Trim Space',
  to_lower: 'To Lower',
  to_upper: 'To Upper',
  replace: 'Replace',
  regex_replace: 'Regex Replace',
  set_header: 'Set Header',
  delete_header: 'Delete Header',
  copy_header: 'Copy Header',
  move_header: 'Move Header',
  pass_headers: 'Pass Headers',
  sync_fields: 'Sync Fields',
  return_error: 'Return Error',
}

/**
 * Get localized label for a param override action
 */
export function getParamOverrideActionLabel(
  action: string,
  t: (key: string) => string
): string {
  const key = PARAM_OVERRIDE_ACTION_MAP[action.toLowerCase()]
  return key ? t(key) : action
}

/**
 * Parse a param override audit line into action and content
 */
export function parseAuditLine(
  line: string
): { action: string; content: string } | null {
  if (typeof line !== 'string') return null
  const firstSpace = line.indexOf(' ')
  if (firstSpace <= 0) return { action: line, content: line }
  return {
    action: line.slice(0, firstSpace),
    content: line.slice(firstSpace + 1),
  }
}

/**
 * Check if the log is a violation fee log
 */
export function isViolationFeeLog(other: LogOtherData | null): boolean {
  if (!other) return false
  return (
    other.violation_fee === true ||
    Boolean(other.violation_fee_code) ||
    Boolean(other.violation_fee_marker)
  )
}

function isPositiveFiniteNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0
}

function hasLegacySearchSurcharge(
  enabled: boolean | undefined,
  count: number | undefined,
  price: number | undefined
): boolean {
  return (
    enabled === true &&
    isPositiveFiniteNumber(count) &&
    isPositiveFiniteNumber(price)
  )
}

/**
 * Check whether a consume log includes an actual tool-call surcharge.
 * Structured surcharge items cover current logs, while the legacy fields keep
 * historical Web Search, File Search, and Image Generation logs visible.
 */
export function hasToolSurcharge(other: LogOtherData | null): boolean {
  if (!other) return false

  const hasStructuredSurcharge =
    Array.isArray(other.tool_surcharges) &&
    other.tool_surcharges.some(
      (item) =>
        typeof item?.name === 'string' &&
        item.name.trim() !== '' &&
        isPositiveFiniteNumber(item.count) &&
        isPositiveFiniteNumber(item.price)
    )
  if (hasStructuredSurcharge) return true

  if (
    hasLegacySearchSurcharge(
      other.web_search,
      other.web_search_call_count,
      other.web_search_price
    )
  ) {
    return true
  }

  if (
    hasLegacySearchSurcharge(
      other.file_search,
      other.file_search_call_count,
      other.file_search_price
    )
  ) {
    return true
  }

  return (
    other.image_generation_call === true &&
    isPositiveFiniteNumber(other.image_generation_call_price)
  )
}

/**
 * Parse the 'other' field from JSON string to object
 */
export function parseLogOther(other: string): LogOtherData | null {
  if (!other) return null
  try {
    return JSON.parse(other) as LogOtherData
  } catch (error) {
    // eslint-disable-next-line no-console
    console.error('Failed to parse log other field:', error)
    return null
  }
}

const parsedLogOther = new WeakMap<
  object,
  { source: string; value: LogOtherData | null }
>()

/**
 * The parsed `other` field of a log row, parsed once per row: every cell of
 * the logs table, its row tint, the mobile card and the details dialog read
 * it on each render. The result is shared, so callers must not modify it. A
 * row whose `other` text changes is parsed again.
 */
export function getLogOther(log: {
  other?: string | null
}): LogOtherData | null {
  const source = log.other ?? ''
  const cached = parsedLogOther.get(log)
  if (cached && cached.source === source) return cached.value
  const value = parseLogOther(source)
  parsedLogOther.set(log, { source, value })
  return value
}

export function getReasoningEffortVariant(
  effort: string | undefined
): StatusBadgeProps['variant'] {
  switch (effort?.trim().toLowerCase()) {
    case 'max':
    case 'xhigh':
    case 'high':
      return 'orange'
    case 'medium':
      return 'yellow'
    case 'low':
    case 'minimal':
      return 'green'
    case 'none':
    default:
      return 'grey'
  }
}

/**
 * Get time color based on duration (in seconds)
 */
export function getTimeColor(
  seconds: number
): 'success' | 'warning' | 'danger' {
  if (seconds < 10) return 'success'
  if (seconds < 30) return 'warning'
  return 'danger'
}

/**
 * Get first-response-token color based on latency (in seconds)
 */
export function getFirstResponseTimeColor(
  seconds: number
): 'success' | 'warning' | 'danger' {
  if (seconds < 5) return 'success'
  if (seconds < 10) return 'warning'
  return 'danger'
}

/**
 * Get throughput color based on generated tokens per second
 */
export function getThroughputColor(
  tokensPerSecond: number
): 'success' | 'warning' | 'danger' {
  if (tokensPerSecond >= 30) return 'success'
  if (tokensPerSecond >= 15) return 'warning'
  return 'danger'
}

/**
 * Get response color using throughput only when enough output tokens exist.
 */
export function getResponseTimeColor(
  seconds: number,
  completionTokens: number
): 'success' | 'warning' | 'danger' {
  if (completionTokens < 100 || seconds <= 0) return getTimeColor(seconds)
  return getThroughputColor(completionTokens / seconds)
}

/**
 * Format model name with mapping indicator
 */
export function formatModelName(log: UsageLog): {
  name: string
  isMapped: boolean
  actualModel?: string
  responseModel?: LogOtherData['response_model']
} {
  const other = getLogOther(log)
  const isMapped = !!(
    other?.is_model_mapped &&
    other?.upstream_model_name &&
    other.upstream_model_name !== ''
  )

  return {
    name: log.model_name,
    isMapped,
    actualModel: isMapped ? other.upstream_model_name : undefined,
    responseModel: other?.response_model,
  }
}

/**
 * Decode a base64-encoded billing expression. Safely returns an empty string
 * when the input is missing or malformed (e.g. legacy logs without expr_b64).
 */
export function decodeBillingExprB64(exprB64: string | undefined): string {
  if (!exprB64) return ''
  try {
    const binaryString =
      typeof window !== 'undefined'
        ? window.atob(exprB64)
        : Buffer.from(exprB64, 'base64').toString('binary')
    const bytes = new Uint8Array(binaryString.length)

    for (let i = 0; i < binaryString.length; i++) {
      bytes[i] = binaryString.charCodeAt(i)
    }

    if (typeof TextDecoder !== 'undefined') {
      return new TextDecoder().decode(bytes)
    }

    return decodeURIComponent(
      Array.prototype.map
        .call(bytes, (byte: number) => `%${byte.toString(16).padStart(2, '0')}`)
        .join('')
    )
  } catch {
    return ''
  }
}

/**
 * Resolve which parsed tier corresponds to the matched_tier label in a log
 * entry. Missing or unknown labels do not fall back to another tier because
 * that would display guessed unit prices.
 */
export function resolveMatchedTier(
  tiers: ParsedTier[],
  matchedLabel: string | undefined
): ParsedTier | null {
  if (tiers.length === 0) return null
  if (!matchedLabel) return null
  const found = tiers.find((tier) => {
    const l1 = normalizeTierLabel(tier.label)
    const l2 = normalizeTierLabel(matchedLabel)
    return l1 === l2 && l1 !== ''
  })
  return found || null
}

/**
 * Tiered pricing summary derived from an `other` log payload using the
 * billing-expression library. Returns null when the entry is not a tiered
 * billing log or the expression failed to parse.
 */
export interface TieredBillingSummary {
  tiers: ParsedTier[]
  tier: ParsedTier
  priceEntries: Array<{
    field: string
    shortLabel: string
    price: number
    unit?: 'request' | 'image'
  }>
}

/**
 * Whether the request payload reports any cache-related token usage. Used to
 * suppress cache pricing rows from the tiered breakdown when the request did
 * not exercise the cache path.
 */
export function hasAnyCacheTokens(
  other: LogOtherData | null | undefined
): boolean {
  if (!other) return false
  return (
    (other.cache_tokens || 0) > 0 ||
    (other.image_cache_tokens || 0) > 0 ||
    (other.cache_creation_tokens || 0) > 0 ||
    (other.cache_creation_tokens_5m || 0) > 0 ||
    (other.cache_creation_tokens_1h || 0) > 0 ||
    (other.cache_creation_tokens_12h || 0) > 0
  )
}

export function getTieredBillingSummary(
  other: LogOtherData | null,
  modelName?: string
): TieredBillingSummary | null {
  if (!other || other.billing_mode !== 'tiered_expr') return null
  const exprStr = decodeBillingExprB64(other.expr_b64)
  if (!exprStr) return null
  const tiers = parseTiersFromExpr(
    splitBillingExprAndRequestRules(exprStr).billingExpr
  )
  const tier = resolveMatchedTier(tiers, other.matched_tier)
  if (
    other.billing_unit === 'request' &&
    typeof other.fixed_price === 'number' &&
    Number.isFinite(other.fixed_price) &&
    other.fixed_price >= 0
  ) {
    const fixedPrice = other.fixed_price
    const actualTier = tiers.find(
      (entry) =>
        normalizeTierLabel(entry.label) ===
          normalizeTierLabel(other.matched_tier) &&
        entry.billingUnit === 'request' &&
        entry.fixedPrice === fixedPrice
    ) ?? {
      label: other.matched_tier || '',
      conditions: [],
      billingUnit: 'request' as const,
      fixedPrice,
    }
    return {
      tiers,
      tier: actualTier,
      priceEntries: [
        {
          field: 'fixedPrice',
          shortLabel:
            other.image_count !== undefined ? 'Per image' : 'Per-call',
          price: fixedPrice,
          unit: other.image_count !== undefined ? 'image' : 'request',
        },
      ],
    }
  }
  if (!tier) return null
  if (tier.billingUnit === 'request' && typeof tier.fixedPrice === 'number') {
    return {
      tiers,
      tier,
      priceEntries: [
        {
          field: 'fixedPrice',
          shortLabel: tier.imageCount ? 'Per image' : 'Per-call',
          price: tier.fixedPrice,
          unit: tier.imageCount ? 'image' : 'request',
        },
      ],
    }
  }

  const cacheTokensPresent = hasAnyCacheTokens(other)
  const cacheMode = getTierCachePricingMode(tiers, modelName)

  const priceEntries: TieredBillingSummary['priceEntries'] = []
  for (const v of BILLING_PRICING_VARS) {
    if (!v.field) continue
    if (v.group === 'cache' && !cacheTokensPresent) continue
    const raw = tier[v.field as keyof ParsedTier]
    const price = Number(raw)
    if (Number.isFinite(price) && price >= 0) {
      priceEntries.push({
        field: v.field,
        shortLabel: getCachePriceLabels(v, cacheMode).shortLabel,
        price,
      })
    }
  }
  return { tiers, tier, priceEntries }
}

/**
 * Calculate duration and return formatted result with color variant
 * @param submitTime - Submit timestamp
 * @param finishTime - Finish timestamp
 * @param unit - Unit of the timestamps ('seconds' or 'milliseconds')
 */
export function formatDuration(
  submitTime?: number,
  finishTime?: number,
  unit: 'seconds' | 'milliseconds' = 'milliseconds'
): { durationSec: number; variant: StatusBadgeProps['variant'] } | null {
  if (!submitTime || !finishTime) return null

  const durationSec =
    unit === 'milliseconds'
      ? (finishTime - submitTime) / 1000
      : finishTime - submitTime

  return { durationSec, variant: durationSec > 60 ? 'red' : 'green' }
}

/**
 * Maps a language-independent audit/login operation `action` to an i18n
 * template string (the template itself is the i18n key, with {{placeholders}}).
 *
 * The backend stores only `action` + structured `params` in `other.op`; the UI
 * renders localized content at display time so audit/login logs are fully
 * translatable instead of being frozen to whatever language was written to DB.
 */
const AUDIT_TEMPLATES: Record<string, string> = {
  'token.create': 'API token creation',
  'token.update': 'API token configuration update',
  'token.status_update': 'API token status update',
  'token.delete': 'API token deletion',
  'token.delete_batch': 'API token batch deletion',
  'token.key_view': 'API token key access',
  'token.key_view_batch': 'API token batch key access',
  'access_token.generate': 'Created an access token',
  'access_token.revoke': 'Revoked an access token',
  'access_token.rename': 'Renamed an access token',
  'access_token.update': 'Changed access token permissions',
  'user.2fa_setup': 'Started two-factor authentication setup',
  'user.2fa_enable': 'Enabled two-factor authentication',
  'user.2fa_disable_self': 'Disabled two-factor authentication',
  'user.2fa_backup_codes': 'Regenerated two-factor backup codes',
  'user.security_verify': 'Completed security verification',
  'user.password_change': 'Account password change',
  'user.binding_start': 'Account binding request',
  'user.binding_bind': 'Account binding',
  'user.binding_unbind': 'Account unlinking',
  'user.email_binding_resend': 'Email confirmation code resend',

  login: 'Logged in successfully via {{method}}',
  // Sign-up through any method; one with an inviter has its own wording below.
  'user.register': 'Registered via {{method}}',
  // Disabled by the invite abuse rule as the inviter; see the invitee wording below.
  'user.invite_abuse_ban':
    'Disabled automatically for invite abuse: {{invite_count}} invited users and none of them has recharged',
  // Password reset and sign-in protection; the wordings without an address
  // or a typed name are picked below.
  'user.password_reset_request':
    'Password reset request for {{email}}: {{outcome}}',
  'user.password_reset': 'Password reset through the email link',
  'user.password_reset_failed':
    'Password reset through the email link failed: {{reason}}',
  'user.login_failed': 'Failed login as {{identifier}}: {{reason}}',
  'user.login_2fa_failed':
    'Failed two-factor verification at login: {{reason}}',
  'user.login_email_code':
    'Sign-in code to {{email}} via {{method}}: {{outcome}}',
  'user.login_email_failed':
    'Failed email code at login via {{method}}: {{reason}}',
  'user.login_email_bound':
    'Added the email address {{email}} at sign-in via {{method}}',
  'user.login_email_changed':
    'Changed the email address from {{from}} to {{to}} at sign-in via {{method}}',
  'user.login_unlock':
    'Cleared the login lock of user {{username}} (ID: {{id}})',
  // User management
  'user.create': 'Created user {{username}} (role {{role}})',
  'user.update': 'Updated user {{username}} (ID: {{id}})',
  'user.delete': 'Deleted user {{username}} (ID: {{id}})',
  'user.account_delete': 'Account deletion',
  'user.manage': 'Performed {{action}} on user {{username}} (ID: {{id}})',
  'user.quota_add': 'Increased user quota by {{quota}}',
  'user.quota_subtract': 'Decreased user quota by {{quota}}',
  'user.quota_override': 'Overrode user quota from {{from}} to {{to}}',
  'user.binding_clear': 'Cleared {{bindingType}} binding for user {{username}}',
  'user.email_change':
    'Changed the email address of user {{username}} (ID: {{id}}): {{from}} → {{to}}',
  'user.request_detail_on':
    'Turned on detailed logs of user {{username}} (ID: {{id}})',
  'user.request_detail_off':
    'Turned off detailed logs of user {{username}} (ID: {{id}})',
  'user.request_detail_delete':
    'Deleted {{count}} detailed logs of user {{username}} (ID: {{id}})',
  'user.2fa_disable': 'Force-disabled two-factor authentication for the user',
  'user.passkey_register': 'Registered a passkey',
  'user.passkey_delete': 'Deleted a passkey',
  'user.topup_complete': 'Completed top-up order for the user',
  'user.reset_passkey': 'Reset the user passkey',
  'user.oauth_unbind': 'Removed an OAuth binding for the user',
  // System settings
  'option.update': 'Updated system setting {{key}}',
  'option.mail_test': 'Tested mail settings that are not saved: {{key}}',
  'option.passkey_domains':
    'Updated Passkey domains: removed {{domains}}; affected {{known}}; unknown {{unknown}}',
  'option.passkey_domains_confirmed':
    'Confirmed removal of Passkey domains: {{domains}}; affected {{known}}; unknown {{unknown}}',
  'option.passkey_domains_blocked':
    'Passkey domain change blocked: {{domains}}; affected {{known}}; unknown {{unknown}}',
  'option.passkey_domains_failed': 'Passkey domain update failed',
  'option.payment_compliance': 'Confirmed payment compliance',
  'option.reset_ratio': 'Reset model ratios',
  'option.clear_affinity_cache': 'Cleared channel affinity cache',
  'notice_popup.publish': 'Published the notice popup (revision {{revision}})',
  'notice_popup.image_upload': 'Uploaded notice image {{sha256}}',
  // Custom OAuth
  'custom_oauth.create': 'Created a custom OAuth provider',
  'custom_oauth.update': 'Updated a custom OAuth provider',
  'custom_oauth.delete': 'Deleted a custom OAuth provider',
  // Performance / cache
  'performance.clear_disk_cache': 'Cleared disk cache',
  'performance.gc': 'Triggered garbage collection',
  'performance.clear_logs': 'Cleared log files',
  // Channel
  'channel.create': 'Created channel {{name}} (type {{type}}, count {{count}})',
  'channel.update': 'Updated channel {{name}} (ID: {{id}})',
  'channel.status_update': 'Updated channel status (ID: {{id}})',
  'channel.status_update_batch':
    'Batch updated channel status ({{count}}/{{total}} changed)',
  'channel.delete': 'Deleted channel {{name}} (ID: {{id}})',
  'channel.delete_batch': 'Batch deleted {{count}} channels',
  'channel.delete_disabled': 'Deleted all disabled channels ({{count}})',
  'channel.key_view': 'Viewed channel key {{name}} (ID: {{id}})',
  'channel.tag_disable': 'Disabled channels with tag {{tag}}',
  'channel.tag_enable': 'Enabled channels with tag {{tag}}',
  'channel.tag_edit': 'Edited channels with tag {{tag}}',
  'channel.tag_batch_set': 'Batch set tag for {{count}} channels',
  'channel.copy':
    'Copied channel (source ID: {{sourceId}}) to {{name}} (new ID: {{id}})',
  'channel.multi_key_manage':
    'Multi-key management {{action}} on channel (ID: {{id}})',
  'channel.upstream_apply':
    'Applied upstream model changes to channel (ID: {{id}})',
  'channel.upstream_apply_all':
    'Applied upstream model changes to {{count}} channels',
  // Redemption codes
  'redemption.create':
    'Created {{count}} redemption codes named {{name}} ({{quota}} each)',
  'redemption.update': 'Updated a redemption code',
  'redemption.delete': 'Deleted a redemption code',
  'redemption.delete_invalid': 'Deleted invalid redemption codes',
  // Empty response refunds
  'empty_refund.revoke':
    'Took back empty response refund {{id}} of user {{user_id}} ({{quota}})',
  // Prefill groups
  'prefill_group.create': 'Created a prefill group',
  'prefill_group.update': 'Updated a prefill group',
  'prefill_group.delete': 'Deleted a prefill group',
  // Vendors
  'vendor.create': 'Created a vendor',
  'vendor.update': 'Updated a vendor',
  'vendor.delete': 'Deleted a vendor',
  // Model metadata
  'model.create': 'Created a model',
  'model.update': 'Updated a model',
  'model.delete': 'Deleted a model',
  'model.sync_upstream': 'Synced upstream models',
  // Deployments
  'deployment.create': 'Created a deployment',
  'deployment.update': 'Updated a deployment',
  'deployment.delete': 'Deleted a deployment',
  // Subscriptions
  'subscription.plan_create': 'Created a subscription plan',
  'subscription.plan_update': 'Updated a subscription plan',
  'subscription.bind': 'Bound a subscription',
  'subscription.user_quota_reset':
    'Administrator reset the quota of subscription plan {{plan_title}} (ID: {{plan_id}})',
  // Logs
  'log.clear': 'Cleared historical logs',
  'log.cleanup_start': 'Log cleanup task started.',
  // Model fingerprint audit
  'fingerprint.audit_account.create':
    'Created fingerprint audit account {{account_id}} (user {{user_id}}, group {{group}})',
  'fingerprint.audit_account.rotate':
    'Rotated the fingerprint audit account of group {{group}} to account {{account_id}} (user {{user_id}})',
  'fingerprint.audit_account.retire':
    'Retired fingerprint audit account {{account_id}} (user {{user_id}}, group {{group}})',
  'fingerprint.log_keys': 'Changed transparency log keys: {{action}}',
  'fingerprint.vendor_key.set': 'Set the fingerprint vendor key of {{source}}',
  'fingerprint.vendor_key.delete':
    'Deleted the fingerprint vendor key of {{source}}',
  // Generic middleware fallback
  generic: '{{method}} {{route}}',
}

/**
 * Render a log's `other.content_parts`, which the backend stores as English
 * source keys plus params so the text follows the viewer's language. Returns
 * null for logs written before structured content, letting callers fall back
 * to the raw `content` field.
 */
export function renderLogContent(
  other: LogOtherData | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string
): string | null {
  const parts = other?.content_parts
  if (!Array.isArray(parts) || parts.length === 0) return null
  return parts.map((part) => t(part.key, part.params)).join(', ')
}

/**
 * Why a log's answer has no output or stopped early: a short label for the log
 * list and the export, and an explanation for the details. A text the
 * administrator set is shown as written; the others are in the viewer's
 * language and name only the likely cause, since the reason is a guess from
 * what the upstream reported. Null when the log has no known reason.
 */
export function getRejectReasonText(
  other: LogOtherData | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string,
  customTexts?: RejectTexts
): { label: string; explanation: string } | null {
  const custom = customTexts?.[other?.reject_code ?? '']
  switch (other?.reject_code) {
    case 'refusal':
      return {
        label: custom?.label || t('The model refused'),
        explanation:
          custom?.explanation ||
          t(
            "The model provider's safety restrictions may have been triggered and the model did not answer normally, so there is no output or the answer stopped partway."
          ),
      }
    case 'content_filter':
      return {
        label: custom?.label || t('Blocked by the content filter'),
        explanation:
          custom?.explanation ||
          t(
            "The model provider's content filter may have blocked the answer, so there is no output or the answer stopped partway."
          ),
      }
    case 'prompt_blocked':
      return {
        label: custom?.label || t('Prompt blocked'),
        explanation:
          custom?.explanation ||
          t(
            "The prompt may have triggered the model provider's safety restrictions, so the model did not start to answer."
          ),
      }
    case 'empty_answer':
      return {
        label: custom?.label || t('Empty answer from the model'),
        explanation: custom?.explanation || t('The model returned no content.'),
      }
    default:
      return null
  }
}

/**
 * A consume log's place in a chain of tool calls, in the viewer's language: a
 * short label for the log list and the export, and which request of the
 * question it is when the log says so. Null for a log without tool calls.
 */
export function getToolUseText(
  log: UsageLog,
  other: LogOtherData | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string
): { label: string; request?: string } | null {
  const toolUse = other?.tool_use
  if (log.type !== 2 || !(toolUse?.calls || toolUse?.results)) return null
  if (!toolUse.step) return { label: t('Tool call') }
  return {
    label: t('Tool call · #{{step}}', { step: toolUse.step }),
    request: t('Request {{step}} of the same question', {
      step: toolUse.step,
    }),
  }
}

/**
 * What the client sent a consume log's request for by itself, in the viewer's
 * language: a short label for the log list and the export, the reason in one
 * sentence, and the whole explanation, which starts with that sentence. Null
 * for a request that is not known to be the client's own.
 */
export function getClientTaskText(
  log: UsageLog,
  other: LogOtherData | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string
): { label: string; reason: string; explanation: string } | null {
  if (log.type !== 2) return null
  switch (other?.client_task) {
    case 'title':
      return {
        label: t('Generate title'),
        reason: t(
          'Many chat apps name conversations automatically, and your client sent this request for that.'
        ),
        explanation: t(
          "Many chat apps name conversations automatically, and your client sent this request for that. It is not a question you typed, but it uses the model as well, so it has its own charge. This is not a duplicate charge. If you do not need it, check whether your client's settings let you turn off automatic titles or pick a cheaper model for them."
        ),
      }
    case 'tags':
      return {
        label: t('Generate tags'),
        reason: t(
          'Some chat apps add tags to conversations automatically, and your client sent this request for that.'
        ),
        explanation: t(
          "Some chat apps add tags to conversations automatically, and your client sent this request for that. It is not a question you typed, but it uses the model as well, so it has its own charge. This is not a duplicate charge. If you do not need it, check whether your client's settings let you turn off automatic tags or pick a cheaper model for them."
        ),
      }
    case 'follow_up':
      return {
        label: t('Suggest follow-ups'),
        reason: t(
          'After an answer, some chat apps ask the model to suggest what you might want to ask next, and your client sent this request for that.'
        ),
        explanation: t(
          "After an answer, some chat apps ask the model to suggest what you might want to ask next, and your client sent this request for that. It is not a question you typed, but it uses the model as well, so it has its own charge. This is not a duplicate charge. Some clients send one after every answer. If you do not need it, check whether your client's settings let you turn off these suggestions or pick a cheaper model for them."
        ),
      }
    case 'summary':
      return {
        label: t('Compress history'),
        reason: t(
          'Many clients ask the model to condense the earlier conversation into a summary, for example when it gets long, and this is such a request from your client.'
        ),
        explanation: t(
          'Many clients ask the model to condense the earlier conversation into a summary, for example when it gets long, and this is such a request from your client. It is not a question you typed, but it uses the model as well, so it has its own charge. This is not a duplicate charge. If you want to change this, check whether your client has a setting for it or lets you pick a cheaper model for it.'
        ),
      }
    default:
      return null
  }
}

/**
 * The token name to show for a log. A log written without a token, such as a
 * channel test, carries a name the gateway stored as an English source key.
 */
export function logTokenName(
  log: Pick<UsageLog, 'token_id' | 'token_name'>,
  t: (key: string, opts?: Record<string, unknown>) => string
): string {
  return log.token_id === 0
    ? translateServerText(t, log.token_name)
    : log.token_name
}

/**
 * Render the localized content of an operation log from its structured
 * `other.op` descriptor. Returns null when the log has no recognized action,
 * letting callers fall back to the raw `content` field.
 */
export function renderAuditContent(
  other: LogOtherData | null | undefined,
  t: (key: string, opts?: Record<string, unknown>) => string
): string | null {
  const op = other?.op
  if (!op?.action) return null
  if (
    op.action === 'redemption.delete_batch' ||
    (op.action === 'redemption.delete' &&
      other?.audit_info?.route === '/api/redemption/batch')
  ) {
    if (other?.audit_info?.success === false) {
      return t('Failed to batch delete redemption codes')
    }
    const count = op.params?.count
    if (
      typeof count === 'number' &&
      Number.isSafeInteger(count) &&
      count >= 0
    ) {
      return t('Batch deleted {{count}} redemption codes', { count })
    }
    return t('Batch deleted redemption codes (count not recorded)')
  }
  let template = AUDIT_TEMPLATES[op.action]
  if (op.action === 'user.register' && Number(op.params?.inviter_id) > 0) {
    template = 'Registered via {{method}}, invited by user ID {{inviter_id}}'
  } else if (
    op.action === 'user.invite_abuse_ban' &&
    op.params?.kind === 'invitee'
  ) {
    template =
      'Disabled automatically for invite abuse: the {{invite_count}} users invited by user ID {{inviter_id}} have not recharged'
  } else if (op.action === 'user.password_reset_request' && !op.params?.email) {
    template = 'Password reset request: {{outcome}}'
  } else if (op.action === 'user.login_failed' && !op.params?.identifier) {
    template = 'Failed login: {{reason}}'
  }
  if (!template) return null
  const quotaOperation = buildQuotaAuditOperation(
    op.action,
    op.params ?? {},
    other?.audit_info?.success !== false,
    t
  )
  if (quotaOperation) {
    return `${quotaOperation.summary} · ${quotaOperation.description}`
  }
  const params: Record<string, unknown> = { ...op.params }
  const lockStarted = params.lock_started === true
  for (const key of ['outcome', 'reason', 'detail']) {
    if (key in params) {
      params[key] = authAuditValueLabel(
        op.action,
        key,
        params[key],
        t,
        lockStarted
      )
    }
  }
  if (op.action === 'user.login_failed') {
    params.identifier = authAuditTypedValue(
      params.identifier,
      params.identifier_length,
      t
    )
  } else if (op.action.startsWith('user.password_reset')) {
    params.email = authAuditTypedValue(
      params.email,
      params.identifier_length,
      t
    )
  }
  return t(template, params)
}
