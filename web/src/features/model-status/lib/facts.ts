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
import { formatNumber } from '@/lib/format'

import { CHANNEL_CHECK_FACT_KEYS, MODEL_STATUS_FACT_KEYS } from '../constants'
import type { PublicModelSummary } from '../types'

/** One line of the Details dialog: an i18n key and its interpolations. */
export type ModelStatusFact = {
  key: string
  params?: Record<string, string>
}

/**
 * The deep comparison facts of a name, built only from its own fields:
 * recent audits, the reference, live traffic alerts and channel spot
 * checks. Counts are formatted for `locale` (an Intl locale).
 */
export function modelStatusFacts(
  item: PublicModelSummary,
  locale?: string
): ModelStatusFact[] {
  const facts: ModelStatusFact[] = []
  if (item.audits_in_window > 0) {
    facts.push({
      key: MODEL_STATUS_FACT_KEYS.recentAudits,
      params: {
        passes: formatNumber(item.passes_in_window, locale),
        audits: formatNumber(item.audits_in_window, locale),
      },
    })
  }
  if (item.reference_source === 'official') {
    facts.push({ key: MODEL_STATUS_FACT_KEYS.referenceOfficial })
  } else if (item.reference_source === 'openrouter') {
    facts.push({ key: MODEL_STATUS_FACT_KEYS.referenceOpenRouter })
  }
  if (item.deep) {
    facts.push({
      key: MODEL_STATUS_FACT_KEYS.liveAlerts,
      params: { alerts: formatNumber(item.live_alerts_7d, locale) },
    })
    const channelCheckKey = CHANNEL_CHECK_FACT_KEYS[item.channel_checks_7d]
    if (channelCheckKey) facts.push({ key: channelCheckKey })
  }
  return facts
}
