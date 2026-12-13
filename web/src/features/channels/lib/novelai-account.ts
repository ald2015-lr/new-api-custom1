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
import type { ColumnFiltersState, SortingState } from '@tanstack/react-table'
import { toast } from 'sonner'

import type { StatusBadgeProps } from '@/components/status-badge'
import {
  formatNumber,
  formatTimestampRelative,
  formatTimestampToDate,
} from '@/lib/format'
import { translateServerText } from '@/lib/server-error-message'

import type {
  ChannelBalanceResponse,
  NovelAIAccountSummary,
  NovelAIKeyView,
  NovelAIV5State,
} from '../types'

// NovelAI's subscription tiers. Product names: shown as they are in every
// language.
const NOVELAI_TIER_NAMES: Record<number, string> = {
  0: 'Paper',
  1: 'Tablet',
  2: 'Scroll',
  3: 'Opus',
}

/** The name of a NovelAI subscription tier, undefined for an unknown one. */
export function novelAITierName(tier?: number | null): string | undefined {
  return tier == null ? undefined : NOVELAI_TIER_NAMES[tier]
}

// How urgently a key needs the owner, most urgent first.
const NOVELAI_STATE_RANKS: Record<NovelAIV5State, number> = {
  inactive: 7,
  used_up: 6,
  low: 5,
  read_failed: 4,
  unknown: 3,
  unread: 2,
  available: 1,
  none: 0,
}

/** The badge colour of a key's V5 state. */
export function novelAIStateVariant(
  state: NovelAIV5State
): StatusBadgeProps['variant'] {
  switch (state) {
    case 'available':
      return 'success'
    case 'low':
    case 'read_failed':
      return 'warning'
    case 'used_up':
    case 'inactive':
      return 'danger'
    default:
      return 'neutral'
  }
}

// How urgently a key needs the owner: a key whose latest read failed ranks
// at least with the keys never read because the read failed, although it
// shows an older reading.
function novelAIKeyRank(key: Pick<NovelAIKeyView, 'state' | 'error'>): number {
  const rank = NOVELAI_STATE_RANKS[key.state]
  return key.error ? Math.max(rank, NOVELAI_STATE_RANKS.read_failed) : rank
}

/** The keys, most urgent first and then by number; the list is not changed. */
export function sortNovelAIKeys(keys: NovelAIKeyView[]): NovelAIKeyView[] {
  return [...keys].sort(
    (a, b) => novelAIKeyRank(b) - novelAIKeyRank(a) || a.index - b.index
  )
}

/**
 * Whether a key needs the owner: its V5 allowance used up or low, its
 * subscription inactive, or its latest read failed, whether or not it keeps
 * an older reading, as the banner and the channel list count it.
 */
export function novelAINeedsAttention(
  key: Pick<NovelAIKeyView, 'state' | 'error'>
): boolean {
  return (
    key.state === 'used_up' ||
    key.state === 'low' ||
    key.state === 'inactive' ||
    key.state === 'read_failed' ||
    Boolean(key.error)
  )
}

/**
 * How long NovelAI says the bar takes to refill (timeUntilNextPercent), in
 * hours and minutes of the locale, which must already be an Intl locale.
 */
export function formatRefillPeriod(seconds: number, locale?: string): string {
  const totalMinutes = Math.max(1, Math.round(seconds / 60))
  const hours = Math.floor(totalMinutes / 60)
  const minutes = totalMinutes % 60
  const format = (value: number, unit: 'hour' | 'minute') =>
    new Intl.NumberFormat(locale, {
      style: 'unit',
      unit,
      unitDisplay: 'short',
    }).format(value)
  if (hours === 0) return format(minutes, 'minute')
  if (minutes === 0) return format(hours, 'hour')
  return `${format(hours, 'hour')} ${format(minutes, 'minute')}`
}

// The source of a reading as the console names it.
const NOVELAI_SOURCE_LABELS: Record<string, string> = {
  relay: 'Read by a request',
  refusal: 'Read by a request',
  balance: 'Read by a balance update',
  test: 'Read by a channel test',
}

type Translate = (key: string, options?: Record<string, unknown>) => string

/**
 * Why a key's last read failed, in the interface language when the server
 * named the failure as a message of the locale files, else as stored.
 */
export function novelAIReadError(
  key: NovelAIKeyView,
  t: Translate
): string | undefined {
  if (!key.error) return undefined
  if (key.error_key) return t(key.error_key, { ...key.error_params })
  return translateServerText(t, key.error)
}

