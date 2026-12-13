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
import { AlertTriangle } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { hasPermission } from '@/lib/admin-permissions'
import { formatTimestampRelative } from '@/lib/format'
import { useAuthStore } from '@/stores/auth-store'

import { getNovelAIUsage } from '../api'
import { channelsQueryKeys } from '../lib'

type NovelAIUsageBannerProps = {
  /** Whether the list shows only these channels. */
  active: boolean
  onShow: () => void
  onShowAll: () => void
}

/**
 * Above the channel list: how many NovelAI channels (and keys) have their V5
 * allowance used up or low, their subscription inactive or their account
 * read failed, counting enabled channels and keys only, with a button that
 * lists just them.
 */
export function NovelAIUsageBanner(props: NovelAIUsageBannerProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const user = useAuthStore((state) => state.auth.user)
  const canRead = hasPermission(user, 'channel', 'read')
  const query = useQuery({
    queryKey: channelsQueryKeys.novelaiUsage(),
    queryFn: ({ signal }) => getNovelAIUsage(signal),
    enabled: canRead,
    refetchInterval: 120_000,
    refetchOnWindowFocus: true,
    meta: { errorToast: false },
  })
  const usage = query.data
  if (!canRead || !usage?.thresholds) return null
  const attention =
    usage.used_up_keys +
    usage.low_keys +
    usage.inactive_keys +
    usage.read_failed_keys
  if (attention === 0) return null

  const parts: string[] = []
  if (usage.used_up_keys > 0) {
    parts.push(
      t(
        'V5 allowance used up: {{keys}} key(s) on {{channels}} NovelAI channel(s)',
        {
          keys: usage.used_up_keys,
          channels: usage.used_up_channels,
        }
      )
    )
  }
  if (usage.low_keys > 0) {
    parts.push(
      t(
        'V5 allowance low (under {{percent}}%): {{keys}} key(s) on {{channels}} channel(s)',
        {
          percent: usage.thresholds.low_percent,
          keys: usage.low_keys,
          channels: usage.low_channels,
        }
      )
    )
  }
  if (usage.inactive_keys > 0) {
    parts.push(
      t('Subscription inactive: {{keys}} key(s) on {{channels}} channel(s)', {
        keys: usage.inactive_keys,
        channels: usage.inactive_channels,
      })
    )
  }
  if (usage.read_failed_keys > 0) {
    parts.push(
      t('Account read failed: {{keys}} key(s) on {{channels}} channel(s)', {
        keys: usage.read_failed_keys,
        channels: usage.read_failed_channels,
      })
    )
  }
  if (usage.recover_at) {
    parts.push(
      t('Soonest refill {{when}}', {
        when: formatTimestampRelative(usage.recover_at, 'seconds', locale),
      })
    )
  }
  if (usage.stale_attention_keys > 0) {
    parts.push(
      t(
        'Not read for over {{hours}} hours: {{count}} of these keys, which may have recovered',
        {
          hours: usage.thresholds.stale_hours,
          count: usage.stale_attention_keys,
        }
      )
    )
  }
  const severe = usage.used_up_keys + usage.inactive_keys > 0

  return (
    <Alert variant={severe ? 'destructive' : 'default'}>
      <AlertTriangle aria-hidden />
      <AlertDescription className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
        <div className='space-y-1'>
          <p>{parts.join(' · ')}</p>
          {hasPermission(user, 'billing', 'read') && (
            <p className='text-muted-foreground'>
              {t(
                "To buy more, sign in to the NovelAI account of each key on NovelAI's website and open its subscription settings."
              )}
            </p>
          )}
        </div>
        <Button
          variant='outline'
          size='sm'
          className='shrink-0 self-start sm:self-center'
          onClick={props.active ? props.onShowAll : props.onShow}
        >
          {props.active ? t('Show all channels') : t('Show these channels')}
        </Button>
      </AlertDescription>
    </Alert>
  )
}
