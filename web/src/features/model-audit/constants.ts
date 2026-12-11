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

/**
 * A server code's label: `labelKey` is an i18n key, rendered with
 * `t(labelKey)`; `variant` colours its StatusBadge where it has one.
 */
export type CodeLabel = { labelKey: string; variant?: StatusVariant }
export type CodeTable = Readonly<Record<string, CodeLabel>>

/** The translated label of code in table; a code it lacks shows as is. */
export function codeLabel(t: TFunction, table: CodeTable, code: string) {
  const entry = Object.hasOwn(table, code) ? table[code] : undefined
  return entry ? t(entry.labelKey) : code
}

/** The badge variant of code in table, neutral when it has none. */
export function codeVariant(table: CodeTable, code: string): StatusVariant {
  const entry = Object.hasOwn(table, code) ? table[code] : undefined
  return entry?.variant ?? 'neutral'
}

export const MODEL_STATES: CodeTable = {
  consistent: { labelKey: 'Consistent', variant: 'success' },
  inconsistent: { labelKey: 'Inconsistent', variant: 'danger' },
  pending_review: { labelKey: 'Pending review', variant: 'warning' },
  insufficient: { labelKey: 'Insufficient evidence', variant: 'neutral' },
  '': { labelKey: 'Not audited yet', variant: 'neutral' },
}

export const STATE_REASONS: CodeTable = {
  confirmed_reject: { labelKey: 'Confirmed reject' },
  incident_open: { labelKey: 'Incident open' },
  awaiting_clear_passes: { labelKey: 'Awaiting clear passes' },
  baseline_stale: { labelKey: 'Baseline stale' },
  review_pending: { labelKey: 'Review pending' },
  review_unconfirmed: { labelKey: 'Review unconfirmed' },
  passes_in_window: { labelKey: 'Passes in window' },
  too_few_passes: { labelKey: 'Too few passes' },
}

export const RUN_RESULTS: CodeTable = {
  PASS: { labelKey: 'Pass', variant: 'success' },
  REJECT: { labelKey: 'Reject', variant: 'danger' },
  INCONCLUSIVE: { labelKey: 'Inconclusive', variant: 'warning' },
}

export const RUN_STATUSES: CodeTable = {
  pending: { labelKey: 'Queued', variant: 'neutral' },
  running: { labelKey: 'Running', variant: 'info' },
  succeeded: { labelKey: 'Succeeded', variant: 'success' },
  failed: { labelKey: 'Failed', variant: 'danger' },
  cancelled: { labelKey: 'Cancelled', variant: 'neutral' },
}

export const RUN_KINDS: CodeTable = {
  baseline: { labelKey: 'Registration' },
  e2e: { labelKey: 'End-to-end audit' },
  confirm: { labelKey: 'Confirm audit' },
  channel: { labelKey: 'Channel check' },
  drift: { labelKey: 'Drift check' },
  lineup_pool: { labelKey: 'LINEUP pool registration' },
  framing: { labelKey: 'Token framing measurement' },
  filler_pool: { labelKey: 'Filler corpus generation' },
}

/** Kinds whose layer results are an audit record. */
export const AUDIT_RUN_KINDS = ['e2e', 'confirm', 'channel', 'drift']
/** Kinds that register something and report their steps. */
export const REGISTRATION_RUN_KINDS = [
  'baseline',
  'lineup_pool',
  'filler_pool',
  'framing',
]
/** Registration kinds POST /runs/:id/resume accepts. */
export const RESUMABLE_RUN_KINDS = ['baseline', 'lineup_pool', 'filler_pool']

