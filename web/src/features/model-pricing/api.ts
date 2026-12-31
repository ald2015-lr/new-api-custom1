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
  useMutation,
  useQuery,
  useQueryClient,
  type Query,
  type QueryClient,
} from '@tanstack/react-query'
import { isAxiosError } from 'axios'
import { t } from 'i18next'

import {
  pluginExpressionsEqual,
  splitPluginBillingExprKey,
} from '@/features/pricing/lib/plugin-pricing'
import type {
  BillingUsageSchema,
  BillingUsageExample,
} from '@/features/pricing/types'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import {
  createServerError,
  getServerErrorSources,
  isAnswerMissing,
  isServerErrorCancelled,
  safeServerErrorMessage,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  PRICING_KEYS,
  pricingValuesByModel,
  type PricingOptions,
  type PricingValues,
  type CacheWriteMode,
  type LegacyBillingDetails,
} from './pricing'

export type ModelPricingDescription = {
  billing_details?: LegacyBillingDetails
  effective: PricingValues
  cache_write_mode?: CacheWriteMode
}

export type ModelPricingPluginVariant = {
  channel_ids?: number[]
  price_source?: 'model' | 'plugin' | 'per_call' | 'ratio' | ''
  price_model?: string
  issue?: 'unconfigured' | 'incompatible'

  plugin_key: string
  plugin_name: string
  icon?: string
  usage_schema: BillingUsageSchema
  usage_examples?: BillingUsageExample[]
  configured: string
  effective: string
  compatible: boolean
  // The plugin also relays the model: a model-level price prices its tasks
  // only per call or with u().
  relay?: boolean
  stale?: boolean
}

export type ModelPricingEntry = ModelPricingDescription & {
  ordinary_channel_ids?: number[]
  ordinary_priced?: boolean
  plugin_variants?: ModelPricingPluginVariant[]
  model_name: string
  version: string
  configured: PricingValues
  usage_schema?: BillingUsageSchema
}

/**
 * Stored prices the server cannot use: with `models` the prices of these models
 * in the setting `key`, else the whole setting, which is not a JSON object.
 */
export type ModelPricingProblem = {
  key: string
  models?: string[]
  error?: string
}

export type ModelPricingConfig = {
  entries: ModelPricingEntry[]
  options: PricingOptions
  empty_version: string
  problems?: ModelPricingProblem[]
}
export type ModelPricingChange = {
  model_name: string
  expected_version: string
  pricing: PricingValues
  reset?: boolean
}

export type ModelPricingConversion = Partial<ModelPricingDescription> & {
  expression?: string
  unsupported_reason?: string
}

export async function previewModelPricingConversion(request: {
  model_name: string
  pricing: PricingValues
}): Promise<ModelPricingConversion> {
  const response = await api.post('/api/option/model_pricing/convert', request)
  if (!response.data.success) {
    throw createServerError(
      response.data,
      t('Failed to prepare pricing conversion')
    )
  }
  return response.data.data
}

export type ModelPricingBulkConversionItem = {
  model: string
  expression?: string
  reason?: string
}

export type ModelPricingSuspiciousExpression = {
  model: string
  expression: string
  legacy_pricing: PricingValues
  replacement?: string
  reason?: string
  reconverted: boolean
}

export type ModelPricingBulkConversion = {
  dry_run: boolean
  converted: ModelPricingBulkConversionItem[]
  skipped: ModelPricingBulkConversionItem[]
  suspicious: ModelPricingSuspiciousExpression[]
  /** The prices the models to convert have now: before it, or after it. */
  entries?: ModelPricingEntry[]
}

// Models a bulk conversion writes: legacy prices plus reconverted free
// expressions that still have stored legacy prices.
export function convertibleModels(
  result: ModelPricingBulkConversion
): string[] {
  return [
    ...result.converted,
    ...result.suspicious.filter((item) => item.replacement),
  ].map((item) => item.model)
}

export async function previewBulkPricingConversion(): Promise<ModelPricingBulkConversion> {
  const response = await api.post('/api/option/model_pricing/convert_all', {
    dry_run: true,
  })
  if (!response.data.success) {
    throw createServerError(
      response.data,
      t('Failed to prepare pricing conversion')
    )
  }
  return response.data.data
}

