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

import { useStatus } from '@/hooks/use-status'
import { requireServerSuccess } from '@/lib/server-error-message'

import { getPricing } from '../api'
import { isNovelAIModel, withNovelAIGroupFloor } from '../lib/model-helpers'
import { resolveModelSquareSettings } from '../lib/model-variants'
import type { GroupAccessRequirement } from '../types'

const EMPTY_GROUP_ACCESS: Record<string, GroupAccessRequirement> = {}
const EMPTY_FREE_GROUPS: string[] = []

export function usePricingData(enabled = true) {
  const { status } = useStatus()

  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ['pricing'],
    queryFn: async () => requireServerSuccess(await getPricing()),
    staleTime: 5 * 60 * 1000,
    enabled,
    // The model square shows its own error with a retry instead of an empty
    // list; other users of the prices show what they can without them.
    meta: { errorPage: false },
  })

  // Ensure rates never reach zero to prevent division errors
  const priceRate = useMemo(
    () => Math.max((status?.price as number) ?? 1, 0.001),
    [status?.price]
  )
  const usdExchangeRate = useMemo(
    () => Math.max((status?.usd_exchange_rate as number) ?? priceRate, 0.001),
    [status?.usd_exchange_rate, priceRate]
  )

  const novelAIPricing = data?.novelai_pricing?.enabled
    ? data.novelai_pricing
    : undefined

  const models = useMemo(() => {
    if (!data?.data || !data?.vendors) return []

    const vendorMap = new Map(data.vendors.map((v) => [v.id, v]))
    // NovelAI bills raise the group ratio to the table's floor.
    const novelAIGroupRatio = novelAIPricing
      ? withNovelAIGroupFloor(data.group_ratio, novelAIPricing.min_group_ratio)
      : data.group_ratio

    return data.data.map((model) => {
      const vendor = model.vendor_id
        ? vendorMap.get(model.vendor_id)
        : undefined
      return {
        ...model,
        key: model.model_name,
        vendor_name: vendor?.name,
        vendor_icon: vendor?.icon,
        vendor_description: vendor?.description,
        group_ratio: isNovelAIModel(model.model_name)
          ? novelAIGroupRatio
          : data.group_ratio,
      }
    })
  }, [data, novelAIPricing])

  const modelSquare = useMemo(
    () => resolveModelSquareSettings(data?.model_square),
    [data?.model_square]
  )

  return {
    models,
    vendors: data?.vendors ?? [],
    groupRatio: data?.group_ratio ?? {},
    usableGroup: data?.usable_group ?? {},
    endpointMap: data?.supported_endpoint ?? {},
    autoGroups: data?.auto_groups ?? [],
    groupAccess: data?.group_access ?? EMPTY_GROUP_ACCESS,
    freeGroups: data?.free_groups ?? EMPTY_FREE_GROUPS,
    novelAIPricing,
    modelSquare,
    modelOrder: data?.model_order,
    isLoading,
    error,
    /** Whether pricing data arrived; a failed refresh keeps the last data. */
    hasData: data !== undefined,
    refetch,
    priceRate,
    usdExchangeRate,
  }
}
