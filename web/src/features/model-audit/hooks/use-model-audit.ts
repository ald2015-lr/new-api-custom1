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

import { handleServerError } from '@/lib/handle-server-error'
import { getServerMessage } from '@/lib/server-error-message'

import * as auditApi from '../api'
import type {
  AlarmListParams,
  ChannelDiagnosis,
  PageData,
  QuickCheckEstimateRequest,
  QuickCheckLatest,
  QuickCheckListParams,
  QuickCheckView,
  RegistrationQueueEntry,
  Run,
  RunListParams,
} from '../types'

// ---------------------------------------------------------------------------
// Fresh reads after a write (spec D7, 7.3)
// ---------------------------------------------------------------------------

/** How long after its own write the console bypasses the server caches. */
const FRESH_WINDOW_MS = 20_000

let lastAuditWriteAt = 0

/**
 * Records a console write. Several app nodes keep their own 5–60 s console
 * caches; for FRESH_WINDOW_MS after a write the list reads send `fresh=1`,
 * so the node that answers never shows the state from before the write.
 */
export function markAuditWrite(now: number = Date.now()) {
  lastAuditWriteAt = now
}

/** Whether a read now should bypass the server's console caches. */
function wantsFresh(now: number = Date.now()) {
  return lastAuditWriteAt > 0 && now - lastAuditWriteAt < FRESH_WINDOW_MS
}

function freshRead(): auditApi.ReadOptions {
  return { fresh: wantsFresh() }
}

/** Stale times (spec 7.3): heavy reads stay fresh a while, setup never. */
const LIST_STALE_MS = 30_000
const SLOW_LIST_STALE_MS = 60_000
const CATALOG_STALE_MS = 5 * 60_000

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
  vendorKeys: ['fingerprint', 'vendor-keys'] as const,
  siteModels: ['fingerprint', 'site-models'] as const,
  siteModelList: (group: string, query: string) =>
    ['fingerprint', 'site-models', group, query] as const,
  catalog: ['fingerprint', 'catalog'] as const,
  catalogSearch: (query: string, vendor: string) =>
    ['fingerprint', 'catalog', query, vendor] as const,
  setup: ['fingerprint', 'setup'] as const,
  quickChecks: ['fingerprint', 'quick-checks'] as const,
  quickCheckList: (params: QuickCheckListParams) =>
    ['fingerprint', 'quick-checks', params] as const,
  quickChecksLatest: ['fingerprint', 'quick-checks-latest'] as const,
  quickCheck: ['fingerprint', 'quick-check'] as const,
  quickCheckDetail: (id: number) => ['fingerprint', 'quick-check', id] as const,
  quickCheckEstimate: ['fingerprint', 'quick-check-estimate'] as const,
  quickCheckEstimateFor: (body: QuickCheckEstimateRequest) =>
    ['fingerprint', 'quick-check-estimate', body] as const,
  registrationQueue: ['fingerprint', 'registration-queue'] as const,
}

/** What a target change refreshes (spec 6.3 invalidation map). */
export const TARGET_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.targets,
  modelAuditKeys.modelStatus,
  modelAuditKeys.budget,
  modelAuditKeys.overview,
  modelAuditKeys.suggestion,
  modelAuditKeys.siteModels,
  modelAuditKeys.quickChecksLatest,
  modelAuditKeys.quickCheckEstimate,
  modelAuditKeys.setup,
]

export const REGISTRATION_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.references,
  modelAuditKeys.registrations,
  modelAuditKeys.registrationQueue,
  modelAuditKeys.baselines,
  modelAuditKeys.batches,
  modelAuditKeys.runs,
  modelAuditKeys.overview,
]

/** What a reference save or delete refreshes. */
export const REFERENCE_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.references,
  modelAuditKeys.suggestion,
  modelAuditKeys.vendorKeys,
  modelAuditKeys.siteModels,
  modelAuditKeys.setup,
]

/** What a vendor key change refreshes. */
export const VENDOR_KEY_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.vendorKeys,
  modelAuditKeys.references,
  modelAuditKeys.setup,
]

/** What queueing or cancelling quick checks refreshes. */
export const QUICK_CHECK_CHANGE_KEYS: QueryKey[] = [
  modelAuditKeys.quickChecks,
  modelAuditKeys.quickChecksLatest,
  modelAuditKeys.quickCheck,
  modelAuditKeys.quickCheckEstimate,
  modelAuditKeys.overview,
  modelAuditKeys.budget,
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
    queryFn: () => auditApi.getOverview(freshRead()),
    staleTime: LIST_STALE_MS,
  })
}

/**
 * The overview as another view last read it, never fetched here: the tab
 * bar's setup badge must not add a /status read to every tab (spec 7.3).
 */
export function useCachedOverview() {
  return useQuery({
    queryKey: modelAuditKeys.overview,
    queryFn: () => auditApi.getOverview(freshRead()),
    enabled: false,
  })
}

export function useTargets() {
  return useQuery({
    queryKey: modelAuditKeys.targets,
    queryFn: () => auditApi.getTargets(freshRead()),
    staleTime: LIST_STALE_MS,
    placeholderData: (previous) => previous,
  })
}