export const RUN_TRIGGERS: CodeTable = {
  scheduled: { labelKey: 'Scheduled' },
  manual: { labelKey: 'Manual' },
  reject: { labelKey: 'After a reject' },
  confirm_retry: { labelKey: 'Confirm retry' },
  e_alarm: { labelKey: 'E-value alarm' },
  passive: { labelKey: 'Passive alarm' },
  l1_flag: { labelKey: 'L1 flag' },
  l0_flag: { labelKey: 'L0 flag' },
  pending: { labelKey: 'Review opened' },
  inconsistent: { labelKey: 'Inconsistent state' },
  daily: { labelKey: 'Daily check' },
  eval: { labelKey: 'Evaluation' },
  review_recheck: { labelKey: 'Review re-check' },
}

export const DECISION_REASONS: CodeTable = {
  p_audit_below_alpha: { labelKey: 'Combined p below alpha' },
  hard_evidence: { labelKey: 'Hard evidence' },
  valid_layers: { labelKey: 'Enough valid layers' },
  too_few_valid_layers: { labelKey: 'Too few valid layers' },
  combination_failed: { labelKey: 'Combination failed' },
}

/** Audit gates and target skip codes (also used as decision reasons). */
export const AUDIT_GATES: CodeTable = {
  disabled: { labelKey: 'Audits disabled' },
  lab_instance: { labelKey: 'Lab instance' },
  not_lab: { labelKey: 'Not a lab instance' },
  no_baseline: { labelKey: 'No baseline' },
  baseline_stale: { labelKey: 'Baseline stale' },
  method_incompatible: { labelKey: 'Method incompatible' },
  target_disabled: { labelKey: 'Target disabled' },
  eval_key_missing: { labelKey: 'Evaluation key missing' },
  fillers_unavailable: { labelKey: 'Fillers unavailable' },
  log_not_ready: { labelKey: 'Log not ready' },
  bank_low: { labelKey: 'Bank low' },
  no_fresh_batches: { labelKey: 'No fresh batches' },
  account_missing: { labelKey: 'No audit account' },
  budget: { labelKey: 'Budget' },
  deferred_past_day: { labelKey: 'Deferred past the day' },
  missed_schedule: { labelKey: 'Missed schedule' },
  reference_unpriced: { labelKey: 'Reference unpriced' },
  e2e_not_configured: { labelKey: 'End-to-end audits not configured' },
  name_invalid_for_protocol: {
    labelKey: 'Name cannot be sent on the Gemini path',
  },
}

export const AUDIT_STOPS: CodeTable = {
  audit_account_unauthorized: { labelKey: 'Audit account unauthorized' },
  audit_account_unfunded: { labelKey: 'Audit account unfunded' },
  audit_account_tampered: { labelKey: 'Audit account changed' },
  reference_group_leak: {
    labelKey: 'Reference channel outside the reference group',
  },
  audit_stopped: { labelKey: 'Audit stopped' },
  e2e_origin_redirect: { labelKey: 'Site redirected the audit' },
  e2e_network_refused: { labelKey: 'Network refused' },
  audit_account_key_unreadable: { labelKey: 'Audit account key unreadable' },
  model_unavailable: { labelKey: 'Model unavailable' },
  cancelled: { labelKey: 'Cancelled' },
  budget_exhausted: { labelKey: 'Budget exhausted' },
  internal_error: { labelKey: 'Internal error' },
  interrupted: { labelKey: 'Interrupted' },
}

/** A decision reason: a decision code, else a gate or a stop code. */
export const RUN_REASONS: CodeTable = {
  ...AUDIT_STOPS,
  ...AUDIT_GATES,
  ...DECISION_REASONS,
}

export const LAYER_SKIPS: CodeTable = {
  no_fresh_batch: { labelKey: 'No fresh batch' },
  batch_revealed: { labelKey: 'Batch revealed' },
  strict_off: { labelKey: 'Strict mode off' },
  no_lineup_pool: { labelKey: 'No LINEUP pool' },
  reference_unavailable: { labelKey: 'Reference unavailable' },
  budget: { labelKey: 'Budget' },
  vendor_unsupported: { labelKey: 'Vendor not supported' },
}

