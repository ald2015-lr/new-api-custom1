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
import { Clock, Info } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { LazyDialog } from '@/components/lazy-dialog'
import { StatusBadge, type StatusBadgeProps } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampRelative } from '@/lib/format'
import { lazyWithRetry } from '@/lib/lazy-with-retry'

import {
  describeNovelAIKey,
  novelAIStateVariant,
  novelAITierName,
} from '../lib/novelai-account'
import type { Channel, NovelAIAccountSummary, NovelAIKeyView } from '../types'
import { useChannels } from './channels-provider'

// The details are a chunk of their own, loaded when a row first opens them.
const NovelAIAccountDialog = lazyWithRetry(() =>
  import('./dialogs/novelai-account-dialog').then((module) => ({
    default: module.NovelAIAccountDialog,
  }))
)

const SENSITIVE_MASK = '••••'

// The badges wrap between words in a narrow column instead of cutting their
// text: a cut figure such as 101% would read as 10%.
function Badge(props: { label: string; variant: StatusBadgeProps['variant'] }) {
  return (
    <StatusBadge
      label={props.label}
      variant={props.variant}
      size='sm'
      copyable={false}
      showDot={false}
      className='h-auto min-h-5 cursor-help py-0.5'
    >
      <span className='leading-tight wrap-anywhere break-keep whitespace-normal'>
        {props.label}
      </span>
    </StatusBadge>
  )
}

type NovelAIAccountSummaryProps = {
  channel: Channel
}

/**
 * The V5 allowance, subscription and Anlas of a NovelAI channel's keys under
 * its balance in the channel list: one key's figures, or how many keys are
 * used up or low, and a button to every key's details.
 */
export function NovelAIAccountSummaryRow(props: NovelAIAccountSummaryProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { sensitiveVisible } = useChannels()
  const [open, setOpen] = useState(false)
  const summary = props.channel.novelai_account
  if (!summary) return null
  const now = Date.now() / 1000
  const figure = (value: number) =>
    sensitiveVisible ? formatNumber(value, locale) : SENSITIVE_MASK

  const badges: ReactNode[] = []
  const notes: ReactNode[] = []
  let explanation: string[] = []
  const key = summary.key
  if (key) {
    badges.push(...singleKeyBadges(key, t, figure))
    explanation = describeNovelAIKey(key, t, {
      locale,
      masked: !sensitiveVisible,
      now,
    })
  } else {
    badges.push(...multiKeyBadges(summary, t))
    if (summary.keys_none > 0) {
      explanation.push(
        t('Not an Opus subscription: V5 images always spend Anlas')
      )
    }
    if (summary.keys_unknown > 0) {
      explanation.push(
        t('V5 allowance unknown; V5 images are priced by their Anlas')
      )
    }
    if (summary.keys_read_failed > 0) {
      explanation.push(
        t(
          'Last read failed on {{count}} of {{total}} keys; the details show why',
          {
            count: summary.keys_read_failed,
            total: summary.keys_enabled,
          }
        )
      )
    }
    if (summary.keys_unread > 0) {
      explanation.push(
        t('Not read yet: {{count}} keys', { count: summary.keys_unread })
      )
    }
  }
  // A multi-key channel's soonest refill is of its used-up keys, whatever
  // its worst state.
  const usedUp = key ? key.state === 'used_up' : summary.keys_used_up > 0
  const recoverAt = key ? key.recover_at : summary.recover_at
  if (usedUp && recoverAt) {
    notes.push(
      <span key='recover' className='text-muted-foreground text-xs'>
        {t('Expected back {{when}}', {
          when: formatTimestampRelative(recoverAt, 'seconds', locale),
        })}
      </span>
    )
  }
  if (key ? key.anlas_low : summary.keys_anlas_low > 0) {
    badges.push(<Badge key='anlas' label={t('Anlas low')} variant='warning' />)
  }
  const staleReadAt = key
    ? key.stale && key.read_at
    : summary.keys_stale_attention > 0 && summary.stale_read_at
  if (staleReadAt) {
    notes.push(
      <span
        key='stale'
        className='text-muted-foreground inline-flex items-center gap-1 text-xs'
      >
        <Clock className='size-3' aria-hidden />
        {t('Read {{when}}', {
          when: formatTimestampRelative(staleReadAt, 'seconds', locale),
        })}
      </span>
    )
  }

  return (
    <div className='mt-1 -ml-1.5 flex flex-wrap items-center gap-1'>
      {badges.length > 0 && (
        <Tooltip>
          <TooltipTrigger
            render={
              <span className='inline-flex max-w-full min-w-0 flex-wrap gap-1' />
            }
          >
            {badges}
          </TooltipTrigger>
          {explanation.length > 0 && (
            <TooltipContent className='max-w-xs flex-col items-start'>
              {explanation.map((line) => (
                <p key={line}>{line}</p>
              ))}
            </TooltipContent>
          )}
        </Tooltip>
      )}
      {notes}
      <Button
        variant='ghost'
        size='icon'
        className='text-muted-foreground hover:text-foreground size-5'
        aria-label={t('NovelAI account details')}
        onClick={() => setOpen(true)}
      >
        <Info className='size-3.5' aria-hidden />
      </Button>
      <LazyDialog open={open} onLoadError={() => setOpen(false)}>
        <NovelAIAccountDialog
          channel={props.channel}
          open={open}
          onOpenChange={setOpen}
        />
      </LazyDialog>
    </div>
  )
}

