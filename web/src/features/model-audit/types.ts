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
  /** Spec 4.8; absent on a server older than the easy setup. */
  targets?: {
    /** Deep comparison on. */
    enabled: number
    without_active_account: number
    pending_enable: number
    ready_to_enable: number
    total?: number
    quick_on?: number
    deep_waiting?: number
    /** Names with neither quick checks nor deep comparison. */
    unaudited?: number
  }
  quick_check?: {
    enabled: boolean
    check_set: string
    pending: number
    running: number
    fresh_days?: number
    daily_usd_budget?: number
  }
  /** Listed names per public state, as users see them. */
  public_counts?: Partial<Record<string, number>>
  /** Listed names per deciding basis. */
  public_basis?: { deep: number; quick: number }
  quick_coverage?: QuickCoverage
  registration_queue?: { queued: number; dropped_recently: number }
  setup?: {
    /** First undone step; '' when every needed step is done. */
    next_step: SetupStep | ''
    quick_ready: boolean
    audit_ready: boolean
    deep_next_step?: SetupStep | ''
    deep_needed?: boolean
  }
}

/** How far the daily quick checks get with today's budget. */
export type QuickCoverage = {
  /** Quick-on names minus unsupported and alias names. */
  eligible: number
  unsupported: number
  alias: number
  never_checked: number
  stale: number
  checked_7d: number
  checks_7d: number
  planned_today: number
  /** Days a full round takes with today's budget. */
  cycle_days: number
  fresh_days: number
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
    quick_usd?: number
    quick_tokens?: number
  }
  targets: TargetBudget[] | null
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
  /** Saved before its baseline was ready: kept off until enabled. */
  pending_enable?: boolean
  /** Included in the daily quick checks. */
  quick_check?: boolean
  /** List only: a pending target whose checks pass now. */
  ready?: boolean
  ready_error?: ServerMessage | null
  /** List only: skip bank_low and committed batches await anchoring. */
  bank_waiting_anchor?: boolean
  /** List only: vendor bucket of the name's own claim. */
  vendor?: string
  /** List only: the name's site-path quick checks. */
  quick?: AuditTargetQuick
  /** List only: what users see on the model status page. */
  public?: AuditTargetPublic
  /** List only: the deep comparison state (e2e). */
  deep_status?: AuditTargetDeepStatus
  /** The model key has a state in the transparency log. */
  logged_state?: boolean
  /** Planner view, set for enabled targets in the list only. */
  baseline_id?: number
  baseline_stale?: boolean
  skip?: string
}

/** The quick checks of one site name (site path). */
export type AuditTargetQuick = {
  /** Newest succeeded check, or null. */
  reading: QuickCheckBrief | null
  /** Newest finished check when newer than the reading (cancelled, failed). */
  attempt: QuickCheckBrief | null
  /** Scheduled time of its pending check; 0 when none. */
  next_at: number
  running: boolean
  /** The name's claim is one quick checks can judge. */
  supported: boolean
  /** The name does not say which model it is. */
  alias: boolean
}

/** A name's public state, as the user page shows it. */
export type AuditTargetPublic = {
  /** false: users do not see the name (no check is on). */
  listed: boolean
  paused: boolean
  state: string
  reason: string
  basis: '' | 'deep' | 'quick'
  last_checked_day: string
  event_day: string
  clear_passes: number
}

export type AuditTargetDeepStatus = {
  state: string
  reason: string
  last_run_at: number
  runs_7d: number
  pass_7d: number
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
  enable_when_ready?: boolean
  quick_check?: boolean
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
  /** Where its API key comes from (spec 4.2); absent on an older server. */
  key_source?: KeySource
}

export type KeySource = 'own' | 'channel' | 'vendor' | 'none'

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

// ---------------------------------------------------------------------------
// Vendor keys (spec 4.2)
// ---------------------------------------------------------------------------

export type VendorKeySource = 'openrouter' | 'openai' | 'anthropic' | 'google'

export type VendorKeyCheckStatus =
  | ''
  | 'ok'
  | 'unauthorized'
  | 'unreachable'
  | 'error'