export const FAILURE_CLASSES: CodeTable = {
  account_unauthorized: { labelKey: 'Unauthorized (401)' },
  account_unfunded: { labelKey: 'Account out of quota' },
  account_forbidden: { labelKey: 'Forbidden (403)' },
  model_unavailable: { labelKey: 'Model unavailable' },
  rate_limited: { labelKey: 'Rate limited' },
  origin_redirect: { labelKey: 'Redirect' },
  network_refused: { labelKey: 'Network refused' },
  transport: { labelKey: 'Transport error' },
  upstream_error: { labelKey: 'Upstream error' },
  incomplete: { labelKey: 'Incomplete answer' },
  // The runner's own classes (audit_tick.go): a slot that failed inside the
  // runner or lost its outcome, and a filler row that was not sent.
  internal: { labelKey: 'Internal error' },
  interrupted: { labelKey: 'Interrupted' },
  filler_unavailable: { labelKey: 'Fillers unavailable' },
  budget_skipped: { labelKey: 'Budget' },
}

export const INVALID_REASONS: CodeTable = {
  empty: { labelKey: 'Empty answer' },
  too_long: { labelKey: 'Too long' },
  format: { labelKey: 'Wrong format' },
  range: { labelKey: 'Out of range' },
  not_integer: { labelKey: 'Not an integer' },
  sig_digits: { labelKey: 'Too few significant digits' },
  missing: { labelKey: 'Missing line' },
  duplicate: { labelKey: 'Duplicate line' },
  error: { labelKey: 'Error answer' },
  status: { labelKey: 'Error status' },
  finish_length: { labelKey: 'Cut at the output limit' },
  finish_content_filter: { labelKey: 'Content filter' },
  finish_error: { labelKey: 'Finished with an error' },
  finish_tool_calls: { labelKey: 'Tool call instead of an answer' },
  usage_missing: { labelKey: 'Usage missing' },
  finish_not_required: { labelKey: 'Finish reason not stop' },
}

export const L1_OUTCOMES: CodeTable = {
  consistent: { labelKey: 'Consistent', variant: 'success' },
  hidden_prompt: { labelKey: 'Hidden prompt', variant: 'warning' },
  indistinguishable: { labelKey: 'Indistinguishable', variant: 'neutral' },
  mismatch: { labelKey: 'Tokenizer mismatch', variant: 'danger' },
  mixed_routing: { labelKey: 'Mixed routing', variant: 'warning' },
  inconclusive: { labelKey: 'Inconclusive', variant: 'neutral' },
}

/** Reasons of the KBF, FC, LINEUP and mix results (judge/layers.go). */
export const LAYER_REASONS: CodeTable = {
  invalid_rate_exceeded: { labelKey: 'Too many invalid answers' },
  too_few_valid: { labelKey: 'Too few valid answers' },
  no_answers: { labelKey: 'No answers' },
  invalid_reference_rates: { labelKey: 'Invalid reference rates' },
  too_few_blocks: { labelKey: 'Too few blocks' },
  bootstrap_failed: { labelKey: 'Bootstrap failed' },
  invalid_p0: { labelKey: 'Invalid self-disagreement bound' },
  combination_failed: { labelKey: 'Combination failed' },
  too_few_questions: { labelKey: 'Too few questions' },
  too_few_turns: { labelKey: 'Too few turns' },
}

/** Per-question FC notes (judge/layers.go). */
export const FC_NOTES: CodeTable = {
  single_column: { labelKey: 'Single answer column' },
  negative_count: { labelKey: 'Negative count' },
  no_reference: { labelKey: 'No reference answers' },
  too_few_answers: { labelKey: 'Too few answers' },
  no_p_value: { labelKey: 'No p-value' },
}