/**
 * Saves the conversion shown in `preview`, or nothing when one of its models
 * has another price since. When its answer does not arrive, it looks whether
 * the models have the expressions of the preview.
 */
export async function saveBulkPricingConversion(
  preview: ModelPricingBulkConversion
): Promise<ModelPricingBulkConversion> {
  const sentAt = performance.now()
  try {
    const response = await api.post(
      '/api/option/model_pricing/convert_all',
      {
        dry_run: false,
        // A node that still runs an older version sent no prices to check.
        expected_versions:
          preview.entries &&
          Object.fromEntries(
            preview.entries.map((entry) => [entry.model_name, entry.version])
          ),
      },
      { timeout: SAVE_TIMEOUT_MS }
    )
    if (!response.data.success) {
      throw createServerError(response.data, t('Failed to save model pricing'))
    }
    return response.data.data
  } catch (error) {
    if (!isEndUnknown(error)) throw error
    const converted = new Map<string, string | undefined>()
    // A free model that gets the free expression it has tells nothing.
    const unchanged = new Set<string>()
    for (const item of preview.converted) {
      converted.set(item.model, item.expression)
    }
    for (const item of preview.suspicious) {
      if (!item.replacement) continue
      converted.set(item.model, item.replacement)
      if (item.replacement === item.expression) unchanged.add(item.model)
    }
    const readStored = async () => {
      const names = [...converted.keys()]
      const config = await getModelPricing(names.length > 50 ? [] : names, {
        timeout: STORED_CHECK_TIMEOUT_MS,
      })
      const entries = config.entries.filter((entry) =>
        converted.has(entry.model_name)
      )
      const stored = entries.filter(
        ({ model_name, configured }) =>
          configured['billing_setting.billing_mode'] === 'tiered_expr' &&
          configured['billing_setting.billing_expr'] ===
            converted.get(model_name)
      )
      return {
        names: stored
          .map((entry) => entry.model_name)
          .filter((name) => !unchanged.has(name)),
        complete: stored.length === converted.size,
        entries,
      }
    }
    const { entries } = await requireStored({ sentAt, readStored }, error)
    return { ...preview, entries }
  }
}

export async function previewModelPricing(request: {
  model_name: string
  pricing: PricingValues
}): Promise<{
  effective: PricingValues
  cacheWriteMode?: CacheWriteMode
  ordinaryPriced?: boolean
  variants?: ModelPricingPluginVariant[]
  billingDetails?: LegacyBillingDetails
}> {
  const response = await api.post('/api/option/model_pricing/preview', request)
  if (!response.data.success) {
    throw createServerError(response.data, t('Failed to load model pricing'))
  }
  return {
    effective: response.data.data.effective,
    cacheWriteMode: response.data.data.cache_write_mode,
    ordinaryPriced: response.data.data.ordinary_priced,
    variants: response.data.data.plugin_variants,
    billingDetails: response.data.data.billing_details,
  }
}

/** Model pricing is a system setting: reading it needs option:read. */
export function useCanViewModelPricing() {
  return useAuthStore((state) =>
    holdsAdminPermission(
      state.auth.user,
      ADMIN_PERMISSION_RESOURCES.OPTION,
      ADMIN_PERMISSION_ACTIONS.READ
    )
  )
}

/**
 * Changing prices needs option:write and billing:write (repricing is a
 * recharge action, so a deputy admin never edits prices).
 */
export function useCanEditModelPricing() {
  return useAuthStore(
    (state) =>
      holdsAdminPermission(
        state.auth.user,
        ADMIN_PERMISSION_RESOURCES.OPTION,
        ADMIN_PERMISSION_ACTIONS.WRITE
      ) &&
      holdsAdminPermission(
        state.auth.user,
        ADMIN_PERMISSION_RESOURCES.BILLING,
        ADMIN_PERMISSION_ACTIONS.WRITE
      )
  )
}

