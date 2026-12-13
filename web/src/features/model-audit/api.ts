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
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import { mergeEstimates } from './lib/quick-check'
import { mergeProposeResults } from './lib/quick-setup'
import type {
  AdminOverview,
  AlarmListParams,
  ApiEnvelope,
  ApplySetupRequest,
  ApplySetupResult,
  AuditTarget,
  AuditTargetRequest,
  Baseline,
  BudgetResponse,
  BulkTargetsRequest,
  BulkTargetsResult,
  BulkUpdateRequest,
  BulkUpdateResult,
  CatalogSearch,
  ChannelDiagnosis,
  EnableReadyResult,
  Incident,
  PageData,
  PassiveAlarm,
  ProbeBatch,
  ProposeResult,
  QuickCheckEstimate,
  QuickCheckEstimateRequest,
  QuickCheckLatest,
  QuickCheckListParams,
  QuickCheckView,
  Reference,
  ReferenceRequest,
  RegisterRequest,
  RegisterResult,
  RegistrationOptions,
  RegistrationPlan,
  RegistrationQueueEntry,
  Run,
  RunListParams,
  SetupStatus,
  SiteModelList,
  StartQuickChecksRequest,
  StartQuickChecksResult,
  TargetSuggestion,
  VendorKeys,
  VendorKeySource,
  VendorKeyView,
} from './types'

const BASE = '/api/fingerprints/admin'

/** Per-request limits of the server (spec 4.3, 4.5, 4.7). */
export const BULK_MAX_NAMES = 500
export const ESTIMATE_MAX_NAMES = 500
export const PROPOSE_MAX_NAMES = 50
export const REGISTER_MAX_ITEMS = 20
export const QUICK_CHECK_START_MAX = 50
/** Ids per bulk-update request; requests that change deep take fewer. */
export const BULK_UPDATE_MAX_IDS = 1000
export const BULK_UPDATE_DEEP_MAX_IDS = 200

/** items in consecutive slices of at most size, in order. */
export function inChunks<T>(items: readonly T[], size: number): T[][] {
  const chunks: T[][] = []
  for (let start = 0; start < items.length; start += size) {
    chunks.push(items.slice(start, start + size))
  }
  return chunks
}

/**
 * `fresh` reads bypass the server's short console caches (spec D7): the
 * console asks for them for a while after its own writes, so another node
 * never answers a write with a stale read.
 */
export type ReadOptions = { fresh?: boolean }

function freshParams(
  options: ReadOptions | undefined,
  params: Record<string, unknown> = {}
) {
  return options?.fresh ? { ...params, fresh: 1 } : params
}

/** The data of a successful read; a `success: false` answer throws. */
async function readData<T>(url: string, params?: Record<string, unknown>) {
  const res = await api.get<ApiEnvelope<T>>(url, { params })
  return requireServerSuccess(res.data).data as T
}

/** The envelope of a write; a `success: false` answer throws. */
async function write<T>(
  method: 'post' | 'put' | 'delete',
  url: string,
  body?: unknown
) {
  const res =
    method === 'delete'
      ? await api.delete<ApiEnvelope<T>>(url)
      : await api[method]<ApiEnvelope<T>>(url, body ?? {})
  return requireServerSuccess(res.data)
}

// Overview, budget, model status

export function getOverview(options?: ReadOptions) {
  return readData<AdminOverview>(`${BASE}/status`, freshParams(options))
}

export function getBudget(days: number, options?: ReadOptions) {
  return readData<BudgetResponse>(
    `${BASE}/budget`,
    freshParams(options, { days })
  )
}

// Audit targets

export function getTargets(options?: ReadOptions) {
  return readData<AuditTarget[]>(`${BASE}/audit-targets`, freshParams(options))
}

export function updateTarget(id: number, body: AuditTargetRequest) {
  return write<AuditTarget>('put', `${BASE}/audit-targets/${id}`, body)
}

export function deleteTarget(id: number) {
  return write<{ id: number }>('delete', `${BASE}/audit-targets/${id}`)
}

export function startAudit(id: number) {
  return write<{ run_id: number }>('post', `${BASE}/audit-targets/${id}/audit`)
}

export function startChannelDiagnosis(id: number) {
  return write<{ run_ids: number[] }>(
    'post',
    `${BASE}/audit-targets/${id}/channel-diagnosis`
  )
}

export function getTargetChannels(id: number) {
  return readData<ChannelDiagnosis[]>(`${BASE}/audit-targets/${id}/channels`)
}