export const PURITY_FLAGS: CodeTable = {
  hidden_prompt: { labelKey: 'Hidden prompt' },
  l1_mismatch: { labelKey: 'L1 mismatch' },
  l1_mixed_routing: { labelKey: 'L1 mixed routing' },
  l0_failed: { labelKey: 'L0 failed' },
  l0_mismatch: { labelKey: 'L0 mismatch' },
  signature_unavailable: { labelKey: 'Signature unavailable' },
  usage_missing: { labelKey: 'Usage missing' },
  usage_inconsistent: { labelKey: 'Usage inconsistent' },
  cache_suspected: { labelKey: 'Cache suspected' },
  reasoning_absent: { labelKey: 'Reasoning absent' },
  request_errors: { labelKey: 'Request errors' },
  mixed_routing: { labelKey: 'Mixed routing' },
  latency_unstable: { labelKey: 'Latency unstable' },
  prompt_cache_absent: { labelKey: 'Prompt cache absent' },
}

export const BASELINE_STATUSES: CodeTable = {
  building: { labelKey: 'Building', variant: 'info' },
  active: { labelKey: 'Active', variant: 'success' },
  partial: { labelKey: 'Partial', variant: 'warning' },
  superseded: { labelKey: 'Superseded', variant: 'neutral' },
  stale: { labelKey: 'Stale', variant: 'warning' },
  failed: { labelKey: 'Failed', variant: 'danger' },
}

export const BATCH_STATUSES: CodeTable = {
  draft: { labelKey: 'Draft' },
  committed: { labelKey: 'Committed' },
  active: { labelKey: 'Active' },
  retired: { labelKey: 'Retired' },
  revealed: { labelKey: 'Revealed' },
  discarded: { labelKey: 'Discarded' },
}

export const REGISTRATION_STEPS: CodeTable = {
  l1: { labelKey: 'L1 token counts' },
  kbf_generation: { labelKey: 'KBF question generation' },
  kbf_discrimination: { labelKey: 'KBF discrimination' },
  kbf_stability: { labelKey: 'KBF stability' },
  kbf_self_check: { labelKey: 'KBF self-check' },
  kbf_fresh: { labelKey: 'KBF fresh answers' },
  kbf_substitution: { labelKey: 'KBF substitution' },
  fc_generation: { labelKey: 'FC question generation' },
  fc_derivation: { labelKey: 'FC derivation' },
  fc_reference: { labelKey: 'FC reference answers' },
  fc_holdout: { labelKey: 'FC holdout' },
  fc_substitution: { labelKey: 'FC substitution' },
  l3: { labelKey: 'L3 protocol shape' },
  l0: { labelKey: 'L0 signatures' },
  calibration: { labelKey: 'Calibration' },
  framing: { labelKey: 'Token framing' },
}

/**
 * The step codes a registration, LINEUP pool or filler corpus run reports
 * (service/fingerprint/registration*.go), with the plan's step names.
 */
const REGISTRATION_RUN_STEPS: CodeTable = {
  ...REGISTRATION_STEPS,
  l1_target: { labelKey: 'L1 token counts: target model' },
  kbf_select: { labelKey: 'KBF question selection' },
  kbf_self: { labelKey: 'KBF self-check' },
  fc_generate: { labelKey: 'FC question generation' },
  finalize: { labelKey: 'Finalize baseline' },
  filler_topics: { labelKey: 'Filler topic generation' },
  filler_shuffle: { labelKey: 'Filler order shuffle' },
  filler_seal: { labelKey: 'Filler corpus sealing' },
  lineup_plan: { labelKey: 'LINEUP session planning' },
  lineup_batches: { labelKey: 'LINEUP batch sealing' },
}

/**
 * Step codes numbered per discriminator, round, pass, question or group:
 * each capture of `pattern` fills the parameter of the same position.
 */