export async function getModelPricing(
  names: string[] = [],
  options?: { timeout: number }
): Promise<ModelPricingConfig> {
  const params = new URLSearchParams()
  for (const name of names) params.append('model', name)
  const res = await api.get('/api/option/model_pricing', {
    params,
    // A read after a save must not get the answer of one from before it.
    disableDuplicate: true,
    ...options,
  })
  if (!res.data.success) {
    throw createServerError(res.data, t('Failed to load model pricing'))
  }
  return res.data.data
}

/**
 * An editor asks for `staleTime: 0` and waits for `isFetchedAfterMount`: prices
 * kept from an earlier visit may have been changed by somebody else since.
 */
export function useModelPricing(
  names: string[] = [],
  enabled = true,
  options?: { staleTime: number }
) {
  const canView = useCanViewModelPricing()
  return useQuery({
    queryKey: ['model-pricing-config', ...names],
    queryFn: () => getModelPricing(names),
    enabled: enabled && canView,
    refetchOnWindowFocus: false,
    ...options,
  })
}

export async function invalidateModelPricing(client: QueryClient) {
  await Promise.all([
    client.invalidateQueries({ queryKey: ['model-pricing-config'] }),
    client.invalidateQueries({ queryKey: ['model-pricing-preview'] }),
    client.invalidateQueries({ queryKey: ['system-options'] }),
    client.invalidateQueries({ queryKey: ['pricing'] }),
    client.invalidateQueries({ queryKey: ['models'] }),
  ])
}

/** Waits before each look at what is stored after a save without an answer. */
const STORED_CHECK_DELAYS_MS = [0, 2_000, 4_000]
const STORED_CHECK_TIMEOUT_MS = 10_000
/**
 * A save takes less than a second. What the server has not stored 50 seconds
 * after it got the request, it gives up (modelPricingSaveLimit in
 * model/model_pricing_config.go); the rest is for the way there.
 */
const SAVE_TIMEOUT_MS = 60_000

/** What the server has of a save whose answer did not arrive. */
export type StoredSave = {
  /** Models that got the price the save gives them. */
  names: string[]
  /** Whether nothing of the save is missing. */
  complete: boolean
  /** The prices its models have now. */
  entries: ModelPricingEntry[]
}

/** A save whose answer did not arrive. The server may still be saving it. */
export type UnansweredSave = {
  /** When it was sent, in the time of performance.now(). */
  sentAt: number
  readStored: () => Promise<StoredSave>
}

export class UnansweredSaveError extends Error {
  readonly save: UnansweredSave
  /** Shown instead of the cause, which may be that the server cannot tell. */
  readonly [safeServerErrorMessage] = true

  constructor(save: UnansweredSave, cause: unknown) {
    super(
      t(
        'The server did not answer. The save may still be running, so it is not known yet whether the prices were saved. You can safely save the same prices again.'
      ),
      { cause }
    )
    this.save = save
  }
}

/**
 * Asks the server what it has of the save; `stored` is missing when it does not
 * tell. It goes on saving when the connection to it is lost: prices that are
 * not stored yet may still be until the save `isOver`.
 */
export async function lookUpSave(
  save: UnansweredSave
): Promise<{ stored?: StoredSave; isOver: boolean }> {
  // Before the question, because the save may end while the server answers it.
  const isOver = performance.now() - save.sentAt >= SAVE_TIMEOUT_MS
  const stored = await save.readStored().catch(() => undefined)
  return { stored, isOver }
}

/**
 * Looks whether a save without an answer is stored, and throws if that does not
 * turn out within a few seconds.
 */
async function requireStored(
  save: UnansweredSave,
  cause: unknown
): Promise<StoredSave> {
  for (const delay of STORED_CHECK_DELAYS_MS) {
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay))
    const { stored, isOver } = await lookUpSave(save)
    // Without an answer, the connection may be back at the next look.
    if (stored?.complete) return stored
    // A part of it can only mean that somebody else saved after it.
    if (isOver && stored?.names.length === 0) {
      throw createServerError({
        message: t(
          'The server did not answer and the prices are not saved. Please try again.'
        ),
        cause,
      })
    }
  }
  throw new UnansweredSaveError(save, cause)
}

/**
 * The server's message when its database left it without an answer as well
 * (saveUncertain in model/save_retry.go).
 */
