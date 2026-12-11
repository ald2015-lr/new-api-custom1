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

import type {
  AdminOverview,
  AlarmListParams,
  ApiEnvelope,
  AuditTarget,
  AuditTargetRequest,
  Baseline,
  BudgetResponse,
  ChannelDiagnosis,
  Incident,
  ModelStatusRow,
  PageData,
  PassiveAlarm,
  ProbeBatch,
  Reference,
  ReferenceRequest,
  RegistrationOptions,
  RegistrationPlan,
  Run,
  RunListParams,
  TargetSuggestion,
} from './types'

const BASE = '/api/fingerprints/admin'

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

export function getOverview() {
  return readData<AdminOverview>(`${BASE}/status`)
}

export function getBudget(days: number) {
  return readData<BudgetResponse>(`${BASE}/budget`, { days })
}

export function getModelStatuses() {
  return readData<ModelStatusRow[]>(`${BASE}/model-status`)
}

// Audit targets

export function getTargets() {
  return readData<AuditTarget[]>(`${BASE}/audit-targets`)
}

export function createTarget(body: AuditTargetRequest) {
  return write<AuditTarget>('post', `${BASE}/audit-targets`, body)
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

export function getReferences() {
  return readData<Reference[]>(`${BASE}/references`)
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
