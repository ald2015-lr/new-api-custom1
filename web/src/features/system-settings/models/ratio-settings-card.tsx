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
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  buildPricingChanges,
  convertAllModelPricing,
  convertibleModels,
  lookUpSave,
  mergeModelPricing,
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
  PricingProblemsAlert,
} from '@/features/model-pricing/pricing-alerts'
import {
  carryPriceDraft,
  pricingVersions,
  replacedPrices,
  type PreviousPrice,
} from '@/features/model-pricing/pricing-reload'
import { useMediaQuery } from '@/hooks'
import { handleServerError } from '@/lib/handle-server-error'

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
    GroupRatio: createJsonStringField(t),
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
  pendingEditor: boolean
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
  return <FormNavigationGuard when={changed || props.pendingEditor} />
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
  const pricingQuery = useModelPricing()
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
  // loaded again. `unanswered` are the saves nobody knows the end of yet.
  const [failedSave, setFailedSave] = useState<{
    error?: unknown
    unanswered: UnansweredSave[]
  } | null>(null)
  // Models whose unsaved change gave way to a price somebody else saved.
  const [droppedChanges, setDroppedChanges] = useState<string[]>([])
  const [pendingEditor, setPendingEditor] = useState(false)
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
    (names: string[], now: ModelPricingConfig | null) => {
      if (!pricingBaseline) return
      const replaced = replacedPrices(names, pricingBaseline, now)
      // Without a changed price there is nothing to restore, and an earlier
      // save stays the last one.
      if (replaced.size > 0) setPreviousPrices(replaced)
      setPricingBaseline(now)
      setFailedSave(null)
      setDroppedChanges([])
    },
    [pricingBaseline]
  )
  const { refetch: refetchPricing } = pricingQuery
  useEffect(() => {
    if (!pricingBaseline && pricingQuery.isSuccess) {
      setPricingBaseline(pricingQuery.data)
    }
  }, [pricingBaseline, pricingQuery.isSuccess, pricingQuery.data])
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
    mutationFn: () => convertAllModelPricing(true),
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
      takeOverSave(convertibleModels(result), config)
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
      if (error instanceof UnansweredSaveError) setBulkConversion(null)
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
          // The answer holds the saved prices: no need to read them all again.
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

  // Takes over the saved prices after a failed save, without giving up what is
  // not saved yet.
  const reloadPricing = useMutation({
    mutationFn: async () => {
      const refreshed = await refetchPricing()
      if (!refreshed.isSuccess || !pricingBaseline) return
      const unanswered = failedSave?.unanswered ?? []
      const looks = await Promise.all(unanswered.map(lookUpSave))
      const found = looks.flatMap((look) => look.stored ?? [])
      const own = [...new Set(found.flatMap((save) => save.names))]
      // A save that was stored since the list was read is in its own answer.
      const entries = found.flatMap((save) => save.entries)
      const now = found.reduce(
        (config, save) => mergeModelPricing(config, save.entries),
        refreshed.data
      )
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
        toast.error(t('JSON is invalid. Please check the syntax.'))
        return
      }
      // Unchanged prices leave the form, and with it the draft, as it is.
      if (now !== pricingBaseline) {
        carriedDraft.current = {
          prices: carried.draft,
          exposeRatio: modelForm.getValues('ExposeRatioEnabled'),
        }
      }
      takeOverSave(own, now)
      setDroppedChanges(carried.dropped)
      const isStored = own.length > 0 || found.some((save) => save.complete)
      const running = unanswered.filter(
        (_save, index) => !looks[index].isOver && !looks[index].stored?.complete
      )
      if (isStored) {
        refreshAfterPricingSave(queryClient, entries)
        toast.success(
          t('The last save did go through. These are the saved prices.')
        )
      } else if (running.length > 0) {
        setFailedSave({ unanswered: running })
        toast.info(
          t(
            'The server did not answer. The save may still be running, so it is not known yet whether the prices were saved. You can safely save the same prices again.'
          )
        )
      } else if (found.length > 0 && carried.dropped.length === 0) {
        toast.info(
          t('The last save did not go through. Your changes are still unsaved.')
        )
      }
    },
  })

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
            onRetry={() => reloadPricing.mutate()}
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
              isReloading={reloadPricing.isPending}
              onReload={() => reloadPricing.mutate()}
            />
          )}
          {droppedChanges.length > 0 && (
            <Alert className='mb-3 shrink-0 border-amber-500/40 bg-amber-500/10 text-amber-900 dark:text-amber-100'>
              <AlertDescription className='text-inherit'>
                <p className='font-medium'>
                  {t(
                    'Somebody else changed these {{count}} models meanwhile. Their new saved price stays, and your change to them is gone.',
                    { count: droppedChanges.length }
                  )}
                </p>
                <p className='max-h-24 overflow-y-auto break-all'>
                  {droppedChanges.join(', ')}
                </p>
              </AlertDescription>
            </Alert>
          )}
          <ModelRatioForm
            form={modelForm}
            savedValues={savedModelValues}
            previousPrices={restorablePrices}
            onPendingEditorChange={setPendingEditor}
            onSave={saveModelRatios}
            onReset={handleResetRatios}
            onConvertAll={() => bulkConversionPreview.mutate()}
            isSaving={
              updateOption.isPending ||
              savePricing.isPending ||
              bulkConversionSave.isPending ||
              reloadPricing.isPending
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
        pendingEditor={pendingEditor}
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
            pendingEditor ||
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