const SAVE_UNCERTAIN_KEY =
  'The database connection dropped while saving and it is not known whether the change was stored. Reload before you try again'

/** Whether a save failed without anybody telling if it is stored. */
function isEndUnknown(error: unknown): boolean {
  if (isAnswerMissing(error)) return true
  if (isServerErrorCancelled(error)) return false
  const answer = getServerErrorSources(error).find(
    (source) => 'success' in source
  )
  if (answer) return answer.message_key === SAVE_UNCERTAIN_KEY
  // Something came, but not from our server or for another user.
  return !isAxiosError(error)
}

/**
 * Saves the changes, all of them or none, and returns the saved prices of their
 * models. When the answer does not arrive, the server is asked what it has: the
 * result is "saved", "not saved" or "not known yet", never a mere network error.
 */
export async function saveModelPricing(
  changes: ModelPricingChange[]
): Promise<ModelPricingEntry[]> {
  if (!changes.length) return []
  const sentAt = performance.now()
  try {
    const res = await api.post(
      '/api/option/model_pricing',
      { changes },
      { timeout: SAVE_TIMEOUT_MS }
    )
    if (!res.data.success) {
      throw createServerError(res.data, t('Failed to save model pricing'))
    }
    if (res.data.data?.entries) return res.data.data.entries
    // A node that still runs an older version names only the models. Their
    // names fit into the address of a request up to a point.
    const names = changes.map((change) => change.model_name)
    const current = await getModelPricing(names.length > 50 ? [] : names)
    return current.entries.filter((entry) => names.includes(entry.model_name))
  } catch (error) {
    if (!isEndUnknown(error)) throw error
    const readStored = async () => {
      const res = await api.post(
        '/api/option/model_pricing/check',
        { changes },
        { timeout: STORED_CHECK_TIMEOUT_MS }
      )
      if (!res.data.success) throw createServerError(res.data)
      const entries: ModelPricingEntry[] = res.data.data.entries
      const missing = new Set<string>(res.data.data.not_stored)
      const versions = new Map(
        entries.map((entry) => [entry.model_name, entry.version])
      )
      const names = changes
        .filter(
          ({ model_name, expected_version }) =>
            !missing.has(model_name) &&
            versions.get(model_name) !== expected_version
        )
        .map((change) => change.model_name)
      return { names, complete: missing.size === 0, entries }
    }
    return (await requireStored({ sentAt, readStored }, error)).entries
  }
}

export type ModelPricingRefusal = {
  model_name: string
  /** `conflict`: the model was saved since its prices were read. */
  code: 'conflict' | 'invalid' | 'damaged'
  message: string
  message_key?: string
  message_params?: Record<string, unknown>
}

/** The models because of which a save was refused, and why. */
export function modelPricingRefusals(error: unknown): ModelPricingRefusal[] {
  for (const source of getServerErrorSources(error)) {
    const data = source.data as { errors?: ModelPricingRefusal[] } | undefined
    if (source.success === false && Array.isArray(data?.errors)) {
      return data.errors
    }
  }
  return []
}

/**
 * The configuration with the saved prices of some models, as the server would
 * return it now, so that it need not be read again after a save.
 */
