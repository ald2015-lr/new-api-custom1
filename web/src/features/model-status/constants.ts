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
  Check,
  CircleDashed,
  CircleHelp,
  Clock,
  History,
  Minus,
  Route,
  X,
  type LucideIcon,
} from 'lucide-react'

import type { StatusVariant } from '@/components/status-badge'

import type { ChannelChecks7d, StatusFilter, Vendor } from './types'

export const MODEL_STATUS_QUERY_KEY = ['fingerprint', 'public-models'] as const

/** The server rebuilds the list at most once a minute. */
export const MODEL_STATUS_REFRESH_MS = 60_000

/** Polling delays after 1, 2, 3 and 4+ failed refreshes in a row. */
export const MODEL_STATUS_ERROR_BACKOFF_MS = [
  60_000, 120_000, 240_000, 300_000,
] as const

/** Up to this many filtered cards render as a plain grid; more are windowed. */
export const PLAIN_GRID_MAX_ITEMS = 200
/** The status counters show from this many names. */
export const COUNTERS_MIN_ITEMS = 8
/** The search box shows above this many names. */
export const SEARCH_HIDDEN_MAX_ITEMS = 12
/** Up to this many names the verify section sits open at the bottom. */
export const VERIFY_AT_BOTTOM_MAX_ITEMS = 24
/** Content narrower than this gets the compact phone layout. */
export const COMPACT_MAX_WIDTH = 640
/** Content at least this wide gets three card columns. */
export const THREE_COLUMNS_MIN_WIDTH = 1280
/** Estimated height of one card row before it is measured. */
export const CARD_ROW_ESTIMATE_PX = 170
/** A second Ctrl/Cmd+F within this time is left to the browser. */
export const FIND_REDIRECT_WINDOW_MS = 2_000

/** How a status badge looks: i18n key, variant, icon and tint. */
export type StatusBadgeLook = {
  labelKey: string
  variant: StatusVariant
  icon: LucideIcon | null
  /** Tint and a text colour that passes 4.5:1 on it. */
  tone: string
}

const TONE_SUCCESS = 'bg-success/10 text-emerald-700 dark:text-emerald-300'
const TONE_WARNING = 'bg-warning/10 text-amber-800 dark:text-amber-300'
const TONE_DANGER = 'bg-destructive/10 text-red-700 dark:text-red-300'
const TONE_NEUTRAL = 'bg-muted text-muted-foreground'
const TONE_INFO = 'bg-info/10 text-sky-700 dark:text-sky-300'

/** Status badges by case. */
export const STATUS_BADGES = {
  consistentQuick: {
    labelKey: 'No mismatch found (quick check)',
    variant: 'success',
    icon: Check,
    tone: TONE_SUCCESS,
  },
  consistentDeep: {
    labelKey: 'Matches the official model (deep comparison)',
    variant: 'success',
    icon: Check,
    tone: TONE_SUCCESS,
  },
  pendingReview: {
    labelKey: 'Pending review',
    variant: 'warning',
    icon: Clock,
    tone: TONE_WARNING,
  },
  inconsistent: {
    labelKey: 'Does not match (confirmed)',
    variant: 'danger',
    icon: X,
    tone: TONE_DANGER,
  },
  quickStale: {
    labelKey: 'Result out of date',
    variant: 'neutral',
    icon: History,
    tone: TONE_NEUTRAL,
  },
  quickUnsupported: {
    labelKey: 'Not supported by quick check',
    variant: 'neutral',
    icon: Minus,
    tone: TONE_NEUTRAL,
  },
  quickAlias: {
    labelKey: 'Cannot be verified',
    variant: 'neutral',
    icon: CircleHelp,
    tone: TONE_NEUTRAL,
  },
  insufficient: {
    labelKey: 'Insufficient evidence',
    variant: 'neutral',
    icon: Minus,
    tone: TONE_NEUTRAL,
  },
  notAudited: {
    labelKey: 'Not tested yet',
    variant: 'neutral',
    icon: CircleDashed,
    tone: TONE_NEUTRAL,
  },
  relay: {
    labelKey: 'Relay line',
    variant: 'info',
    icon: Route,
    tone: TONE_INFO,
  },
} as const satisfies Record<string, StatusBadgeLook>

/**
 * The picked look of a status counter and a vendor chip: a primary border,
 * ring and tint, clearly apart from the shared toggle's faint grey. The
 * aria-pressed rules come after the toggle's focus-visible ring and border
 * in the stylesheet, with the same specificity, so a picked tile gets the
 * focus ring back with the more specific aria-pressed:focus-visible: rules;
 * without them a focused picked tile would look just like a picked one.
 */
export const PRESSED_TONE =
  'aria-pressed:border-primary aria-pressed:bg-primary/10 aria-pressed:text-foreground aria-pressed:ring-1 aria-pressed:ring-primary aria-pressed:focus-visible:border-ring aria-pressed:focus-visible:ring-[3px] aria-pressed:focus-visible:ring-ring/50'

