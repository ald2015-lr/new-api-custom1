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
// Response and request types of the fingerprint admin API the model audit
// console uses (/api/fingerprints/admin/*).

/** The `{success, message, message_key, message_params, data}` envelope. */
export type ApiEnvelope<T> = {
  success: boolean
  message?: string
  message_key?: string
  message_params?: Record<string, unknown>
  data?: T
}

/** A server page (`common.PageInfo`). */
export type PageData<T> = {
  page: number
  page_size: number
  total: number
  items: T[] | null
}

/** A console message the server sends as a key with params. */
export type ServerMessage = {
  key: string
  params?: Record<string, unknown>
}

// ---------------------------------------------------------------------------
// Overview, budget, model status
// ---------------------------------------------------------------------------

export type OverviewBudget = {
  pool: string
  cap_tokens: number
  cap_usd: number
  reserved_tokens: number
  reserved_usd: number
  spent_tokens: number
  spent_usd: number
  requests: number
  estimated_requests: number
}

export type AdminOverview = {
  enabled: boolean
  public_log_enabled: boolean
  budget_unit: string
  budget_today: OverviewBudget[]
  warnings: string[]
}

export type BudgetDay = {
  day_start: number
  pool: string
  reserved_tokens: number
  reserved_usd: number
  spent_tokens: number
  spent_usd: number
  requests: number
}

export type BudgetAmount = { tokens: number; usd: number }

export type TargetBudget = {
  target_id: number
  model: string
  per_audit: BudgetAmount
  ref_per_audit: BudgetAmount
  audits_per_day: number
  per_day: BudgetAmount
  ref_per_day: BudgetAmount
}

export type BudgetResponse = {
  today: number
  from: number
  days: BudgetDay[] | null
  unit: string
  caps: {
    e2e_tokens: number
    reference_tokens: number
    e2e_usd: number
    reference_usd: number
  }
  targets: TargetBudget[] | null
}

export type ModelStatusRow = {
  id: number
  model_key: string
  path: string
  state: string
  reason: string
  since: number
  last_run_at: number
  runs_7d: number
  pass_7d: number
  baseline_id: number
  baseline_source: string
  audit_target_id: number
  notes: unknown
}

// ---------------------------------------------------------------------------
// Audit targets and suggestions (spec 4.1, 4.2)
// ---------------------------------------------------------------------------

export type AuditTarget = {
  id: number
  model_key: string
  public_name: string
  baseline_model_key: string
  relay: boolean
  family: string
  audit_group: string
  audit_protocol: string
  audits_per_day: number
  audit_interval_days: number
  enabled: boolean
  created_at: number
  updated_at: number
  /** Planner view, set for enabled targets in the list only. */
  baseline_id?: number
  baseline_stale?: boolean
  skip?: string
}

export type AuditTargetRequest = {
  model_key?: string
  public_name?: string
  baseline_model_key?: string
  relay?: boolean
  audit_group?: string
  audits_per_day?: number
  audit_interval_days?: number
  audit_protocol?: string
  enabled?: boolean
}

export type SuggestionTarget = {
  id: number
  model_key: string
  baseline_model_key: string
  legacy: boolean
}

export type SuggestionChannel = {
  channel_id: number
  channel_name: string
  upstream_model: string
  mapping_error: '' | 'unreadable' | 'cycle'
}

export type SuggestionRef = {
  id: number
  role: string
  source_type: string
  vendor: string
  upstream_model: string
}

export type SuggestionBaseline = {
  id: number
  status: string
  fresh: boolean
  source_type: string
  protocol: string
}

export type BaselineKeySuggestion = {
  baseline_model_key: string
  evidence: string[]
  channels: number
  references: SuggestionRef[]
  baseline: SuggestionBaseline | null
  sharing_targets: number
}

export type TargetSuggestion = {
  name: string
  stripped_name: string
  served: boolean
  auditable: boolean
  not_auditable_reason: '' | 'name_invalid'
  gemini_name_valid: boolean
  audit_group: string
  audit_account_active: boolean
  existing_target: SuggestionTarget | null
  suggested_vendor: string
  channels: SuggestionChannel[]
  suggestions: BaselineKeySuggestion[]
  unmatched: string[]
}

export type ChannelDiagnosis = {
  channel_id: number
  channel_name: string
  run_id: number
  trigger: string
  status: string
  result: string
  decision_reason: string
  p_audit: number | null
  kbf_p: number | null
  fc_p: number | null
  l1_outcome?: string
  purity_flags: string[] | null
  skipped?: Record<string, string>
  scheduled_at: number
  finished_at: number
}

// ---------------------------------------------------------------------------
// Runs (spec 4.4)
// ---------------------------------------------------------------------------

export type RunPurityFlag = {
  name: string
  value?: number
  source?: string
}

export type AuditRequestStats = {
  planned: number
  sent: number
  answered: number
  invalid: number
  failed: number
  skipped?: number
  failure_classes?: Record<string, number>
  invalid_reasons?: Record<string, number>
}