/**
 * What a key's reading tells, one line each, for its tooltip and the
 * details: the V5 allowance (V5 images only; V4.5 and older at the basic
 * size never use it), whether V5 images are free now and when they are
 * expected back, the Anlas, the subscription and when it was read. masked
 * hides the figures; locale must already be an Intl locale; anlasLowBelow,
 * when known, is what one V5 image at the basic size costs in Anlas.
 */
export function describeNovelAIKey(
  key: NovelAIKeyView,
  t: Translate,
  options: {
    locale?: string
    masked?: boolean
    now: number
    anlasLowBelow?: number
  }
): string[] {
  const figure = (value: number) =>
    options.masked ? '••••' : formatNumber(value, options.locale)
  const lines: string[] = []
  const usage = key.usage
  const shareShown =
    usage != null &&
    !key.contradiction &&
    (key.state === 'available' ||
      key.state === 'low' ||
      key.state === 'used_up')
  const share = shareShown && {
    percent: figure(usage.percent),
    purchased: figure(usage.purchased_percent),
  }
  // An estimated key is low because its refill time passed; its figures
  // are from before the refill and nothing has read it since.
  if (share && key.estimated) {
    lines.push(
      t(
        'As last read: subscription {{percent}}% + purchased {{purchased}}%',
        share
      )
    )
  } else if (share) {
    lines.push(t('Subscription {{percent}}% + purchased {{purchased}}%', share))
  }
  if (key.estimated) {
    lines.push(
      t('V5 images should no longer spend Anlas; update the balance to confirm')
    )
  } else if (key.state === 'available' || key.state === 'low') {
    lines.push(t('V5 images do not spend Anlas now'))
    if (usage && usage.percent <= 0 && usage.purchased_percent > 0) {
      lines.push(
        t('Subscription share used up; V5 images now use the purchased share')
      )
    }
  }
  if (key.state === 'used_up') {
    lines.push(t('V5 images spend Anlas now'))
    lines.push(
      key.recover_at
        ? t('Expected back at {{time}}', {
            time: formatTimestampToDate(key.recover_at),
          })
        : t('Refill time unknown')
    )
  }
  if (key.estimated) lines.push(t('Estimated from the refill rate'))
  if (key.state === 'unknown') {
    lines.push(t('V5 allowance unknown; V5 images are priced by their Anlas'))
  }
  if (key.state === 'none') {
    lines.push(t('Not an Opus subscription: V5 images always spend Anlas'))
  }
  if (key.state === 'inactive') {
    lines.push(t('The subscription is not active: every image spends Anlas'))
  }
  if (key.contradiction) {
    lines.push(
      t(
        'NovelAI asked Anlas for a V5 image the reading showed within the allowance'
      )
    )
  }
  if (
    usage?.seconds_per_percent &&
    (key.state === 'used_up' || key.state === 'low')
  ) {
    lines.push(
      t('Next +1% within about {{duration}}', {
        duration: formatRefillPeriod(usage.seconds_per_percent, options.locale),
      })
    )
  }
  if (key.anlas_fixed != null && key.anlas_purchased != null) {
    lines.push(
      t('Subscription {{fixed}} · purchased {{purchased}}', {
        fixed: figure(key.anlas_fixed),
        purchased: figure(key.anlas_purchased),
      })
    )
  }
  // The key's own Anlas are what is left; the price, when known, is named
  // as the price.
  if (key.anlas_low && key.anlas != null && options.anlasLowBelow != null) {
    lines.push(
      t(
        'Only {{anlas}} Anlas left; a V5 image at the basic size paid with Anlas costs {{price}} Anlas',
        {
          anlas: figure(key.anlas),
          price: formatNumber(options.anlasLowBelow, options.locale),
        }
      )
    )
  } else if (key.anlas_low && key.anlas != null) {
    lines.push(
      t(
        'Only {{anlas}} Anlas left, not enough for one V5 image paid with Anlas',
        {
          anlas: figure(key.anlas),
        }
      )
    )
  }
  if (key.expires_at) {
    const date = options.masked ? '••••' : formatTimestampToDate(key.expires_at)
    lines.push(
      key.expires_at < options.now
        ? t('Ended {{date}}', { date })
        : t('Until {{date}}', { date })
    )
  }
  if (key.grace_period) lines.push(t('NovelAI reports a grace period'))
  if (key.read_at) {
    const read = t('Read {{when}}', {
      when: formatTimestampRelative(key.read_at, 'seconds', options.locale),
    })
    const source = key.source ? NOVELAI_SOURCE_LABELS[key.source] : undefined
    lines.push(source ? `${read} · ${t(source)}` : read)
  }
  const error = novelAIReadError(key, t)
  if (error) lines.push(t('Last read failed: {{error}}', { error }))
  return lines
}