export function getSuggestion(name: string, auditGroup: string) {
  const params: Record<string, string> = { name }
  if (auditGroup) params.audit_group = auditGroup
  return readData<TargetSuggestion>(`${BASE}/target-suggestions`, params)
}

// Runs

export function getRuns(params: RunListParams) {
  const query: Record<string, unknown> = {
    p: params.page,
    page_size: params.pageSize,
  }
  if (params.kind) query.kind = params.kind
  if (params.modelKey) query.model_key = params.modelKey
  return readData<PageData<Run>>(`${BASE}/runs`, query)
}

export function getRun(id: number) {
  return readData<Run>(`${BASE}/runs/${id}`)
}

export function cancelRun(id: number) {
  return write<{ run_id: number }>('post', `${BASE}/runs/${id}/cancel`)
}

export function resumeRun(id: number) {
  return write<{ run_id: number }>('post', `${BASE}/runs/${id}/resume`)
}

// References, registration, baselines, batches

export function getReferences(options?: ReadOptions) {
  return readData<Reference[]>(`${BASE}/references`, freshParams(options))
}

export function deleteReference(id: number) {
  return write<{ id: number }>('delete', `${BASE}/references/${id}`)
}

export function createReference(body: ReferenceRequest) {
  return write<Reference>('post', `${BASE}/references`, body)
}

export function updateReference(id: number, body: ReferenceRequest) {
  return write<Reference>('put', `${BASE}/references/${id}`, body)
}

export function planRegistration(id: number, options: RegistrationOptions) {
  return write<RegistrationPlan>('post', `${BASE}/references/${id}/plan`, {
    options,
  }).then((res) => res.data as RegistrationPlan)
}

/**
 * Starts a confirmed plan. Not run through requireServerSuccess: a changed
 * estimate answers `success: false` with the new plan in `data`, which the
 * dialog shows for another confirmation.
 */
export async function startRegistration(
  id: number,
  planHash: string,
  options: RegistrationOptions
) {
  const res = await api.post<
    ApiEnvelope<{ run_id: number } | RegistrationPlan>
  >(`${BASE}/references/${id}/register`, { plan_hash: planHash, options })
  return res.data
}

export function getBaselines(modelKey: string) {
  return readData<PageData<Baseline>>(`${BASE}/baselines`, {
    model_key: modelKey,
    page_size: 100,
  })
}

export function getBatches(baselineId: number) {
  return readData<PageData<ProbeBatch>>(`${BASE}/batches`, {
    baseline_id: baselineId,
    page_size: 100,
  })
}

export function startDriftCheck(baselineId: number) {
  return write<{ run_id: number }>(
    'post',
    `${BASE}/baselines/${baselineId}/drift`
  )
}

// Alarms and incidents

export function getAlarms(params: AlarmListParams) {
  const query: Record<string, unknown> = {
    p: params.page,
    page_size: params.pageSize,
  }
  if (params.modelKey) query.model_key = params.modelKey
  if (params.detector) query.detector = params.detector
  return readData<PageData<PassiveAlarm>>(`${BASE}/passive/alarms`, query)
}

export function getIncidents(page: number, pageSize: number) {
  return readData<PageData<Incident>>(`${BASE}/incidents`, {
    p: page,
    page_size: pageSize,
  })
}

export function getIncident(id: number) {
  return readData<Incident>(`${BASE}/incidents/${id}`)
}

export function addIncidentAction(id: number, action: string, note: string) {
  return write<Incident>('post', `${BASE}/incidents/${id}/actions`, {
    action,
    note,
  })
}

export function resolveIncident(id: number, note: string) {
  return write<Incident>('post', `${BASE}/incidents/${id}/resolve`, { note })
}

// Audit accounts, methods and the transparency log (existing endpoints the
// setup steps call)

export function createAuditAccount(username: string, group: string) {
  return write<{ id: number; user_id: number }>(
    'post',
    `${BASE}/audit-accounts`,
    { username, group, token_name: 'model-audit' }
  )
}

export function activateMethod() {
  return write<{ created: boolean }>('post', `${BASE}/methods/activate`)
}

export function initLog() {
  return write<unknown>('post', `${BASE}/log/init`)
}

// Vendor keys (spec 4.2)

type VendorKeysEnvelope = ApiEnvelope<
  VendorKeyView[] | (Partial<VendorKeys> & { items?: VendorKeyView[] })
> & { data_key_ok?: boolean; node?: string }

/**
 * The four vendor keys. `data_key_ok` and `node` travel next to `data` in
 * the envelope (spec 4.2); an answer that nests them in `data` is read too.
 */