type Translate = (key: string, options?: Record<string, unknown>) => string

// The badges of a single-key channel's key.
function singleKeyBadges(
  key: NovelAIKeyView,
  t: Translate,
  figure: (value: number) => string
): ReactNode[] {
  const badges: ReactNode[] = []
  const tier = novelAITierName(key.tier)
  if (tier) {
    badges.push(<Badge key='tier' label={tier} variant='neutral' />)
  } else if (key.tier != null) {
    badges.push(
      <Badge
        key='tier'
        label={t('Tier {{tier}}', { tier: key.tier })}
        variant='neutral'
      />
    )
  }
  if (key.state === 'inactive') {
    badges.push(
      <Badge key='state' label={t('Subscription inactive')} variant='danger' />
    )
  } else if (key.state === 'used_up') {
    badges.push(<Badge key='state' label={t('V5 used up')} variant='danger' />)
  } else if (key.state === 'low') {
    badges.push(
      <Badge
        key='state'
        label={key.estimated ? t('V5 low (estimated)') : t('V5 low')}
        variant='warning'
      />
    )
  } else if (key.state === 'unread') {
    badges.push(
      <Badge key='state' label={t('Not read yet')} variant='neutral' />
    )
  } else if (key.state === 'unknown') {
    badges.push(<Badge key='state' label={t('V5 unknown')} variant='neutral' />)
  }
  // A failed read shows whether or not an older reading is kept.
  if (key.error) {
    badges.push(
      <Badge key='read-failed' label={t('Read failed')} variant='warning' />
    )
  }
  // An estimated key's share is from before its refill: the tooltip and the
  // details show it as last read.
  const shareShown =
    key.usage != null &&
    !key.contradiction &&
    !key.estimated &&
    (key.state === 'available' ||
      key.state === 'low' ||
      key.state === 'used_up')
  if (shareShown && key.usage) {
    badges.push(
      <Badge
        key='share'
        label={t('V5: subscription {{percent}}% + purchased {{purchased}}%', {
          percent: figure(key.usage.percent),
          purchased: figure(key.usage.purchased_percent),
        })}
        variant={novelAIStateVariant(key.state)}
      />
    )
  }
  return badges
}

// The badges of a multi-key channel: how many enabled keys are used up, low
// or inactive, or else how many have V5 allowance; and how many are below
// Opus, read without usage or not read.
function multiKeyBadges(
  summary: NovelAIAccountSummary,
  t: Translate
): ReactNode[] {
  const total = summary.keys_enabled
  const badges: ReactNode[] = []
  if (summary.keys_inactive > 0) {
    badges.push(
      <Badge
        key='inactive'
        label={t('Subscription inactive: {{count}}/{{total}} keys', {
          count: summary.keys_inactive,
          total,
        })}
        variant='danger'
      />
    )
  }
  if (summary.keys_used_up > 0) {
    badges.push(
      <Badge
        key='used-up'
        label={t('V5 used up: {{count}}/{{total}} keys', {
          count: summary.keys_used_up,
          total,
        })}
        variant='danger'
      />
    )
  }
  if (summary.keys_low > 0) {
    badges.push(
      <Badge
        key='low'
        label={t('V5 low: {{count}}/{{total}} keys', {
          count: summary.keys_low,
          total,
        })}
        variant='warning'
      />
    )
  }
  const available = summary.keys_available
  if (badges.length === 0 && available > 0) {
    badges.push(
      <Badge
        key='ok'
        label={
          available === total
            ? t('V5 OK: {{total}} keys', { total })
            : t('V5 OK: {{count}}/{{total}} keys', { count: available, total })
        }
        variant='success'
      />
    )
  }
  if (summary.keys_read_failed > 0) {
    badges.push(
      <Badge
        key='read-failed'
        label={t('Read failed: {{count}}/{{total}} keys', {
          count: summary.keys_read_failed,
          total,
        })}
        variant='warning'
      />
    )
  }
  if (summary.keys_unknown > 0) {
    badges.push(
      <Badge
        key='unknown'
        label={t('V5 unknown: {{count}}/{{total}} keys', {
          count: summary.keys_unknown,
          total,
        })}
        variant='neutral'
      />
    )
  }
  if (summary.keys_none > 0) {
    badges.push(
      <Badge
        key='none'
        label={t('Not Opus: {{count}}/{{total}} keys', {
          count: summary.keys_none,
          total,
        })}
        variant='neutral'
      />
    )
  }
  if (summary.keys_unread > 0) {
    badges.push(
      <Badge
        key='unread'
        label={t('Not read yet: {{count}} keys', {
          count: summary.keys_unread,
        })}
        variant='neutral'
      />
    )
  }
  return badges
}
