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
import { zodResolver } from '@hookform/resolvers/zod'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useForm, useWatch, type UseFormReturn } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import * as z from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  buildPricingChanges,
  convertibleModels,
  lookUpSave,
  mergeModelPricing,
  previewBulkPricingConversion,
  refreshAfterPricingSave,
  saveBulkPricingConversion,
  UnansweredSaveError,
  useModelPricing,
  useSaveModelPricing,
  type ModelPricingBulkConversion,
  type ModelPricingConfig,
  type UnansweredSave,
} from '@/features/model-pricing/api'
import { BulkPricingConversionDialog } from '@/features/model-pricing/bulk-pricing-conversion-dialog'
import {
  buildPriceChangeRows,
  PRICING_KEYS,
  pricingFormValues,
  pricingOptions,
  type PricingOptions,
} from '@/features/model-pricing/pricing'
import {
  FailedSaveAlert,
  PriceSurpriseAlert,
  PricingProblemsAlert,
} from '@/features/model-pricing/pricing-alerts'
import {
  carryPriceDraft,
  pricingVersions,
  replacedPrices,
  sameModelPricing,
  type PreviousPrice,
} from '@/features/model-pricing/pricing-reload'
import { useMediaQuery } from '@/hooks'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorStatus } from '@/lib/server-error-message'

import { FormNavigationGuard } from '../components/form-navigation-guard'
import { SettingsPageTitleStatusPortal } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'
import { positiveIntegerSchema } from '../utils/numeric-field'
import { GroupRatioForm } from './group-ratio-form'
import { ModelRatioForm } from './model-ratio-form'
import { ToolPriceSettings } from './tool-price-settings'
import { UpstreamRatioSync } from './upstream-ratio-sync'
import {
  formatJsonForTextarea,
  type JsonValidationError,
  normalizeJsonString,
  validateJsonString,
} from './utils'

type Translate = (key: string, options?: Record<string, unknown>) => string

function formatJsonValidationError(
  t: Translate,
  error?: JsonValidationError,
  fallback = 'Invalid JSON'
) {
  if (!error) return t(fallback)

  if (error.type === 'required') return t('Value is required')
  if (error.type === 'structure') {
    return t(
      fallback === 'Invalid JSON' ? 'JSON structure is invalid' : fallback
    )
  }

  let locationMessage: string
  if (error.line && error.column) {
    locationMessage = t(
      'JSON is invalid at line {{line}}, column {{column}}.',
      {
        line: error.line,
        column: error.column,
      }
    )
  } else if (error.position !== undefined) {
    locationMessage = t('JSON is invalid at position {{position}}.', {
      position: error.position,
    })
  } else {
    locationMessage = t('JSON is invalid. Please check the syntax.')
  }

  const parts = [locationMessage]

  if (error.missingCommaLine) {
    parts.push(
      t('Check line {{line}} for a missing comma.', {
        line: error.missingCommaLine,
      })
    )
  }

  return parts.join(' ')
}

function createJsonStringField(
  t: Translate,
  options?: Parameters<typeof validateJsonString>[1]
) {
  return z.string().superRefine((value, ctx) => {
    const result = validateJsonString(value, options)
    if (!result.valid) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: formatJsonValidationError(t, result.error, result.message),
      })
    }
  })
}

const createModelSchema = (t: Translate) =>
  z.object({
    ModelPrice: createJsonStringField(t),
    ModelRatio: createJsonStringField(t),
    CacheRatio: createJsonStringField(t),
    CreateCacheRatio: createJsonStringField(t),
    CompletionRatio: createJsonStringField(t),
    ImageRatio: createJsonStringField(t),
    AudioRatio: createJsonStringField(t),
    AudioCompletionRatio: createJsonStringField(t),
    ExposeRatioEnabled: z.boolean(),
    BillingMode: createJsonStringField(t),
    BillingExpr: createJsonStringField(t),
    PluginBillingExpr: createJsonStringField(t),
  })

const createGroupSchema = (t: Translate) =>
  z.object({
    // null is a blank field of the visual editor. The server would read it as
    // 0 and make the group free.
    GroupRatio: createJsonStringField(t, {
      predicate: (parsed) =>
        Object.values(parsed ?? {}).every(
          (ratio) => Number.isFinite(ratio) && ratio >= 0
        ),
      predicateMessage: 'Every group needs a ratio of 0 or more',
    }),
    TopupGroupRatio: createJsonStringField(t),
    UserUsableGroups: createJsonStringField(t),
    GroupGroupRatio: createJsonStringField(t),
    AutoGroups: createJsonStringField(t, {
      predicate: (parsed) =>
        Array.isArray(parsed) &&
        parsed.every((item) => typeof item === 'string'),
      predicateMessage: 'Expected a JSON array of group identifiers',
    }),
    MaxTokenAutoGroups: positiveIntegerSchema(t('Enter a positive integer')),
    DefaultUseAutoGroup: z.boolean(),
    GroupSpecialUsableGroup: createJsonStringField(t),
  })