/**
 * What a multi-key channel's enabled keys tell, one line each, for the
 * tooltip of its badges: how many are inactive, used up (and when the
 * soonest is expected back), low or free now, could not be read, have no
 * known V5 allowance, are below Opus, are low on Anlas or were never read.
 */
export function describeNovelAIChannelKeys(
  summary: NovelAIAccountSummary,
  t: Translate
): string[] {
  const total = summary.keys_enabled
  const lines: string[] = []
  if (summary.keys_inactive > 0) {
    lines.push(
      t(
        'Subscription inactive on {{count}} of {{total}} keys: every image through them spends Anlas',
        { count: summary.keys_inactive, total }
      )
    )
  }
  if (summary.keys_used_up > 0) {
    lines.push(
      t(
        'V5 used up on {{count}} of {{total}} keys: V5 images through them spend Anlas now',
        { count: summary.keys_used_up, total }
      )
    )
    lines.push(
      summary.recover_at
        ? t('Expected back at {{time}}', {
            time: formatTimestampToDate(summary.recover_at),
          })
        : t('Refill time unknown')
    )
  }
  if (summary.keys_low > 0) {
    lines.push(
      t(
        'V5 low on {{count}} of {{total}} keys; V5 images through them do not spend Anlas yet',
        { count: summary.keys_low, total }
      )
    )
  }
  if (summary.keys_available > 0) {
    lines.push(
      t(
        'V5 images through {{count}} of {{total}} keys do not spend Anlas now',
        {
          count: summary.keys_available,
          total,
        }
      )
    )
  }
  if (summary.keys_read_failed > 0) {
    lines.push(
      t(
        'Last read failed on {{count}} of {{total}} keys; the details show why',
        {
          count: summary.keys_read_failed,
          total,
        }
      )
    )
  }
  if (summary.keys_unknown > 0) {
    lines.push(t('V5 allowance unknown; V5 images are priced by their Anlas'))
  }
  if (summary.keys_none > 0) {
    lines.push(t('Not an Opus subscription: V5 images always spend Anlas'))
  }
  if (summary.keys_anlas_low > 0) {
    lines.push(
      t(
        'Anlas low on {{count}} of {{total}} keys: not enough for one V5 image paid with Anlas',
        { count: summary.keys_anlas_low, total }
      )
    )
  }
  if (summary.keys_unread > 0) {
    lines.push(
      t('Not read yet: {{count}} keys', { count: summary.keys_unread })
    )
  }
  return lines
}

/**
 * Tells what a balance update of a NovelAI channel did not read: keys it had
 * no time to start, which another update reads, and keys whose read failed,
 * whose reason the details show.
 */
export function toastNovelAIReadGaps(
  response: ChannelBalanceResponse,
  t: Translate
): void {
  const total = response.keys_total
  if (total == null) return
  if (response.keys_skipped) {
    toast.info(
      t('Read {{read}} of {{total}} keys; update again to read the rest', {
        read: response.keys_read ?? 0,
        total,
      })
    )
  }
  if (response.keys_failed) {
    toast.warning(
      t(
        'Could not read {{failed}} of {{total}} keys; the NovelAI account details show why',
        {
          failed: response.keys_failed,
          total,
        }
      )
    )
  }
}

/** The channel list's filter of NovelAI channels needing attention. */
export const NOVELAI_V5_FILTER_COLUMN = 'novelai_v5'

// The urgency order of the channels the V5 filter lists, which the server
// applies when the list names no sort_by.
const NOVELAI_URGENCY_SORTING: SortingState = [
  { id: NOVELAI_V5_FILTER_COLUMN, desc: true },
]

/**
 * The order the channel list shows: by urgency while the V5 filter is on
 * and no other sort was picked under it, else the sort picked.
 */
export function channelListSorting(
  sorting: SortingState,
  v5Filtered: boolean,
  sortChosen: boolean
): SortingState {
  return v5Filtered && !sortChosen ? NOVELAI_URGENCY_SORTING : sorting
}

/**
 * The column filters with the V5 filter set to value (cleared when empty),
 * every other filter as it was.
 */
export function withNovelAIV5Filter(
  filters: ColumnFiltersState,
  value: string[]
): ColumnFiltersState {
  const others = filters.filter(
    (filter) => filter.id !== NOVELAI_V5_FILTER_COLUMN
  )
  return value.length > 0
    ? [...others, { id: NOVELAI_V5_FILTER_COLUMN, value }]
    : others
}
