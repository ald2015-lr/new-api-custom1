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
import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'

import {
  getModelPricing,
  useModelPricing,
  type ModelPricingEntry,
} from '@/features/model-pricing/api'
import type { BatchPricingContext } from '@/features/model-pricing/batch-pricing'
import {
  pricingValuesByModel,
  type PricingOptions,
} from '@/features/model-pricing/pricing'
import { usePricingData } from '@/features/pricing/hooks/use-pricing-data'

// Longest list of model names in one request, in URL characters.
const NAMES_PER_REQUEST = 4000

async function getPricingEntries(
  names: string[]
): Promise<ModelPricingEntry[]> {
  const requests: string[][] = []
  let length = Number.POSITIVE_INFINITY
  for (const name of names) {
    const size = encodeURIComponent(name).length + '&model='.length
    if (length + size > NAMES_PER_REQUEST) {
      requests.push([])
      length = 0
    }
    requests.at(-1)?.push(name)
    length += size
  }
  const configs = await Promise.all(
    requests.map((request) => getModelPricing(request))
  )
  return configs.flatMap((config) => config.entries)
}

/**
 * What a batch edit has to know about the models it changes. The page's own
 * pricing list has every priced model; whether an unpriced model is a task
 * model is asked for all of them together. Until that is known there is no
 * context, so no price can be worked out.
 */
export function useBatchPricingContext(props: {
  savedOptions: PricingOptions
  draftOptions: PricingOptions
  /** Models known to be priced by task usage. */
  taskModels: ReadonlySet<string>
  names: string[]
}) {
  const { novelAIPricing } = usePricingData()
  const config = useModelPricing()
  const listed = useMemo(
    () =>
      new Map(config.data?.entries.map((entry) => [entry.model_name, entry])),
    [config.data]
  )
  const missing = props.names.filter((name) => !listed.has(name))
  const unlisted = useQuery({
    queryKey: ['model-pricing-config', 'batch', missing],
    queryFn: () => getPricingEntries(missing),
    enabled: config.isSuccess && missing.length > 0,
    refetchOnWindowFocus: false,
    meta: { errorToast: false },
  })
  const { savedOptions, draftOptions, taskModels } = props
  const saved = useMemo(
    () => pricingValuesByModel(savedOptions),
    [savedOptions]
  )
  const draft = useMemo(
    () => pricingValuesByModel(draftOptions),
    [draftOptions]
  )
  const ready = config.isSuccess && (missing.length === 0 || unlisted.isSuccess)
  const context = useMemo<BatchPricingContext | null>(() => {
    if (!ready) return null
    const entries = new Map(listed)
    for (const entry of unlisted.data ?? []) {
      entries.set(entry.model_name, entry)
    }
    return {
      saved,
      draft,
      entries,
      taskModels,
      novelAIPricing: novelAIPricing !== undefined,
    }
  }, [ready, listed, unlisted.data, saved, draft, taskModels, novelAIPricing])
  const failed = config.isError ? config : unlisted
  return {
    context,
    error: failed.error,
    retry: () => void failed.refetch(),
  }
}