/** The look of a state this page does not know (its raw code is shown). */
export const UNKNOWN_STATE_TONE = TONE_NEUTRAL

/** i18n keys of the one-sentence explanation on a card. */
export const SENTENCE_KEYS = {
  deepAllPassed: 'Every recent audit passed ({{n}} in total).',
  deepSomePassed:
    '{{passes}} of the last {{audits}} audits passed; none of the others found a confirmed problem.',
  deepPending:
    '{{day}}: an audit did not pass, and a review with a new set of questions is under way. No conclusion until it is done.',
  deepConfirmedReject:
    'A review confirmed that it does not match the official model, and the site is handling it. It recovers only after {{n}} audits in a row pass.',
  deepIncidentOpen:
    'Recent audits have passed in a row and the site is closing the case; until then it still shows as not matching.',
  deepAwaitingClear:
    'It was confirmed not to match before. It recovers only after {{n}} audits in a row pass.',
  deepBaselineStale:
    'The official reference is being updated, so there is no conclusion for now.',
  deepReviewUnconfirmed:
    'An anomaly is waiting for a confirmation audit, so there is no conclusion for now.',
  deepInsufficient:
    'Recent audits did not give enough valid evidence to tell yet.',
  quickFamily:
    'Quick checks confirm it belongs to the {{vendor}} family; they cannot tell the exact model.',
  quickReportedMany:
    'In {{n}} quick checks over the last {{days}} days, the upstream reported the claimed model.',
  quickReportedLatest:
    'In the latest quick check ({{date}}), the upstream reported the claimed model.',
  quickNothingMany:
    'Quick checks found nothing that contradicts its claim ({{n}} in the last {{days}} days).',
  quickNothingLatest:
    'The latest quick check ({{date}}) found nothing that contradicts its claim.',
  quickPending:
    '{{day}}: a quick check found signs of another model. It is checked again on another day; no conclusion until then.',
  quickConfirmed:
    'Quick checks on two different days found the same signs of another model. It recovers only after quick checks pass on two different days.',
  quickInconclusive:
    'The latest quick check did not reach a clear result, so there is no conclusion for now.',
  quickNoReading: 'The latest quick check got too little usable data to tell.',
  quickUnsupported: 'Quick checks cannot verify this model yet.',
  quickAlias:
    'This name does not say which model it is, so quick checks cannot verify it for you.',
  quickStale:
    'The last quick check was more than {{days}} days ago; waiting for a new check.',
  notAudited: 'No check result yet.',
  relay:
    'This line goes through a relay that adds its own instructions, so this page does not show whether it matches the official model.',
} as const

/** Vendors in the order the filter lists them. */
export const VENDOR_ORDER: readonly Vendor[] = [
  'claude',
  'gpt',
  'gemini',
  'deepseek',
  'qwen',
  'glm',
  'other',
]

/** i18n keys of the vendor labels. */
export const VENDOR_LABEL_KEYS: Record<Vendor, string> = {
  claude: 'Claude',
  gpt: 'GPT',
  gemini: 'Gemini',
  deepseek: 'DeepSeek',
  qwen: 'Qwen',
  glm: 'Zhipu GLM',
  other: 'Other',
}

/** The status filter tiles and options, in rank order. */
export const STATUS_FILTERS: readonly {
  value: StatusFilter
  labelKey: string
}[] = [
  { value: 'inconsistent', labelKey: 'Does not match' },
  { value: 'pending_review', labelKey: 'Pending review' },
  { value: 'consistent', labelKey: 'No mismatch found' },
  { value: 'no_result', labelKey: 'No result yet' },
  { value: 'relay', labelKey: 'Relay line' },
]

/** i18n keys of a state_change record's reason, by code. */
export const RECORD_REASON_LABEL_KEYS: Record<string, string> = {
  passes_in_window: 'Enough audits passed',
  too_few_passes: 'Too few audits passed',
  baseline_stale: 'Official reference being updated',
  review_pending: 'An audit failed; review under way',
  review_unconfirmed: 'An anomaly waits for a confirmation audit',
  confirmed_reject: 'A review confirmed the mismatch',
  incident_open: 'Passing again; case being closed',
  awaiting_clear_passes: 'Waiting for enough passing audits in a row',
}

/** i18n keys of a deep state in a record's "Change" line. */
export const RECORD_STATE_LABEL_KEYS: Record<string, string> = {
  consistent: STATUS_BADGES.consistentDeep.labelKey,
  inconsistent: STATUS_BADGES.inconsistent.labelKey,
  pending_review: STATUS_BADGES.pendingReview.labelKey,
  insufficient: STATUS_BADGES.insufficient.labelKey,
}

/** i18n keys of the fact lines in the Details dialog. */
export const MODEL_STATUS_FACT_KEYS = {
  recentAudits: 'Recent audits passed: {{passes}}/{{audits}}',
  referenceOfficial: "Reference: the vendor's official API",
  referenceOpenRouter:
    "Reference: the vendor's own service, reached through OpenRouter",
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