export async function getVendorKeys(
  options?: ReadOptions
): Promise<VendorKeys> {
  const res = await api.get<VendorKeysEnvelope>(`${BASE}/vendor-keys`, {
    params: freshParams(options),
  })
  const envelope = requireServerSuccess(res.data)
  const data = envelope.data
  if (Array.isArray(data)) {
    return {
      items: data,
      data_key_ok: envelope.data_key_ok === true,
      node: envelope.node ?? '',
    }
  }
  return {
    items: data?.items ?? [],
    data_key_ok: (data?.data_key_ok ?? envelope.data_key_ok) === true,
    node: data?.node ?? envelope.node ?? '',
  }
}

export function saveVendorKey(source: VendorKeySource, apiKey: string) {
  return write<VendorKeyView>('put', `${BASE}/vendor-keys/${source}`, {
    api_key: apiKey,
  })
}

export function deleteVendorKey(source: VendorKeySource) {
  return write<{ source: string; references_using: number }>(
    'delete',
    `${BASE}/vendor-keys/${source}`
  )
}

export function checkVendorKey(source: VendorKeySource) {
  return write<unknown>('post', `${BASE}/vendor-keys/${source}/check`)
}

// Site model names, bulk add, enable-ready (spec 4.3, 4.4)

export function getSiteModels(
  group: string,
  query: string,
  options?: ReadOptions
) {
  const params: Record<string, unknown> = {}
  if (group) params.audit_group = group
  if (query) params.q = query
  return readData<SiteModelList>(
    `${BASE}/site-models`,
    freshParams(options, params)
  )
}

/**
 * Adds site names; more than one request's worth (BULK_MAX_NAMES) is sent
 * in consecutive requests and answered as one result.
 */
export async function bulkAddTargets(
  body: BulkTargetsRequest
): Promise<ApiEnvelope<BulkTargetsResult>> {
  const chunks = inChunks(body.names, BULK_MAX_NAMES)
  if (chunks.length <= 1) {
    return write<BulkTargetsResult>('post', `${BASE}/audit-targets/bulk`, body)
  }
  const merged: BulkTargetsResult = {
    created: [],
    skipped: [],
    enabled_count: 0,
    pending_count: 0,
    audits_start: 0,
    quick_count: 0,
  }
  for (const names of chunks) {
    const res = await write<BulkTargetsResult>(
      'post',
      `${BASE}/audit-targets/bulk`,
      { ...body, names }
    )
    const part = res.data
    merged.created.push(...(part?.created ?? []))
    merged.skipped.push(...(part?.skipped ?? []))
    merged.enabled_count += part?.enabled_count ?? 0
    merged.pending_count += part?.pending_count ?? 0
    merged.audits_start = (merged.audits_start ?? 0) + (part?.audits_start ?? 0)
    merged.quick_count = (merged.quick_count ?? 0) + (part?.quick_count ?? 0)
  }
  return {
    success: true,
    message: '',
    ...(merged.pending_count > 0
      ? {
          message_key:
            'Added {{created}} site names, {{pending}} wait for their baseline',
          message_params: {
            created: merged.created.length,
            pending: merged.pending_count,
          },
        }
      : {
          message_key: 'Added {{created}} site names',
          message_params: { created: merged.created.length },
        }),
    data: merged,
  }
}

/**
 * Changes quick checks and/or deep comparison of many names. Long lists go
 * in consecutive requests (1000 ids, 200 when deep changes) and are
 * answered as one result.
 */
export async function bulkUpdateTargets(
  body: BulkUpdateRequest
): Promise<ApiEnvelope<BulkUpdateResult>> {
  const size =
    body.deep === undefined ? BULK_UPDATE_MAX_IDS : BULK_UPDATE_DEEP_MAX_IDS
  const chunks = inChunks(body.ids, size)
  if (chunks.length <= 1) {
    return write<BulkUpdateResult>(
      'post',
      `${BASE}/audit-targets/bulk-update`,
      body
    )
  }
  const merged: BulkUpdateResult = {
    updated: 0,
    deep_enabled: [],
    deep_waiting: [],
    deep_stopped: [],
    annotated: 0,
    annotation_failed: [],
    failed: [],
  }
  for (const ids of chunks) {
    const res = await write<BulkUpdateResult>(
      'post',
      `${BASE}/audit-targets/bulk-update`,
      { ...body, ids }
    )
    const part = res.data
    merged.updated += part?.updated ?? 0
    merged.deep_enabled.push(...(part?.deep_enabled ?? []))
    merged.deep_waiting.push(...(part?.deep_waiting ?? []))
    merged.deep_stopped.push(...(part?.deep_stopped ?? []))
    merged.annotated += part?.annotated ?? 0
    merged.annotation_failed.push(...(part?.annotation_failed ?? []))
    merged.failed.push(...(part?.failed ?? []))
  }
  return {
    success: true,
    message: '',
    message_key: 'Updated {{n}} site names',
    message_params: { n: merged.updated },
    data: merged,
  }
}