export type AuditRecord = {
  version: string
  protocol: string
  modes: { l1: string; lineup: string; l0: string }
  requests: AuditRequestStats
  l1?: {
    mode: string
    result: {
      outcome: string
      delta: number
      compatible: string[] | null
      invalid: number
      compared: number
    }
  }
  kbf?: {
    batch_id: string
    result: {
      n: number
      k: number
      invalid: number
      invalid_rate: number
      p: number
      inconclusive: boolean
      reason?: string
    }
  }
  fc?: {
    batch_id: string
    result: {
      p: number
      questions: number
      untested: string[] | null
      notes: Record<string, string> | null
      inconclusive: boolean
      reason?: string
    }
  }
  lineup?: {
    batch_id: string
    evidence: string
    result: {
      k: number
      invalid: number
      p: number
      inconclusive: boolean
      reason?: string
    }
  }
  l0?: { verdict: string; reason: string; mode: string }
  decision: {
    result: string
    p_audit: number
    hard_evidence: string[] | null
    valid_layers: number
    reason: string
  }
  skipped?: Record<string, string>
  stop?: string
  notes?: string[] | null
  drift?: {
    l1?: { planned: number; valid: number; changed: string[] | null }
    kbf?: { p0_registered: number; k: number; n: number; p0_remeasured: number }
  }
}

export type RegistrationStep = {
  name: string
  requests: number
  input_tokens: number
  output_tokens: number
  cost_usd: number
  finished_at?: number
}

/**
 * fp_runs.progress: a registration's (steps, current, completed) or an
 * audit's (stopped, stop_class, stop_status). Every member is optional.
 */
export type RunProgress = {
  current?: string
  completed?: string[] | null
  requests?: number
  steps?: RegistrationStep[] | null
  error_message?: ServerMessage
  stopped?: string
  stop_class?: string
  stop_status?: number
  planned?: number
  sent?: number
  answered?: number
}

export type Run = {
  id: number
  kind: string
  path: string
  model_key: string
  reference_id: number
  audit_target_id: number
  baseline_id: number
  trigger_kind: string
  trigger_ref: string
  created_at: number
  scheduled_at: number
  started_at: number
  finished_at: number
  status: string
  result: string
  decision_reason: string
  p_audit: number
  error: string
  cost_estimate: number
  purity_flags: RunPurityFlag[] | null
  attribution: {
    top: string
    ok: boolean
    posterior: Record<string, number> | null
  } | null
  /**
   * The substitution rate estimate, stored only when it is valid: `eps`
   * when a model was attributed (named in `model`), otherwise the range
   * `eps_min`..`eps_max` over the discriminators.
   */
  mix_estimate: {
    eps?: number
    eps_min?: number
    eps_max?: number
    lo: number
    hi: number
    g1_source?: string
    model?: string
    n: number
    r_bar: number
  } | null
  progress: RunProgress | null
  /** Detail only (GET /runs/:id). */
  audit?: AuditRecord
  channel_runs?: ChannelDiagnosis[]
  channel_id?: number
  channel_name?: string
}

export type RunListParams = {
  kind?: string
  modelKey?: string
  page: number
  pageSize: number
}

// ---------------------------------------------------------------------------
// References, registration, baselines, batches (spec 4.3)
// ---------------------------------------------------------------------------

export type ParamsProfile = {
  reasoning_effort?: string
  thinking?: string
  temperature?: number
  omit_temperature?: boolean
}

export type ReferenceProfile = {
  upstream_model?: string
  audit: ParamsProfile
  variant: ParamsProfile
  limits: Record<string, unknown>
}

export type Reference = {
  id: number
  model_key: string
  source_type: string
  vendor: string
  protocol: string
  channel_id: number
  has_api_key: boolean
  params_profile: ReferenceProfile | null
  price_input_per_m: number
  price_output_per_m: number
  role: string
  discriminator_ids: number[] | null
  enabled: boolean
}

export type ReferenceRequest = {
  model_key?: string
  source_type?: string
  vendor?: string
  api_key?: string
  upstream_model?: string
  reasoning?: boolean
  params_profile?: unknown
  price_input_per_m?: number
  price_output_per_m?: number
  role?: string
  discriminator_ids?: number[]
  enabled?: boolean
}

export type RegistrationOptions = {
  layers?: string[] | null
  kbf_domains?: string[] | null
  kbf_target_items?: number
  fc_questions?: number
  max_usd?: number
}

export type PlanStep = {
  name: string
  requests: number
  input_tokens: number
  output_tokens: number
  cost_usd: number
}

export type RegistrationPlan = {
  reference_id: number
  model_key: string
  options: RegistrationOptions
  activates: boolean
  steps: PlanStep[] | null
  requests: number
  input_tokens: number
  output_tokens: number
  cost_usd: number
  max_usd: number
  hash: string
  fc_questions_per_batch: number
  fc_batches_max: number
}

export type Baseline = {
  id: number
  reference_id: number
  model_key: string
  source_type: string
  method_version: string
  captured_at: number
  status: string
}

export type ProbeBatch = {
  id: number
  batch_id: string
  layer: string
  model_key: string
  baseline_id: number
  status: string
  uses: number
}

// ---------------------------------------------------------------------------
// Alarms and incidents
// ---------------------------------------------------------------------------

export type PassiveAlarm = {
  id: number
  model_key: string
  channel_id: number
  detector: string
  flag: string
  action: string
  p_value: number
  created_at: number
}

export type IncidentActionEntry = {
  at: number
  kind: string
  action?: string
  note?: string
}

export type Incident = {
  id: number
  model_key: string
  opened_at: number
  resolved_at: number
  recovered_at: number
  /** Detail only (GET /incidents/:id); null in the list. */
  actions: IncidentActionEntry[] | null
}

export type AlarmListParams = {
  modelKey?: string
  detector?: string
  page: number
  pageSize: number
}