export type VendorKeyView = {
  source: VendorKeySource
  configured: boolean
  /** "…" and the key's last four characters; the key is never sent. */
  key_hint: string
  updated_at: number
  last_check_at: number
  last_check_status: VendorKeyCheckStatus
  references_using: number
  /** Configured items: whether the answering server could open the key. */
  readable?: boolean
}

/** GET /vendor-keys: the four sources, the data key state and the node. */
export type VendorKeys = {
  items: VendorKeyView[]
  data_key_ok: boolean
  node: string
}

// ---------------------------------------------------------------------------
// Site model names, bulk add, enable-ready (spec 4.3, 4.4)
// ---------------------------------------------------------------------------

export type SiteModelChannel = {
  id: number
  upstream_model: string
  mapping_error: '' | 'unreadable' | 'cycle'
}

export type SiteModelTarget = {
  id: number
  enabled: boolean
  pending_enable: boolean
  quick_check: boolean
}

export type SiteModelName = {
  name: string
  auditable: boolean
  not_auditable_reason: '' | 'name_invalid'
  evidence: string
  /** All channels serving the name; `channels` holds at most 5. */
  channel_count: number
  channels: SiteModelChannel[]
  /** Not served to every group while the public log is on. */
  restricted: boolean
  target: SiteModelTarget | null
  /** Quick checks can judge the name's claim. */
  quick_supported?: boolean
  /** The name does not say which model it is. */
  quick_alias?: boolean
}

export type SiteModelBaseline = { id: number; status: string; fresh: boolean }

export type SiteModelGroup = {
  /** '' for the names whose real model was not detected. */
  real_model: string
  vendor: string
  baseline: SiteModelBaseline | null
  reference_ids: number[]
  names: SiteModelName[]
}

export type SiteModelList = {
  audit_group: string
  /** Every matching name, also beyond the 5000 sent. */
  total: number
  built_at: number
  groups: SiteModelGroup[]
  /** Channel id → name, sent once for all names. */
  channel_names: Record<string, string>
  public_log_enabled: boolean
}

export type BulkTargetsRequest = {
  names: string[]
  audit_group: string
  /** Honoured only with deep. */
  relay: boolean
  quick_check: boolean
  /** Also turn on deep comparison (waits for a baseline when none). */
  deep: boolean
}

export type BulkCreatedTarget = {
  id: number
  public_name: string
  enabled: boolean
  pending_enable: boolean
  baseline_model_key: string
  not_ready?: ServerMessage | null
}

export type SkippedName = { name: string; reason: string }

export type BulkTargetsResult = {
  created: BulkCreatedTarget[]
  skipped: SkippedName[]
  enabled_count: number
  pending_count: number
  /** Names saved enabled while audits are on: their daily audits start. */
  audits_start?: number
  /** Created names with quick checks on. */
  quick_count?: number
}

/** POST /audit-targets/bulk-update. */
export type BulkUpdateRequest = {
  ids: number[]
  quick_check?: boolean
  deep?: boolean
  /** Only together with deep: true. */
  relay?: boolean
}

export type BulkUpdateResult = {
  updated: number
  deep_enabled: number[]
  deep_waiting: number[]
  deep_stopped: number[]
  annotated: number
  annotation_failed: string[]
  failed: { id: number; public_name: string; error: ServerMessage }[]
}

export type EnableReadyResult = {
  enabled: number[]
  failed: { id: number; public_name: string; error: ServerMessage }[]
}

// ---------------------------------------------------------------------------
// Catalog and one-click setup (spec 4.5)
// ---------------------------------------------------------------------------

/** A server message, or its English text (catalog errors). */
export type MessageLike = ServerMessage | string | null | undefined

export type CatalogItem = {
  id: string
  name: string
  vendor: string
  input_per_m: number
  output_per_m: number
  request_usd: number
  context_length: number
  created: number
}

export type CatalogState = {
  available: boolean
  fetched_at: number
  error: MessageLike
}

export type CatalogSearch = CatalogState & { items: CatalogItem[] | null }

export type ProposalPrices = {
  input_per_m: number
  output_per_m: number
  known: boolean
}

export type ProposalDiscriminator = {
  model_key: string
  upstream_model: string
  prices: ProposalPrices
  reference_id: number
  exists: boolean
  rule: string
}