export function mergeModelPricing(
  config: ModelPricingConfig,
  saved: ModelPricingEntry[]
): ModelPricingConfig {
  if (!saved.length) return config
  const names = new Set(saved.map((entry) => entry.model_name))
  // Values as the editors show them: a built-in expression counts as set.
  const shown = saved.map((entry) => {
    const values = { ...entry.configured }
    if (entry.effective['billing_setting.billing_mode'] === 'tiered_expr') {
      values['billing_setting.billing_mode'] ??= 'tiered_expr'
      values['billing_setting.billing_expr'] ??=
        entry.effective['billing_setting.billing_expr']
    }
    return { entry, values }
  })
  // A task model that a channel serves is listed without a price as well.
  const listed = shown.filter(
    ({ entry, values }) =>
      Object.keys(values).length > 0 ||
      entry.plugin_variants?.some((variant) => variant.channel_ids?.length)
  )
  const options = Object.fromEntries(
    PRICING_KEYS.map((key) => {
      const map: Record<string, number | string> = JSON.parse(
        config.options[key] ?? '{}'
      )
      const next = new Map(
        Object.entries(map).filter(([name]) => {
          const model =
            key === 'billing_setting.plugin_billing_expr'
              ? splitPluginBillingExprKey(name)?.[1]
              : name
          return model === undefined || !names.has(model)
        })
      )
      for (const { entry, values } of listed) {
        const value = values[key]
        if (value === undefined) continue
        if (typeof value === 'object') {
          for (const [plugin, expression] of Object.entries(value)) {
            next.set(`${plugin}::${entry.model_name}`, expression)
          }
        } else {
          next.set(entry.model_name, value)
        }
      }
      return [key, JSON.stringify(Object.fromEntries(next))]
    })
  ) as PricingOptions
  return {
    ...config,
    entries: [
      ...config.entries.filter((entry) => !names.has(entry.model_name)),
      ...listed.map((item) => item.entry),
    ].sort((a, b) => (a.model_name < b.model_name ? -1 : 1)),
    options,
    problems: config.problems?.flatMap((problem) => {
      const models = problem.models?.filter((name) => !names.has(name))
      return models?.length === 0 ? [] : [{ ...problem, models }]
    }),
  }
}

/** Shows saved prices everywhere at once, then reads the lists again. */
export function refreshAfterPricingSave(
  client: QueryClient,
  saved: ModelPricingEntry[] | undefined
) {
  // Other lists are kept under the same key, such as the pricing issues.
  const isConfig = (query: Query) =>
    query.queryKey.slice(1).every((name) => typeof name === 'string')
  const filters = { queryKey: ['model-pricing-config'], predicate: isConfig }
  // A read that began before the save would bring the old prices back.
  void client.cancelQueries(filters)
  const queries = client.getQueriesData<ModelPricingConfig>(filters)
  for (const [queryKey, config] of saved ? queries : []) {
    if (!config || !saved) continue
    const names = queryKey.slice(1)
    client.setQueryData(
      queryKey,
      names.length
        ? {
            ...config,
            entries: config.entries.map(
              (entry) =>
                saved.find((item) => item.model_name === entry.model_name) ??
                entry
            ),
          }
        : mergeModelPricing(config, saved)
    )
  }
  // Not awaited: the save is done, whatever these reads take. They bring what
  // others have changed meanwhile.
  void invalidateModelPricing(client)
}

export function useSaveModelPricing() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: saveModelPricing,
    onSuccess: (saved) => refreshAfterPricingSave(client, saved),
  })
}

// Only dirty model fields are applied to stored configuration. Display-only
// built-in expressions for other models never become administrator overrides.
export function buildPricingChanges(
  snapshot: ModelPricingConfig,
  before: PricingOptions,
  after: PricingOptions
): ModelPricingChange[] {
  const previous = pricingValuesByModel(before)
  const next = pricingValuesByModel(after)
  const entries = new Map(
    snapshot.entries.map((entry) => [entry.model_name, entry])
  )
  const changes: ModelPricingChange[] = []
  for (const name of new Set([...previous.keys(), ...next.keys()])) {
    const oldValues = previous.get(name) ?? {}
    const newValues = next.get(name) ?? {}
    const dirty = PRICING_KEYS.filter((key) =>
      key === 'billing_setting.plugin_billing_expr'
        ? !pluginExpressionsEqual(oldValues[key], newValues[key])
        : oldValues[key] !== newValues[key]
    )
    if (!dirty.length) continue
    const entry = entries.get(name)
    const pricing = { ...entry?.configured }
    for (const key of dirty) {
      delete pricing[key]
      if (newValues[key] !== undefined) {
        Object.assign(pricing, { [key]: newValues[key] })
      }
    }
    if (
      newValues['billing_setting.billing_mode'] === 'tiered_expr' &&
      dirty.some((key) => key !== 'billing_setting.plugin_billing_expr')
    ) {
      pricing['billing_setting.billing_mode'] = 'tiered_expr'
      pricing['billing_setting.billing_expr'] =
        newValues['billing_setting.billing_expr']
    }
    changes.push({
      model_name: name,
      expected_version: entry?.version ?? snapshot.empty_version,
      pricing,
    })
  }
  return changes
}