const NUMBERED_RUN_STEPS: ReadonlyArray<{
  pattern: RegExp
  labelKey: string
  params: readonly string[]
}> = [
  {
    pattern: /^l1_disc_(\d+)$/,
    labelKey: 'L1 token counts: discriminator {{id}}',
    params: ['id'],
  },
  {
    pattern: /^kbf_r(\d+)_generate$/,
    labelKey: 'KBF round {{round}}: question generation',
    params: ['round'],
  },
  {
    pattern: /^kbf_r(\d+)_discriminate$/,
    labelKey: 'KBF round {{round}}: discrimination',
    params: ['round'],
  },
  {
    pattern: /^kbf_r(\d+)_stability$/,
    labelKey: 'KBF round {{round}}: stability',
    params: ['round'],
  },
  {
    pattern: /^kbf_fresh_(\d+)$/,
    labelKey: 'KBF fresh answers, pass {{pass}}',
    params: ['pass'],
  },
  {
    pattern: /^kbf_subst_disc_(\d+)_(\d+)$/,
    labelKey: 'KBF substitution: discriminator {{id}}, pass {{pass}}',
    params: ['id', 'pass'],
  },
  {
    pattern: /^fc_q(\d+)$/,
    labelKey: 'FC question {{number}}',
    params: ['number'],
  },
  {
    pattern: /^filler_g(\d+)$/,
    labelKey: 'Filler item generation, group {{number}}',
    params: ['number'],
  },
  {
    pattern: /^lineup_g(\d+)$/,
    labelKey: 'LINEUP session generation, group {{number}}',
    params: ['number'],
  },
]

/**
 * The translated label of a plan or run step; numbers lose their leading
 * zeros ("kbf_r02_stability" is round 2). A code it does not know shows as
 * is.
 */
export function registrationStepLabel(t: TFunction, code: string) {
  if (Object.hasOwn(REGISTRATION_RUN_STEPS, code)) {
    return t(REGISTRATION_RUN_STEPS[code].labelKey)
  }
  for (const step of NUMBERED_RUN_STEPS) {
    const match = step.pattern.exec(code)
    if (!match) continue
    const params = Object.fromEntries(
      step.params.map((name, i) => [name, String(Number(match[i + 1]))])
    )
    return t(step.labelKey, params)
  }
  return code
}

export const PASSIVE_DETECTORS: CodeTable = {
  token_mismatch: { labelKey: 'Token mismatch' },
  token_offset: { labelKey: 'Token offset' },
  latency_shift: { labelKey: 'Latency shift' },
  latency_cv: { labelKey: 'Latency variation' },
  prompt_cache_absent: { labelKey: 'Prompt cache absent' },
  reasoning_absent: { labelKey: 'Reasoning absent' },
  usage_missing: { labelKey: 'Usage missing' },
}

export const PASSIVE_METRICS: CodeTable = {
  ttft: { labelKey: 'Time to first token' },
  tps: { labelKey: 'Tokens per second' },
  tps_ns: { labelKey: 'Tokens per second (non-streamed)' },
}

/** The detectors whose alarms carry a metric after a colon. */
const METRIC_DETECTORS = new Set(['latency_shift', 'latency_cv'])

/**
 * The detector values alarms are stored, and filtered, with: a latency
 * detector once per metric ("latency_shift:ttft").
 */
export const PASSIVE_DETECTOR_VALUES = Object.keys(PASSIVE_DETECTORS).flatMap(
  (detector) =>
    METRIC_DETECTORS.has(detector)
      ? Object.keys(PASSIVE_METRICS).map((metric) => `${detector}:${metric}`)
      : [detector]
)

/** A detector code, with the metric of a latency detector ("latency_shift:ttft"). */
export function detectorLabel(t: TFunction, code: string) {
  const [detector, metric] = code.split(':', 2)
  const label = codeLabel(t, PASSIVE_DETECTORS, detector)
  return metric ? `${label} (${codeLabel(t, PASSIVE_METRICS, metric)})` : label
}

