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
  type QueryKey,
  useMutation,
  useQuery,
  useQueryClient,
} from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { getEnabledModels } from '@/features/channels/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  getServerMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'

import * as auditApi from '../api'
import type {
  AlarmListParams,
  ChannelDiagnosis,
  PageData,
  Run,
  RunListParams,
} from '../types'

/** Query keys of the model audit console, all under ['fingerprint']. */
export const modelAuditKeys = {
  overview: ['fingerprint', 'overview'] as const,
  targets: ['fingerprint', 'targets'] as const,
  modelStatus: ['fingerprint', 'model-status'] as const,
  budget: ['fingerprint', 'budget'] as const,
  runs: ['fingerprint', 'runs'] as const,
  runList: (params: RunListParams) => ['fingerprint', 'runs', params] as const,
  run: ['fingerprint', 'run'] as const,
  runDetail: (id: number) => ['fingerprint', 'run', id] as const,
  targetChannels: ['fingerprint', 'target-channels'] as const,
  targetChannelList: (id: number) =>
    ['fingerprint', 'target-channels', id] as const,
  suggestion: ['fingerprint', 'suggestion'] as const,
  suggestionFor: (name: string, group: string) =>
    ['fingerprint', 'suggestion', name, group] as const,
  references: ['fingerprint', 'references'] as const,
  registrations: ['fingerprint', 'registrations'] as const,
  baselines: ['fingerprint', 'baselines'] as const,
  baselineList: (modelKey: string) =>
    ['fingerprint', 'baselines', modelKey] as const,
  batches: ['fingerprint', 'batches'] as const,
  batchList: (baselineId: number) =>
    ['fingerprint', 'batches', baselineId] as const,
  alarms: ['fingerprint', 'alarms'] as const,
  alarmList: (params: AlarmListParams) =>
    ['fingerprint', 'alarms', params] as const,
  incidents: ['fingerprint', 'incidents'] as const,
  incidentList: (page: number, pageSize: number) =>
    ['fingerprint', 'incidents', page, pageSize] as const,
  incident: ['fingerprint', 'incident'] as const,
  incidentDetail: (id: number) => ['fingerprint', 'incident', id] as const,
}

/** What a target change refreshes (spec 6.3 invalidation map). */
export const TARGET_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.targets,
  modelAuditKeys.modelStatus,
  modelAuditKeys.budget,
  modelAuditKeys.overview,
  modelAuditKeys.suggestion,
]

export const REGISTRATION_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.references,
  modelAuditKeys.registrations,
  modelAuditKeys.baselines,
  modelAuditKeys.batches,
  modelAuditKeys.runs,
]

/** Polls while a run has not ended. */
const ACTIVE_RUN_STATUSES = new Set(['pending', 'running'])

export function isRunActive(status: string | undefined) {
  return status !== undefined && ACTIVE_RUN_STATUSES.has(status)
}

/**
 * The refetchInterval of a polled query: every pollMs while its data shows
 * work that has not ended, and not after a failed fetch. The shared query
 * client toasts each failure, so polling on through an outage would repeat
 * the toast; the view offers a retry instead, which resumes polling.
 */