export type SetupProposal = {
  model_key: string
  vendor: string
  names: string[]
  evidence: string[]
  source_type: 'official' | 'openrouter'
  source_reason: string
  key_configured: boolean
  upstream_model: string
  provider_only: string[] | null
  provider_ok: boolean | null
  prices: ProposalPrices
  reference: { id: number; exists: boolean; key_source: string }
  discriminator: ProposalDiscriminator | null
  baseline: SiteModelBaseline | null
  blockers: string[] | null
  notes: string[] | null
}

export type ProposeResult = {
  catalog: CatalogState
  data_key_ok: boolean
  proposals: SetupProposal[]
  skipped: SkippedName[] | null
}

export type ApplySetupRequest = {
  model_key: string
  vendor: string
  source_type: string
  upstream_model: string
  provider_only: string[]
  price_input_per_m: number
  price_output_per_m: number
  reasoning: boolean
  reference_id: number
  discriminator: {
    reference_id: number
    model_key: string
    upstream_model: string
    price_input_per_m: number
    price_output_per_m: number
  }
  names: string[]
  audit_group: string
  relay: boolean
  quick_check: boolean
  options: { max_usd: number; fc_questions: number }
}

export type ApplySetupResult = {
  reference: Reference & { created: boolean; changed?: boolean }
  discriminator: Reference & { created: boolean }
  targets: {
    id: number
    public_name: string
    enabled: boolean
    pending_enable: boolean
    created: boolean
  }[]
  skipped_names: SkippedName[] | null
  baseline: SiteModelBaseline | null
  plan: RegistrationPlan | null
  plan_error: ServerMessage | null
}

export type RegisterQueueItem = {
  reference_id: number
  plan_hash: string
  options: RegistrationOptions
}

export type RegisterRequest = {
  items: RegisterQueueItem[]
  confirm_total_usd: number
}

export type RegisterResult = {
  started: { reference_id: number; run_id: number } | null
  queued: number[]
}

export type RegistrationQueueStatus =
  | 'queued'
  | 'starting'
  | 'started'
  | 'dropped'
  | 'cancelled'

export type RegistrationQueueEntry = {
  id: number
  reference_id: number
  model_key: string
  source_type: string
  plan_hash: string
  confirmed_usd: number
  status: RegistrationQueueStatus
  queued_at: number
  run_id: number
  error: ServerMessage | null
  updated_at: number
}

// ---------------------------------------------------------------------------
// Setup status (spec 4.6)
// ---------------------------------------------------------------------------

export type SetupStep =
  | 'data_key'
  | 'e2e_base_url'
  | 'audit_account'
  | 'fund_account'
  | 'vendor_keys'
  | 'method'
  | 'log_keys'
  | 'log_init'
  | 'enable'
  | 'quick_daily'

export type SetupStatus = {
  node: string
  data_key: {
    ok: boolean
    source: '' | 'env' | 'crypto_secret'
    error: ServerMessage | null
    vendor_keys_readable: boolean
  }
  log_keys: {
    signer_ok: boolean
    anchor_ok: boolean
    origin: string
    errors: Record<string, ServerMessage> | null
  }
  e2e: {
    base_url: string
    valid: boolean
    policy: string
    lab_override: boolean
    suggested: string
  }
  budgets: {
    unit: string
    e2e_usd: number
    reference_usd: number
    quick_usd: number
    registration_max_usd: number
    e2e_tokens?: number
    reference_tokens?: number
  }
  audit_account: {
    group: string
    exists: boolean
    id: number
    user_id: number
    username: string
    quota: number
    low_balance_quota: number
    last_check_status: string
  }
  vendor_keys: Record<VendorKeySource, boolean>
  /** A vendor key or any reference exists: a source to register from. */
  have_source?: boolean
  method: {
    active_version: string
    has_audit_suite: boolean
    settings_changed: boolean
    baselines: number
  }
  log: { initialized: boolean; tree_size: number }
  notices_reachable: boolean
  enabled: boolean
  quick_check_enabled: boolean
  quick_ready: boolean
  audit_ready: boolean
  /**
   * First undone quick step, then (while deep comparison is needed) the
   * first undone deep step; '' when every needed step is done.
   */
  next_step: SetupStep | ''
  /** Some name has deep comparison on or waiting. */
  deep_needed?: boolean
  /** First undone step of the deep track; '' when none. */
  deep_next_step?: SetupStep | ''
  /** The master switch and scheduled quick checks are on. */
  quick_daily_ready?: boolean
}

