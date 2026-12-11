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
import type { StatusVariant } from '@/components/status-badge'

import type {
  ChannelChecks7d,
  PublicModelReason,
  PublicModelState,
} from './types'

export const MODEL_STATUS_QUERY_KEY = ['fingerprint', 'public-models'] as const

/** The server rebuilds the summaries at most once a minute. */
export const MODEL_STATUS_REFRESH_MS = 60_000

/** A status label: its i18n key and the StatusBadge variant. */
export type ModelStatusLabel = { labelKey: string; variant: StatusVariant }

/** Labels of the verified states whose wording does not depend on the reason. */
export const MODEL_STATE_LABELS: Partial<
  Record<PublicModelState, ModelStatusLabel>
> = {
  consistent: { labelKey: 'Matches the official model', variant: 'success' },
  inconsistent: {
    labelKey: 'A confirmed audit found it does not match the official model',
    variant: 'danger',
  },
  pending_review: { labelKey: 'Under review', variant: 'warning' },
  not_audited: { labelKey: 'Not audited yet', variant: 'neutral' },
}

/** Label of `insufficient` with a reason that has no wording of its own. */
export const INSUFFICIENT_LABEL: ModelStatusLabel = {
  labelKey: 'Insufficient evidence',
  variant: 'neutral',
}

/** Labels of `insufficient` by reason. */
export const INSUFFICIENT_REASON_LABEL_KEYS: Partial<
  Record<PublicModelReason, string>
> = {
  baseline_stale: 'Insufficient evidence: baseline awaiting update',
  too_few_passes: 'Insufficient evidence: not enough passing audits recently',
  review_unconfirmed:
    'Insufficient evidence: an anomaly awaits a confirmation audit',
}

/** Label of a relay name: never a match or mismatch label. */
export const RELAY_LABEL: ModelStatusLabel = {
  labelKey: 'Relay line',
  variant: 'info',
}

/** i18n keys of the fact lines in the Details column. */
export const MODEL_STATUS_FACT_KEYS = {
  relayExplanation:
    'This line goes through a relay that adds its own instructions, so this page does not show whether it matches the official model.',
  recentAudits: 'Recent audits passed: {{passes}}/{{audits}}',
  referenceOfficial: "Reference: the vendor's official API",
  referenceOpenRouter:
    "Reference: the vendor's own service, reached through OpenRouter",
  indistinguishable: 'Our checks cannot tell it apart from: {{models}}',
  incidentClosing: 'Recent audits pass again; the case is still being closed.',
  liveAlerts: 'Live traffic alerts in the last 7 days: {{alerts}}',
} as const

/** i18n key of the channel spot check line, by `channel_checks_7d`. */
export const CHANNEL_CHECK_FACT_KEYS: Record<ChannelChecks7d, string> = {
  none: 'No channel spot check finished in the last 7 days',
  no_difference:
    'Channel spot checks in the last 7 days found no differing channel',
  difference_found:
    'Channel spot checks in the last 7 days found at least one differing channel',
  inconclusive: 'Channel spot checks in the last 7 days were inconclusive',
}

/** Family names of a quick-check finding; another family shows as is. */
export const QUICK_CHECK_FAMILY_LABEL_KEYS: Record<string, string> = {
  google: 'Google Gemini',
  anthropic: 'Anthropic Claude',
  openai: 'OpenAI GPT',
  deepseek: 'DeepSeek',
  glm: 'Zhipu GLM',
  qwen: 'Qwen',
}

/** i18n keys of the quick-check line under a name, by finding kind. */
export const QUICK_CHECK_LINE_KEYS = {
  other_family:
    '{{day}} automatic quick check: answers looked like a {{family}} model (for reference only)',
  named_other:
    '{{day}} automatic quick check: the upstream reported model {{model}} (for reference only)',
} as const