/** Today's ledger and the caps in force (GET /budget?days=1). */
export function useBudget() {
  return useQuery({
    queryKey: modelAuditKeys.budget,
    queryFn: () => auditApi.getBudget(1, freshRead()),
    staleTime: LIST_STALE_MS,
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
    queryFn: () => auditApi.getReferences(freshRead()),
    staleTime: SLOW_LIST_STALE_MS,
    placeholderData: (previous) => previous,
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

export function useVendorKeys(enabled = true) {
  return useQuery({
    queryKey: modelAuditKeys.vendorKeys,
    queryFn: () => auditApi.getVendorKeys(freshRead()),
    staleTime: SLOW_LIST_STALE_MS,
    enabled,
  })
}

/** The site's model names of group, filtered by query on the server. */
export function useSiteModels(group: string, query: string, enabled = true) {
  return useQuery({
    queryKey: modelAuditKeys.siteModelList(group, query),
    queryFn: () => auditApi.getSiteModels(group, query, freshRead()),
    staleTime: SLOW_LIST_STALE_MS,
    placeholderData: (previous) => previous,
    enabled,
  })
}

/** A search in the cached OpenRouter catalog. */
export function useCatalog(query: string, vendor: string, enabled = true) {
  return useQuery({
    queryKey: modelAuditKeys.catalogSearch(query, vendor),
    queryFn: () => auditApi.searchCatalog(query, vendor),
    staleTime: CATALOG_STALE_MS,
    enabled,
  })
}

/** The live setup status: never served from the cache (spec 7.3). */
export function useSetup() {
  return useQuery({
    queryKey: modelAuditKeys.setup,
    queryFn: auditApi.getSetup,
    staleTime: 0,
  })
}

/**
 * Whether a latest-quick-checks answer shows a check worth watching: one
 * that runs, or one root queued by hand. The daily plan queues a pending
 * check per name at the start of the day; those alone do not poll.
 */
function hasActiveQuickCheck(items: QuickCheckLatest[]) {
  return items.some((item) =>
    (item.active ?? []).some(
      (check) =>
        check.status === 'running' ||
        check.trigger_kind === undefined ||
        check.trigger_kind === 'manual'
    )
  )
}

/** Quick checks poll every 10 s while one runs or a manual one waits. */
export const QUICK_CHECK_POLL_MS = 10_000

export const quickChecksLatestInterval = pollWhileActive<QuickCheckLatest[]>(
  QUICK_CHECK_POLL_MS,
  hasActiveQuickCheck
)

export function useQuickChecksLatest(enabled = true) {
  return useQuery({
    queryKey: modelAuditKeys.quickChecksLatest,
    queryFn: () => auditApi.getQuickChecksLatest(freshRead()),
    staleTime: LIST_STALE_MS,
    placeholderData: (previous) => previous,
    refetchInterval: quickChecksLatestInterval,
    enabled,
  })
}

export function useQuickCheckHistory(
  params: QuickCheckListParams,
  enabled = true
) {
  return useQuery({
    queryKey: modelAuditKeys.quickCheckList(params),
    queryFn: () => auditApi.getQuickChecks(params),
    placeholderData: (previous) => previous,
    enabled,
  })
}

export function useQuickCheck(id: number | null) {
  return useQuery({
    queryKey: modelAuditKeys.quickCheckDetail(id ?? 0),
    queryFn: () => auditApi.getQuickCheck(id ?? 0),
    enabled: id != null,
    refetchInterval: pollWhileActive<QuickCheckView>(
      QUICK_CHECK_POLL_MS,
      (check) => isRunActive(check.status)
    ),
  })
}

/**
 * The estimate of a quick-check request (POST, no write). The callers show
 * a failure in place.
 */
export function useQuickCheckEstimate(body: QuickCheckEstimateRequest | null) {
  return useQuery({
    queryKey: modelAuditKeys.quickCheckEstimateFor(
      body ?? { path: 'site', check_set: 'lite', daily: false }
    ),
    queryFn: () =>
      auditApi.estimateQuickChecks(
        body ?? { path: 'site', check_set: 'lite', daily: false }
      ),
    enabled: body != null,
    placeholderData: (previous) => previous,
    meta: { errorToast: false },
  })
}

const QUEUE_POLL_MS = 30_000

/** The registration queue, polled while an entry waits or starts. */
export function useRegistrationQueue() {
  return useQuery({
    queryKey: modelAuditKeys.registrationQueue,
    queryFn: () => auditApi.getRegistrationQueue(freshRead()),
    staleTime: LIST_STALE_MS,
    refetchInterval: pollWhileActive<RegistrationQueueEntry[]>(
      QUEUE_POLL_MS,
      (entries) =>
        entries.some(
          (entry) => entry.status === 'queued' || entry.status === 'starting'
        )
    ),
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
  /**
   * Also refresh after a refusal that still changed what the server stores
   * (a vendor key check records its outcome either way).
   */
  refreshOnError?: boolean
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
      markAuditWrite()
      toast.success(getServerMessage(data) || t(options.successMessage))
      for (const queryKey of options.invalidates) {
        void queryClient.invalidateQueries({ queryKey })
      }
    },
    onError: (error) => {
      if (options.refreshOnError) {
        markAuditWrite()
        for (const queryKey of options.invalidates) {
          void queryClient.invalidateQueries({ queryKey })
        }
      }
      if (options.toastErrors === false) return
      handleServerError(error, t(options.errorMessage))
    },
  })
}