type ModelFormValues = z.infer<ReturnType<typeof createModelSchema>>
type GroupFormValues = z.infer<ReturnType<typeof createGroupSchema>>
type RatioTabId =
  | 'models'
  | 'unset-models'
  | 'groups'
  | 'tool-prices'
  | 'upstream-sync'

/** Whether both hold the same prices, in whatever order the models are. */
function sameModelPrices(
  first: Record<string, string | boolean>,
  second: Record<string, string | boolean>
): boolean {
  const before = pricingOptions(first)
  const after = pricingOptions(second)
  return PRICING_KEYS.every((key) => {
    if (before[key] === after[key]) return true
    try {
      const values: Record<string, unknown> = JSON.parse(before[key])
      const others: Record<string, unknown> = JSON.parse(after[key])
      const names = Object.keys(values)
      return (
        names.length === Object.keys(others).length &&
        names.every((name) => values[name] === others[name])
      )
    } catch {
      return false
    }
  })
}

/** Asks before the page is left while price changes are not saved. */
function PriceDraftGuard(props: {
  form: UseFormReturn<ModelFormValues>
  savedValues: ModelFormValues
  isEditing: boolean
}) {
  const draft = useWatch({
    control: props.form.control,
    compute: (values: ModelFormValues) => ({
      options: pricingOptions(values),
      exposeRatio: values.ExposeRatioEnabled,
    }),
  })
  const { savedValues } = props
  const changed = useMemo(
    () =>
      draft.exposeRatio !== savedValues.ExposeRatioEnabled ||
      buildPriceChangeRows(pricingOptions(savedValues), draft.options).length >
        0,
    [draft, savedValues]
  )
  return <FormNavigationGuard when={changed || props.isEditing} />
}

type RatioSettingsCardProps = {
  modelDefaults: ModelFormValues
  groupDefaults: GroupFormValues
  toolPricesDefault: string
  titleKey?: string
  visibleTabs?: RatioTabId[]
}