// ---------------------------------------------------------------------------
// Quick checks (spec 4.7)
// ---------------------------------------------------------------------------

export type QuickCheckPath = 'site' | 'channel'
export type QuickCheckSet = 'lite' | 'standard'

export type QuickCheckBrief = {
  id: number
  path: QuickCheckPath
  channel_id: number
  status: string
  verdict: string
  detected_family: string
  detected_model: string
  strength: string
  finished_at: number
  channel_name?: string
  /** consistent | finding | inconclusive | mapping_differs | no_reading | unsupported | '' */
  reading?: string
  trigger_kind?: string
}

/** fp_quick_checks.signals: codes, counts and model ids only. */
export type QuickCheckSignals = {
  engine?: string
  set?: string
  path?: string
  claim?: { family?: string; generation?: string; model?: string }
  tokenizer?: {
    ref_tokens?: number
    inflated?: boolean
    n?: number
    d?: Record<string, number> | null
    claude?: {
      tokenizer?: string | null
      reason?: string | null
      evaluated?: number
      old_hits?: number
      new_hits?: number
    } | null
    gemini?: {
      cls?: string | null
      sub?: string | null
      hits?: number
      evaluated?: number
      reason?: string | null
    } | null
    local_count?: string
  } | null
  requests?: { planned?: number; sent?: number; answered?: number }
  [signal: string]: unknown
}

export type QuickCheckView = QuickCheckBrief & {
  target_id: number
  public_name: string
  audit_group: string
  check_set: string
  trigger_kind: string
  claimed_family: string
  claimed_model: string
  decisive: string[] | null
  abstain: string[] | null
  requests_planned: number
  requests_sent: number
  tokens_used: number
  cost_usd: number
  estimate_usd: number
  price_basis: string
  error: ServerMessage | null
  created_at: number
  started_at: number
  engine_version?: string
  /** GET /quick-checks/:id only. */
  signals?: QuickCheckSignals | null
}

export type QuickCheckLatest = {
  target_id: number
  public_name: string
  site: QuickCheckBrief | null
  channels: QuickCheckBrief[] | null
  active: {
    id: number
    path: QuickCheckPath
    channel_id: number
    status: string
    trigger_kind?: string
    scheduled_at?: number
  }[]
}

export type QuickCheckListParams = {
  targetId?: number
  status?: string
  page: number
  pageSize: number
}

/** The path a request names: one site-path check, or one per channel. */
export type QuickCheckRequestPath = 'site' | 'channels'

export type QuickCheckEstimateRequest = {
  target_ids?: number[]
  names?: string[]
  audit_group?: string
  path: QuickCheckRequestPath
  check_set: QuickCheckSet
  daily: boolean
}

export type QuickCheckEstimateItem = {
  target_id: number
  public_name: string
  claimed_family: string
  claimed_model: string
  channels: number
  requests_max: number
  price_basis: string
  per_call_usd: number
  input_per_m: number
  output_per_m: number
  estimate_usd: number
  estimate_known: boolean
  skip: string
  /** Expected cost with the observed padding (daily estimate). */
  typical_usd?: number
}

export type QuickCheckEstimate = {
  items: QuickCheckEstimateItem[]
  total_requests_max: number
  total_usd: number
  unknown_price_names: number
  budget: {
    unit: string
    cap_usd: number
    cap_tokens: number
    spent_today_usd: number
    reserved_today_usd: number
  }
  fits_today: boolean
  raise_cap_to_usd?: number
  over_cap_names?: number
  audit_account?: { group: string; balance_usd: number; covers: boolean }
  /** Daily estimate: names planned today, of them re-checks. */
  planned_names?: number
  recheck_names?: number
  /** Days a full round takes with today's budget. */
  cycle_days?: number
}

export type StartQuickChecksRequest = {
  target_ids: number[]
  path: QuickCheckRequestPath
  check_set: QuickCheckSet
  confirm_usd: number
  confirm_unknown_price: boolean
}

export type StartQuickChecksResult = {
  check_ids: number[]
  skipped: { target_id: number; reason: string }[] | null
}