export function enableReadyTargets(ids?: number[]) {
  return write<EnableReadyResult>(
    'post',
    `${BASE}/audit-targets/enable-ready`,
    ids && ids.length > 0 ? { ids } : {}
  )
}

// Catalog and one-click setup (spec 4.5)

export function searchCatalog(query: string, vendor: string, limit = 20) {
  const params: Record<string, unknown> = { limit }
  if (query) params.q = query
  if (vendor) params.vendor = vendor
  return readData<CatalogSearch>(`${BASE}/catalog/models`, params)
}

/**
 * Proposes the setup of names; more than PROPOSE_MAX_NAMES are proposed in
 * consecutive requests and their proposals merged by model.
 */
export async function proposeSetup(names: string[], auditGroup: string) {
  const results: ProposeResult[] = []
  for (const chunk of inChunks([...new Set(names)], PROPOSE_MAX_NAMES)) {
    const res = await write<ProposeResult>(
      'post',
      `${BASE}/quick-setup/propose`,
      { names: chunk, audit_group: auditGroup }
    )
    results.push(res.data as ProposeResult)
  }
  return mergeProposeResults(results)
}

export function applySetup(body: ApplySetupRequest) {
  return write<ApplySetupResult>('post', `${BASE}/quick-setup/apply`, body)
}

/**
 * Starts or queues the confirmed plans. Not run through
 * requireServerSuccess: a changed estimate answers `success: false` with the
 * new plans in `data.plans`, which the dialog shows for another
 * confirmation.
 */
export async function registerSetup(body: RegisterRequest) {
  const res = await api.post<
    ApiEnvelope<RegisterResult | { plans?: RegistrationPlan[] }>
  >(`${BASE}/quick-setup/register`, body)
  return res.data
}

export function getRegistrationQueue(options?: ReadOptions) {
  return readData<RegistrationQueueEntry[]>(
    `${BASE}/registration-queue`,
    freshParams(options)
  )
}

export function removeRegistrationQueueEntry(id: number) {
  return write<unknown>('delete', `${BASE}/registration-queue/${id}`)
}

// Setup status (spec 4.6)

export function getSetup() {
  return readData<SetupStatus>(`${BASE}/setup`)
}

// Quick checks (spec 4.7)

export function getQuickChecks(params: QuickCheckListParams) {
  const query: Record<string, unknown> = {
    p: params.page,
    page_size: params.pageSize,
  }
  if (params.targetId) query.target_id = params.targetId
  if (params.status) query.status = params.status
  return readData<PageData<QuickCheckView>>(`${BASE}/quick-checks`, query)
}

export function getQuickChecksLatest(options?: ReadOptions) {
  return readData<QuickCheckLatest[]>(
    `${BASE}/quick-checks/latest`,
    freshParams(options)
  )
}

export function getQuickCheck(id: number) {
  return readData<QuickCheckView>(`${BASE}/quick-checks/${id}`)
}

/**
 * The estimate of quick checks; more names than one request takes
 * (ESTIMATE_MAX_NAMES) are estimated in consecutive requests and summed.
 */
export async function estimateQuickChecks(body: QuickCheckEstimateRequest) {
  const names = body.names ?? []
  const chunks = names.length > 0 ? inChunks(names, ESTIMATE_MAX_NAMES) : [[]]
  const parts: QuickCheckEstimate[] = []
  for (const chunk of chunks) {
    const res = await write<QuickCheckEstimate>(
      'post',
      `${BASE}/quick-checks/estimate`,
      chunk.length > 0 ? { ...body, names: chunk } : body
    )
    parts.push(res.data as QuickCheckEstimate)
  }
  return mergeEstimates(parts)
}

/**
 * Queues quick checks. Not run through requireServerSuccess: a changed
 * estimate answers `success: false` with the new estimate in `data`, which
 * the cost dialog shows for another confirmation.
 */
export async function startQuickChecks(body: StartQuickChecksRequest) {
  const res = await api.post<
    ApiEnvelope<StartQuickChecksResult | QuickCheckEstimate>
  >(`${BASE}/quick-checks`, body)
  return res.data
}

export function cancelQuickCheck(id: number) {
  return write<unknown>('post', `${BASE}/quick-checks/${id}/cancel`)
}