export function RatioSettingsCard({
  modelDefaults: initialModelDefaults,
  groupDefaults,
  toolPricesDefault,
  titleKey = 'Pricing Ratios',
  visibleTabs = ['models', 'groups', 'tool-prices', 'upstream-sync'],
}: RatioSettingsCardProps) {
  const { t } = useTranslation()
  const isMobile = useMediaQuery('(max-width: 639px)')
  const updateOption = useUpdateOption()
  const [confirmOpen, setConfirmOpen] = useState(false)

  const queryClient = useQueryClient()
  const pricingQuery = useModelPricing([], true, { staleTime: 0 })
  const savePricing = useSaveModelPricing()
  const [bulkConversion, setBulkConversion] =
    useState<ModelPricingBulkConversion | null>(null)
  const [pricingBaseline, setPricingBaseline] =
    useState<ModelPricingConfig | null>(null)
  // Kept until the page is left, so a wrong batch change can be taken back.
  const [previousPrices, setPreviousPrices] = useState<ReadonlyMap<
    string,
    PreviousPrice
  > | null>(null)
  // Set while a save has failed, until another one succeeds or the prices are
  // loaded again, and as long as the end of a save is not known.
  const [failedSave, setFailedSave] = useState<{
    error?: unknown
    /** The saves nobody knows the end of yet. */
    unanswered: UnansweredSave[]
    /** Whether another save has succeeded after them. */
    isOvertaken?: boolean
    /** Whether the page still has to ask for them by itself. */
    awaitsLook?: boolean
  } | null>(null)
  // Models that have another price than the page showed before.
  const [surprises, setSurprises] = useState<{
    /** Their unsaved change gave way to a price somebody else saved. */
    dropped: string[]
    /** A save that got no answer changed them. */
    late: string[]
  }>({ dropped: [], late: [] })
  // Whether the open editor or the confirmation of a save is in use.
  const [isEditing, setIsEditing] = useState(false)
  // Tells a look at the server whether a save has ended since it began.
  const endedSaves = useRef(0)
  // Unsaved changes that go back into the form once it holds reloaded prices.
  const carriedDraft = useRef<{
    prices: PricingOptions
    exposeRatio: boolean
  } | null>(null)
  // Models that have their former price again need no restoring.
  const restorablePrices = useMemo(() => {
    if (!previousPrices || !pricingBaseline) return null
    const versionNow = pricingVersions(pricingBaseline)
    const changed = [...previousPrices].filter(
      ([name, price]) => versionNow(name) !== price.version
    )
    return changed.length > 0 ? new Map(changed) : null
  }, [previousPrices, pricingBaseline])
  const noteFailedSave = useCallback((error: unknown) => {
    endedSaves.current += 1
    setFailedSave((previous) => ({
      error,
      unanswered: [
        ...(previous?.unanswered ?? []),
        ...(error instanceof UnansweredSaveError ? [error.save] : []),
      ],
    }))
  }, [])
  /**
   * Goes on with the prices after a save of these models, null when they could
   * not be read, and keeps what the save replaced.
   */
  const takeOverSave = useCallback(
    (
      names: string[],
      now: ModelPricingConfig | null,
      before: ModelPricingConfig | null = pricingBaseline
    ) => {
      endedSaves.current += 1
      if (!before) return
      const replaced = replacedPrices(names, before, now)
      // Without a changed price there is nothing to restore, and an earlier
      // save stays the last one.
      if (replaced.size > 0) setPreviousPrices(replaced)
      setPricingBaseline(now)
      setSurprises({ dropped: [], late: [] })
      // A save before it that got no answer may still change prices, also those
      // of models this one leaves alone.
      setFailedSave((failed) =>
        failed?.unanswered.length
          ? {
              unanswered: failed.unanswered,
              isOvertaken: true,
              awaitsLook: true,
            }
          : null
      )
    },
    [pricingBaseline]
  )
  const { refetch: refetchPricing } = pricingQuery
  // Everything but the switch comes from the baseline: other settings that are
  // saved or loaded again must not reset the form and drop the draft.
  const exposeRatioDefault = initialModelDefaults.ExposeRatioEnabled
  const baselineDefaults = useMemo(
    () =>
      pricingBaseline && {
        ...pricingFormValues(pricingBaseline.options),
        ExposeRatioEnabled: exposeRatioDefault,
      },
    [exposeRatioDefault, pricingBaseline]
  )
  const modelDefaults = baselineDefaults ?? initialModelDefaults
  const resetMutation = useMutation({
    mutationFn: async () => {
      if (!pricingBaseline) return
      const changes = pricingBaseline.entries.map((entry) => ({
        model_name: entry.model_name,
        expected_version: entry.version,
        pricing: {},
        reset: true,
      }))
      const saved = await savePricing.mutateAsync(changes).catch((error) => {
        noteFailedSave(error)
        throw error
      })
      takeOverSave(
        changes.map((change) => change.model_name),
        mergeModelPricing(pricingBaseline, saved)
      )
    },
    onSuccess: () => {
      toast.success(t('Model prices reset successfully'))
      setConfirmOpen(false)
    },
    onError: (error) => {
      handleServerError(error)
      // The page tells which models are in the way and offers to reload them.
      setConfirmOpen(false)
    },
  })

  const bulkConversionPreview = useMutation({
    mutationFn: previewBulkPricingConversion,
    onSuccess: setBulkConversion,
    onError: (error) =>
      handleServerError(error, t('Failed to prepare pricing conversion')),
  })
  const bulkConversionSave = useMutation({
    mutationFn: async (preview: ModelPricingBulkConversion) => {
      const result = await saveBulkPricingConversion(preview).catch((error) => {
        noteFailedSave(error)
        throw error
      })
      refreshAfterPricingSave(queryClient, result.entries)
      // A node that still runs an older version answers without the prices, but
      // the list that is being read again now has them. One that failed to load
      // must not pass for the saved prices: the page then waits for the next.
      let config: ModelPricingConfig | null = null
      if (pricingBaseline && result.entries) {
        config = mergeModelPricing(pricingBaseline, result.entries)
      } else {
        const refreshed = await refetchPricing({ cancelRefetch: false })
        if (refreshed.isSuccess) config = refreshed.data
      }
      // The server converted the prices it sent with the preview. They may be
      // newer than the ones on this page.
      takeOverSave(
        convertibleModels(result),
        config,
        pricingBaseline &&
          mergeModelPricing(pricingBaseline, preview.entries ?? [])
      )
      return result
    },
    onSuccess: (result) => {
      setBulkConversion(null)
      toast.success(
        t('Converted {{count}} models to billing expressions', {
          count: convertibleModels(result).length,
        })
      )
    },
    onError: (error) => {
      handleServerError(error)
      // After a conflict only a new preview can be saved.
      if (
        error instanceof UnansweredSaveError ||
        getServerErrorStatus(error) === 409
      ) {
        setBulkConversion(null)
      }
    },
  })

  const modelNormalizedDefaults = useRef({
    ModelPrice: normalizeJsonString(modelDefaults.ModelPrice),
    ModelRatio: normalizeJsonString(modelDefaults.ModelRatio),
    CacheRatio: normalizeJsonString(modelDefaults.CacheRatio),
    CreateCacheRatio: normalizeJsonString(modelDefaults.CreateCacheRatio),
    CompletionRatio: normalizeJsonString(modelDefaults.CompletionRatio),
    ImageRatio: normalizeJsonString(modelDefaults.ImageRatio),
    AudioRatio: normalizeJsonString(modelDefaults.AudioRatio),
    AudioCompletionRatio: normalizeJsonString(
      modelDefaults.AudioCompletionRatio
    ),
    ExposeRatioEnabled: modelDefaults.ExposeRatioEnabled,
    BillingMode: normalizeJsonString(modelDefaults.BillingMode),
    BillingExpr: normalizeJsonString(modelDefaults.BillingExpr),
    PluginBillingExpr: normalizeJsonString(modelDefaults.PluginBillingExpr),
  })
  const [savedModelValues, setSavedModelValues] = useState(
    modelNormalizedDefaults.current
  )

  const groupNormalizedDefaults = useRef({
    GroupRatio: normalizeJsonString(groupDefaults.GroupRatio),
    TopupGroupRatio: normalizeJsonString(groupDefaults.TopupGroupRatio),
    UserUsableGroups: normalizeJsonString(groupDefaults.UserUsableGroups),
    GroupGroupRatio: normalizeJsonString(groupDefaults.GroupGroupRatio),
    AutoGroups: normalizeJsonString(groupDefaults.AutoGroups),
    MaxTokenAutoGroups: groupDefaults.MaxTokenAutoGroups,
    DefaultUseAutoGroup: groupDefaults.DefaultUseAutoGroup,
    GroupSpecialUsableGroup: normalizeJsonString(
      groupDefaults.GroupSpecialUsableGroup
    ),
  })
  const modelSchema = useMemo(() => createModelSchema(t), [t])
  const groupSchema = useMemo(() => createGroupSchema(t), [t])

  const modelForm = useForm<ModelFormValues>({
    resolver: zodResolver(modelSchema),
    mode: 'onChange',
    defaultValues: {
      ...modelDefaults,
      ModelPrice: formatJsonForTextarea(modelDefaults.ModelPrice),
      ModelRatio: formatJsonForTextarea(modelDefaults.ModelRatio),
      CacheRatio: formatJsonForTextarea(modelDefaults.CacheRatio),
      CreateCacheRatio: formatJsonForTextarea(modelDefaults.CreateCacheRatio),
      CompletionRatio: formatJsonForTextarea(modelDefaults.CompletionRatio),
      ImageRatio: formatJsonForTextarea(modelDefaults.ImageRatio),
      AudioRatio: formatJsonForTextarea(modelDefaults.AudioRatio),
      AudioCompletionRatio: formatJsonForTextarea(
        modelDefaults.AudioCompletionRatio
      ),
      BillingMode: formatJsonForTextarea(modelDefaults.BillingMode),
      BillingExpr: formatJsonForTextarea(modelDefaults.BillingExpr),
      PluginBillingExpr: formatJsonForTextarea(modelDefaults.PluginBillingExpr),
    },
  })

  const groupForm = useForm<GroupFormValues>({
    resolver: zodResolver(groupSchema),
    mode: 'onChange',
    defaultValues: {
      ...groupDefaults,
      GroupRatio: formatJsonForTextarea(groupDefaults.GroupRatio),
      TopupGroupRatio: formatJsonForTextarea(groupDefaults.TopupGroupRatio),
      UserUsableGroups: formatJsonForTextarea(groupDefaults.UserUsableGroups),
      GroupGroupRatio: formatJsonForTextarea(groupDefaults.GroupGroupRatio),
      AutoGroups: formatJsonForTextarea(groupDefaults.AutoGroups),
      GroupSpecialUsableGroup: formatJsonForTextarea(
        groupDefaults.GroupSpecialUsableGroup
      ),
    },
  })

  useEffect(() => {
    const saved = modelNormalizedDefaults.current
    const loaded = {
      ModelPrice: normalizeJsonString(modelDefaults.ModelPrice),
      ModelRatio: normalizeJsonString(modelDefaults.ModelRatio),
      CacheRatio: normalizeJsonString(modelDefaults.CacheRatio),
      CreateCacheRatio: normalizeJsonString(modelDefaults.CreateCacheRatio),
      CompletionRatio: normalizeJsonString(modelDefaults.CompletionRatio),
      ImageRatio: normalizeJsonString(modelDefaults.ImageRatio),
      AudioRatio: normalizeJsonString(modelDefaults.AudioRatio),
      AudioCompletionRatio: normalizeJsonString(
        modelDefaults.AudioCompletionRatio
      ),
      ExposeRatioEnabled: modelDefaults.ExposeRatioEnabled,
      BillingMode: normalizeJsonString(modelDefaults.BillingMode),
      BillingExpr: normalizeJsonString(modelDefaults.BillingExpr),
      PluginBillingExpr: normalizeJsonString(modelDefaults.PluginBillingExpr),
    }
    modelNormalizedDefaults.current = loaded
    setSavedModelValues(loaded)
    const carried = carriedDraft.current
    carriedDraft.current = null
    // The settings are read again after every save. Without another price the
    // form keeps what was typed since.
    if (!carried && sameModelPrices(saved, loaded)) {
      if (saved.ExposeRatioEnabled !== loaded.ExposeRatioEnabled) {
        modelForm.setValue('ExposeRatioEnabled', loaded.ExposeRatioEnabled)
      }
      return
    }

    modelForm.reset({
      ...modelDefaults,
      ModelPrice: formatJsonForTextarea(modelDefaults.ModelPrice),
      ModelRatio: formatJsonForTextarea(modelDefaults.ModelRatio),
      CacheRatio: formatJsonForTextarea(modelDefaults.CacheRatio),
      CreateCacheRatio: formatJsonForTextarea(modelDefaults.CreateCacheRatio),
      CompletionRatio: formatJsonForTextarea(modelDefaults.CompletionRatio),
      ImageRatio: formatJsonForTextarea(modelDefaults.ImageRatio),
      AudioRatio: formatJsonForTextarea(modelDefaults.AudioRatio),
      AudioCompletionRatio: formatJsonForTextarea(
        modelDefaults.AudioCompletionRatio
      ),
      BillingMode: formatJsonForTextarea(modelDefaults.BillingMode),
      BillingExpr: formatJsonForTextarea(modelDefaults.BillingExpr),
      PluginBillingExpr: formatJsonForTextarea(modelDefaults.PluginBillingExpr),
    })
    if (!carried) return
    for (const [field, value] of Object.entries({
      ...pricingFormValues(carried.prices),
      ExposeRatioEnabled: carried.exposeRatio,
    })) {
      modelForm.setValue(field as keyof ModelFormValues, value, {
        shouldDirty: true,
      })
    }
  }, [modelDefaults, modelForm])

  useEffect(() => {
    const saved = groupNormalizedDefaults.current
    const loaded = {
      GroupRatio: normalizeJsonString(groupDefaults.GroupRatio),
      TopupGroupRatio: normalizeJsonString(groupDefaults.TopupGroupRatio),
      UserUsableGroups: normalizeJsonString(groupDefaults.UserUsableGroups),
      GroupGroupRatio: normalizeJsonString(groupDefaults.GroupGroupRatio),
      AutoGroups: normalizeJsonString(groupDefaults.AutoGroups),
      MaxTokenAutoGroups: groupDefaults.MaxTokenAutoGroups,
      DefaultUseAutoGroup: groupDefaults.DefaultUseAutoGroup,
      GroupSpecialUsableGroup: normalizeJsonString(
        groupDefaults.GroupSpecialUsableGroup
      ),
    }
    groupNormalizedDefaults.current = loaded
    // As above: keep what was typed while the settings were read again.
    if (
      (Object.keys(loaded) as Array<keyof typeof loaded>).every(
        (key) => saved[key] === loaded[key]
      )
    ) {
      return
    }

    groupForm.reset({
      ...groupDefaults,
      GroupRatio: formatJsonForTextarea(groupDefaults.GroupRatio),
      TopupGroupRatio: formatJsonForTextarea(groupDefaults.TopupGroupRatio),
      UserUsableGroups: formatJsonForTextarea(groupDefaults.UserUsableGroups),
      GroupGroupRatio: formatJsonForTextarea(groupDefaults.GroupGroupRatio),
      AutoGroups: formatJsonForTextarea(groupDefaults.AutoGroups),
      GroupSpecialUsableGroup: formatJsonForTextarea(
        groupDefaults.GroupSpecialUsableGroup
      ),
    })
  }, [groupDefaults, groupForm])

  const saveModelRatios = useCallback(
    async (values: ModelFormValues) => {
      const normalized = {
        ModelPrice: normalizeJsonString(values.ModelPrice),
        ModelRatio: normalizeJsonString(values.ModelRatio),
        CacheRatio: normalizeJsonString(values.CacheRatio),
        CreateCacheRatio: normalizeJsonString(values.CreateCacheRatio),
        CompletionRatio: normalizeJsonString(values.CompletionRatio),
        ImageRatio: normalizeJsonString(values.ImageRatio),
        AudioRatio: normalizeJsonString(values.AudioRatio),
        AudioCompletionRatio: normalizeJsonString(values.AudioCompletionRatio),
        ExposeRatioEnabled: values.ExposeRatioEnabled,
        BillingMode: normalizeJsonString(values.BillingMode),
        BillingExpr: normalizeJsonString(values.BillingExpr),
        PluginBillingExpr: normalizeJsonString(values.PluginBillingExpr),
      }

      if (!pricingBaseline) return
      const visibilityChanged =
        normalized.ExposeRatioEnabled !==
        modelNormalizedDefaults.current.ExposeRatioEnabled
      try {
        const changes = buildPricingChanges(
          pricingBaseline,
          pricingOptions(modelNormalizedDefaults.current),
          pricingOptions(normalized)
        )
        if (!changes.length && !visibilityChanged) {
          toast.info(t('No model price changes to save'))
          return
        }
        if (changes.length > 0) {
          const saved = await savePricing
            .mutateAsync(changes)
            .catch((error) => {
              noteFailedSave(error)
              throw error
            })
          modelNormalizedDefaults.current = {
            ...normalized,
            ExposeRatioEnabled:
              modelNormalizedDefaults.current.ExposeRatioEnabled,
          }
          // The answer holds the saved prices: no need to wait for the list.
          takeOverSave(
            changes.map((change) => change.model_name),
            mergeModelPricing(pricingBaseline, saved)
          )
          toast.success(t('Model pricing saved'))
        }
        if (visibilityChanged) {
          await updateOption.mutateAsync({
            key: 'ExposeRatioEnabled',
            value: normalized.ExposeRatioEnabled,
          })
          modelNormalizedDefaults.current = {
            ...modelNormalizedDefaults.current,
            ExposeRatioEnabled: normalized.ExposeRatioEnabled,
          }
          setSavedModelValues(modelNormalizedDefaults.current)
        }
      } catch (error) {
        handleServerError(error)
      }
    },
    [
      t,
      updateOption,
      pricingBaseline,
      savePricing,
      noteFailedSave,
      takeOverSave,
    ]
  )

  /**
   * Goes on with prices the server has. Unsaved changes stay in the form; `own`
   * are models a save of this page has changed. Null while the form holds no
   * valid prices.
   */
  const adoptPricing = useCallback(
    (now: ModelPricingConfig, own: string[]) => {
      if (!pricingBaseline) return null
      // Mostly the list has nothing new after a save, and nothing is drawn.
      if (sameModelPricing(pricingBaseline, now)) {
        return { dropped: [], late: [], replaced: null }
      }
      let carried: ReturnType<typeof carryPriceDraft>
      try {
        carried = carryPriceDraft({
          before: pricingBaseline,
          saved: pricingOptions(modelNormalizedDefaults.current),
          draft: pricingOptions(modelForm.getValues()),
          now,
          own: new Set(own),
        })
      } catch {
        return null
      }
      // Without another price the form, and with it the draft, stays as it is.
      if (
        !sameModelPrices(
          pricingFormValues(pricingBaseline.options),
          pricingFormValues(now.options)
        )
      ) {
        carriedDraft.current = {
          prices: carried.draft,
          exposeRatio: modelForm.getValues('ExposeRatioEnabled'),
        }
      }
      setPricingBaseline(now)
      return {
        dropped: carried.dropped,
        late: carried.late,
        replaced: replacedPrices(own, pricingBaseline, now),
      }
    },
    [pricingBaseline, modelForm]
  )

  const isSavingPrices =
    savePricing.isPending ||
    bulkConversionSave.isPending ||
    resetMutation.isPending
  // Asks what became of the saves without an answer and takes over the saved
  // prices, without giving up what is not saved yet. In the background, after
  // another save, it leaves the page alone while somebody works in it.
  const reloadPricing = useMutation({
    mutationFn: async (_: { isBackground: boolean }) => {
      const endedBefore = endedSaves.current
      const unanswered = failedSave?.unanswered ?? []
      const looks = await Promise.all(unanswered.map(lookUpSave))
      const found = looks.flatMap((look) => look.stored ?? [])
      const own = [...new Set(found.flatMap((save) => save.names))]
      if (own.length > 0) {
        refreshAfterPricingSave(
          queryClient,
          found.flatMap((save) => save.entries)
        )
      }
      // Read after the looks, so that it holds at least what they have found.
      const refreshed = await refetchPricing({
        cancelRefetch: own.length === 0,
      })
      return {
        endedBefore,
        own,
        now: refreshed.isSuccess ? refreshed.data : null,
        // Until the server has told, any of them may still be stored.
        unanswered: unanswered.filter((_save, index) => {
          const { stored, isOver } = looks[index]
          return !stored || (!stored.complete && !isOver)
        }),
        isStored: own.length > 0 || found.some((save) => save.complete),
        wasAsked: found.length > 0,
      }
    },
    onSuccess: (look, { isBackground }) => {
      const wasOvertaken = look.endedBefore !== endedSaves.current
      if (wasOvertaken || isSavingPrices) return
      if (isBackground && isEditing) return
      const adopted = look.now && adoptPricing(look.now, look.own)
      if (!adopted) {
        setFailedSave((failed) => failed && { ...failed, awaitsLook: false })
        if (look.now && pricingBaseline && !isBackground) {
          toast.error(t('JSON is invalid. Please check the syntax.'))
        }
        return
      }
      const { dropped, late, replaced } = adopted
      if (replaced?.size) {
        // With a save after it, both are undone together.
        setPreviousPrices((previous) =>
          failedSave?.isOvertaken && previous
            ? new Map([...replaced, ...previous])
            : replaced
        )
      }
      setSurprises({ dropped, late })
      setFailedSave(
        look.unanswered.length > 0
          ? {
              unanswered: look.unanswered,
              isOvertaken: failedSave?.isOvertaken,
            }
          : null
      )
      if (isBackground) return
      if (look.unanswered.length > 0) {
        toast.info(
          t(
            'The server did not answer. The save may still be running, so it is not known yet whether the prices were saved. You can safely save the same prices again.'
          )
        )
      } else if (look.isStored && late.length === 0) {
        toast.success(
          t('The last save did go through. These are the saved prices.')
        )
      } else if (look.wasAsked && !look.isStored && dropped.length === 0) {
        toast.info(
          t(
            'The save that got no answer was not stored. What you have not saved yet is still on the page.'
          )
        )
      }
    },
  })
  const { mutate: startReload } = reloadPricing

  const isIdle = !isEditing && !isSavingPrices && !reloadPricing.isPending
  useEffect(() => {
    if (isIdle && failedSave?.awaitsLook) startReload({ isBackground: true })
  }, [isIdle, failedSave, startReload])
  // The page follows the list whenever it is read again, also after a save in
  // another tab. While a save has failed, that is left to "Reload pricing".
  const loadedPricing =
    pricingQuery.isSuccess && pricingQuery.isFetchedAfterMount
      ? pricingQuery.data
      : undefined
  const canFollow = isIdle && !failedSave
  useEffect(() => {
    if (!loadedPricing || loadedPricing === pricingBaseline) return
    if (!pricingBaseline) {
      setPricingBaseline(loadedPricing)
      return
    }
    if (!canFollow) return
    const dropped = adoptPricing(loadedPricing, [])?.dropped ?? []
    if (dropped.length > 0) {
      setSurprises((previous) => ({
        ...previous,
        dropped: [...new Set([...previous.dropped, ...dropped])],
      }))
    }
  }, [adoptPricing, canFollow, loadedPricing, pricingBaseline])

  const saveGroupRatios = useCallback(
    async (values: GroupFormValues) => {
      const normalized = {
        GroupRatio: normalizeJsonString(values.GroupRatio),
        TopupGroupRatio: normalizeJsonString(values.TopupGroupRatio),
        UserUsableGroups: normalizeJsonString(values.UserUsableGroups),
        GroupGroupRatio: normalizeJsonString(values.GroupGroupRatio),
        AutoGroups: normalizeJsonString(values.AutoGroups),
        MaxTokenAutoGroups: values.MaxTokenAutoGroups,
        DefaultUseAutoGroup: values.DefaultUseAutoGroup,
        GroupSpecialUsableGroup: normalizeJsonString(
          values.GroupSpecialUsableGroup
        ),
      }

      // Map form field names to API keys (most are 1:1, except GroupSpecialUsableGroup)
      const apiKeyMap: Record<string, string> = {
        GroupSpecialUsableGroup:
          'group_ratio_setting.group_special_usable_group',
      }

      const updates = (
        Object.keys(normalized) as Array<keyof typeof normalized>
      ).filter(
        (key) => normalized[key] !== groupNormalizedDefaults.current[key]
      )

      if (updates.length === 0) return
      // One request: a failure leaves all of them as they were.
      await updateOption.mutateAsync(
        updates.map((key) => ({
          key: apiKeyMap[key] || key,
          value: normalized[key],
        }))
      )

      groupNormalizedDefaults.current = normalized
    },
    [updateOption]
  )

  const handleResetRatios = useCallback(() => {
    setConfirmOpen(true)
  }, [])

  const { mutate: resetMutate } = resetMutation
  const handleConfirmReset = useCallback(() => {
    resetMutate()
  }, [resetMutate])

  const tabLabels: Record<RatioTabId, string> = {
    models: 'Model prices',
    'unset-models': 'Unset price models',
    groups: 'Group ratios',
    'tool-prices': 'Tool prices',
    'upstream-sync': 'Upstream price sync',
  }
  const tabsGridClass =
    {
      1: 'grid-cols-1',
      2: 'grid-cols-2',
      3: 'grid-cols-3',
      4: 'grid-cols-4',
      5: 'grid-cols-5',
    }[visibleTabs.length] ?? 'grid-cols-4'
  const defaultTab = visibleTabs[0] ?? 'models'

  const renderTabContent = (tab: RatioTabId) => {
    if (tab === 'models' || tab === 'unset-models') {
      // A failed refresh of the list must not take away the open editor.
      if (pricingQuery.isError && !pricingBaseline) {
        return (
          <ErrorState
            description={pricingQuery.error.message}
            onRetry={() => startReload({ isBackground: false })}
          />
        )
      }
      if (!pricingBaseline) return <LoadingState />
      return (
        <>
          <PricingProblemsAlert problems={pricingBaseline.problems} />
          {failedSave && (
            <FailedSaveAlert
              error={failedSave.error}
              uncertain={failedSave.unanswered.length > 0}
              isOvertaken={failedSave.isOvertaken}
              isReloading={reloadPricing.isPending}
              onReload={() => startReload({ isBackground: false })}
            />
          )}
          <PriceSurpriseAlert
            text={t(
              'Somebody else changed these {{count}} models meanwhile. Their new saved price stays, and your change to them is gone.',
              { count: surprises.dropped.length }
            )}
            models={surprises.dropped}
          />
          <PriceSurpriseAlert
            text={t(
              'The save that got no answer did go through. These {{count}} models have its prices now.',
              { count: surprises.late.length }
            )}
            models={surprises.late}
          />
          <ModelRatioForm
            form={modelForm}
            savedValues={savedModelValues}
            previousPrices={restorablePrices}
            onEditingChange={setIsEditing}
            onSave={saveModelRatios}
            onReset={handleResetRatios}
            onConvertAll={() => bulkConversionPreview.mutate()}
            isSaving={
              updateOption.isPending ||
              savePricing.isPending ||
              bulkConversionSave.isPending ||
              (reloadPricing.isPending && !reloadPricing.variables.isBackground)
            }
            isResetting={resetMutation.isPending}
            isPreparingConversion={bulkConversionPreview.isPending}
            variant={tab === 'unset-models' ? 'unset' : 'default'}
          />
        </>
      )
    }
    if (tab === 'groups') {
      return (
        <GroupRatioForm
          form={groupForm}
          onSave={saveGroupRatios}
          isSaving={updateOption.isPending}
        />
      )
    }
    if (tab === 'tool-prices') {
      return <ToolPriceSettings defaultValue={toolPricesDefault} />
    }
    return <UpstreamRatioSync />
  }

  const renderTabSwitcher = () => (
    <TabsList
      className={
        isMobile
          ? 'flex w-full justify-start overflow-x-auto'
          : `grid w-fit max-w-full ${tabsGridClass}`
      }
    >
      {visibleTabs.map((tab) => (
        <TabsTrigger
          key={tab}
          value={tab}
          className={isMobile ? 'flex-none px-3' : undefined}
        >
          {t(tabLabels[tab])}
        </TabsTrigger>
      ))}
    </TabsList>
  )

  return (
    <>
      {visibleTabs.length === 1 ? (
        <SettingsSection
          title={t(titleKey)}
          className={
            defaultTab === 'models' || defaultTab === 'unset-models'
              ? 'min-h-0 flex-1'
              : undefined
          }
        >
          {renderTabContent(defaultTab)}
        </SettingsSection>
      ) : (
        <Tabs defaultValue={defaultTab} className='h-full min-h-0 gap-6'>
          {/* The phone title row is too narrow for the tabs. */}
          {isMobile ? (
            renderTabSwitcher()
          ) : (
            <SettingsPageTitleStatusPortal>
              {renderTabSwitcher()}
            </SettingsPageTitleStatusPortal>
          )}

          <SettingsSection title={t(titleKey)} className='min-h-0 flex-1'>
            {visibleTabs.map((tab) => (
              <TabsContent
                key={tab}
                value={tab}
                className={
                  tab === 'models' || tab === 'unset-models'
                    ? 'flex min-h-0 flex-col data-hidden:hidden'
                    : 'min-h-0'
                }
              >
                {renderTabContent(tab)}
              </TabsContent>
            ))}
          </SettingsSection>
        </Tabs>
      )}

      <PriceDraftGuard
        form={modelForm}
        savedValues={savedModelValues}
        isEditing={isEditing}
      />

      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Reset all model prices?')}
        desc={t(
          'This will clear custom pricing ratios and revert to upstream defaults.'
        )}
        destructive
        isLoading={resetMutation.isPending}
        handleConfirm={handleConfirmReset}
        confirmText={t('Reset')}
      />
      {bulkConversion && (
        <BulkPricingConversionDialog
          preview={bulkConversion}
          isConverting={bulkConversionSave.isPending}
          discardsUnsavedChanges={
            isEditing ||
            buildPriceChangeRows(
              pricingOptions(savedModelValues),
              pricingOptions(modelForm.getValues())
            ).length > 0
          }
          onCancel={() => setBulkConversion(null)}
          onConfirm={() => bulkConversionSave.mutate(bulkConversion)}
        />
      )}
    </>
  )
}