export const PASSIVE_ACTIONS: CodeTable = {
  flag_only: { labelKey: 'Flag only' },
  baseline_stale: { labelKey: 'Baseline stale' },
  target_skipped: { labelKey: 'Target skipped' },
  cooldown: { labelKey: 'Cooldown' },
  capped: { labelKey: 'Daily cap reached' },
  confirm_enqueued: { labelKey: 'Confirm audit queued' },
  confirm_joined: { labelKey: 'Joined a confirm audit' },
  enqueue_failed: { labelKey: 'Queueing failed' },
}

export const INCIDENT_EVENTS: CodeTable = {
  opened: { labelKey: 'Opened' },
  action: { labelKey: 'Action recorded' },
  recovered: { labelKey: 'Recovered' },
  resolved: { labelKey: 'Resolved' },
}

export const INCIDENT_ACTIONS: CodeTable = {
  channel_diagnosis: { labelKey: 'Channel check' },
  channel_disabled: { labelKey: 'Channel disabled' },
  channel_removed: { labelKey: 'Channel removed' },
  route_changed: { labelKey: 'Route changed' },
  upstream_contacted: { labelKey: 'Upstream contacted' },
  other: { labelKey: 'Other' },
}

/** The incident actions root may record (audit_state.go adminIncidentActions). */
export const ADMIN_INCIDENT_ACTIONS = [
  'channel_disabled',
  'channel_removed',
  'route_changed',
  'upstream_contacted',
  'other',
] as const

export const OVERVIEW_WARNINGS: CodeTable = {
  log_not_initialized: { labelKey: 'Transparency log is not initialized' },
  method_without_audit_suite: {
    labelKey: 'The active method has no audit suite',
  },
  e2e_base_url_missing: { labelKey: 'End-to-end base URL is missing' },
  no_audit_account: { labelKey: 'No audit account' },
  baseline_stale: { labelKey: 'A baseline is stale' },
  fillers_not_configured: { labelKey: 'Fillers are not configured' },
  anchor_overdue: { labelKey: 'Anchoring is overdue' },
  lineup_review_pending: { labelKey: 'LINEUP batches await review' },
  root_notice_unreachable: { labelKey: 'Root cannot receive notices' },
  reference_unpriced: { labelKey: 'A reference has no price' },
  interval_needs_method: {
    labelKey: 'Audits every N days need a newer method',
  },
  relay_targets_in_public_log: {
    labelKey: 'The public log publishes the verdicts of relay names',
  },
  target_name_invalid_for_protocol: {
    labelKey:
      'A site name cannot be sent on the Gemini path; its audits are skipped',
  },
  restricted_names_in_public_log: {
    labelKey:
      'The public log names site names that not every user group serves',
  },
}

export const REFERENCE_SOURCES: CodeTable = {
  official: { labelKey: 'Official API' },
  openrouter: { labelKey: 'OpenRouter' },
}

export const REFERENCE_ROLES: CodeTable = {
  reference: { labelKey: 'Reference' },
  discriminator: { labelKey: 'Discriminator' },
}

/** Vendors, shown by their brand names. */
export const VENDORS = ['openai', 'anthropic', 'google'] as const
export const VENDOR_NAMES: Record<string, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  google: 'Google',
}

/** Protocols an audit target may override its baseline's with. */
export const AUDIT_PROTOCOLS = [
  'openai_chat',
  'openai_responses',
  'anthropic',
  'gemini',
] as const

/** Option keys the status section reads and saves. */
export const OPTION_KEYS = {
  publicStatus: 'fingerprint_setting.public_status_enabled',
  e2eBudget: 'fingerprint_setting.daily_e2e_usd_budget',
  referenceBudget: 'fingerprint_setting.daily_reference_usd_budget',
} as const

/** Upper bound of a daily USD cap (fingerprint_setting.go). */
export const MAX_DAILY_BUDGET_USD = 100000
/** Upper bound of a registration's max_usd (registration_plan.go). */
export const MAX_REGISTRATION_USD = 10000