export function pollWhileActive<TData>(
  pollMs: number,
  active: (data: TData) => boolean
) {
  return (query: { state: { status: string; data: TData | undefined } }) => {
    const data = query.state.data
    if (query.state.status === 'error' || data === undefined) return false
    return active(data) ? pollMs : false
  }
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

export function useOverview() {
  return useQuery({
    queryKey: modelAuditKeys.overview,
    queryFn: auditApi.getOverview,
  })
}

export function useTargets() {
  return useQuery({
    queryKey: modelAuditKeys.targets,
    queryFn: auditApi.getTargets,
  })
}

export function useModelStatuses() {
  return useQuery({
    queryKey: modelAuditKeys.modelStatus,
    queryFn: auditApi.getModelStatuses,
  })
}

/** Today's ledger and the caps in force (GET /budget?days=1). */
export function useBudget() {
  return useQuery({
    queryKey: modelAuditKeys.budget,
    queryFn: () => auditApi.getBudget(1),
  })
}

export function useRuns(params: RunListParams) {
  return useQuery({
    queryKey: modelAuditKeys.runList(params),
    queryFn: () => auditApi.getRuns(params),
    placeholderData: (previous) => previous,
  })
}

/** A run's detail, polled every pollMs while it is pending or running. */
export function useRun(id: number | null, pollMs: number) {
  return useQuery({
    queryKey: modelAuditKeys.runDetail(id ?? 0),
    queryFn: () => auditApi.getRun(id ?? 0),
    enabled: id != null,
    refetchInterval: pollWhileActive<Run>(pollMs, (run) =>
      isRunActive(run.status)
    ),
  })
}

export function useTargetChannels(id: number | null) {
  return useQuery({
    queryKey: modelAuditKeys.targetChannelList(id ?? 0),
    queryFn: () => auditApi.getTargetChannels(id ?? 0),
    enabled: id != null,
    refetchInterval: pollWhileActive<ChannelDiagnosis[]>(10_000, (runs) =>
      runs.some((run) => isRunActive(run.status))
    ),
  })
}

export function useSuggestion(name: string, group: string) {
  return useQuery({
    queryKey: modelAuditKeys.suggestionFor(name, group),
    queryFn: () => auditApi.getSuggestion(name, group),
    enabled: name !== '',
    meta: { errorToast: false },
  })
}

export function useReferences() {
  return useQuery({
    queryKey: modelAuditKeys.references,
    queryFn: auditApi.getReferences,
  })
}

/**
 * The 20 newest registrations, to follow one after its dialog closed;
 * polled while one of them has not ended.
 */
export function useRegistrations() {
  return useQuery({
    queryKey: modelAuditKeys.registrations,
    queryFn: () =>
      auditApi.getRuns({ kind: 'baseline', page: 1, pageSize: 20 }),
    refetchInterval: pollWhileActive<PageData<Run>>(10_000, (page) =>
      (page.items ?? []).some((run) => isRunActive(run.status))
    ),
  })
}

export function useBaselines(modelKey: string | null) {
  return useQuery({
    queryKey: modelAuditKeys.baselineList(modelKey ?? ''),
    queryFn: () => auditApi.getBaselines(modelKey ?? ''),
    enabled: modelKey != null && modelKey !== '',
  })
}

export function useBatches(baselineId: number | null | undefined) {
  return useQuery({
    queryKey: modelAuditKeys.batchList(baselineId ?? 0),
    queryFn: () => auditApi.getBatches(baselineId ?? 0),
    enabled: baselineId != null && baselineId > 0,
  })
}

export function useAlarms(params: AlarmListParams) {
  return useQuery({
    queryKey: modelAuditKeys.alarmList(params),
    queryFn: () => auditApi.getAlarms(params),
    placeholderData: (previous) => previous,
  })
}

export function useIncidents(page: number, pageSize: number) {
  return useQuery({
    queryKey: modelAuditKeys.incidentList(page, pageSize),
    queryFn: () => auditApi.getIncidents(page, pageSize),
    placeholderData: (previous) => previous,
  })
}

export function useIncident(id: number | null) {
  return useQuery({
    queryKey: modelAuditKeys.incidentDetail(id ?? 0),
    queryFn: () => auditApi.getIncident(id ?? 0),
    enabled: id != null,
  })
}

/** The site's served model names (shared ['enabled-models'] cache). */
export function useEnabledModels() {
  return useQuery({
    queryKey: ['enabled-models'],
    queryFn: async () => requireServerSuccess(await getEnabledModels()),
  })
}

// ---------------------------------------------------------------------------
// Mutations
// ---------------------------------------------------------------------------

type AuditMutationOptions<TVariables, TData> = {
  mutationFn: (variables: TVariables) => Promise<TData>
  /** Query key prefixes refreshed after a success. */
  invalidates: QueryKey[]
  /** Toast fallback when the server sends no message. */
  successMessage: string
  errorMessage: string
  /** False when the caller presents failures itself (form field errors). */
  toastErrors?: boolean
}

/**
 * A console write: toasts the server's success message, refreshes the
 * queries it affects and, unless the caller maps failures to fields,
 * toasts the failure.
 */
export function useAuditMutation<TVariables, TData>(
  options: AuditMutationOptions<TVariables, TData>
) {
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  return useMutation({
    mutationFn: options.mutationFn,
    onSuccess: (data) => {
      toast.success(getServerMessage(data) || t(options.successMessage))
      for (const queryKey of options.invalidates) {
        void queryClient.invalidateQueries({ queryKey })
      }
    },
    onError: (error) => {
      if (options.toastErrors === false) return
      handleServerError(error, t(options.errorMessage))
    },
  })
}
