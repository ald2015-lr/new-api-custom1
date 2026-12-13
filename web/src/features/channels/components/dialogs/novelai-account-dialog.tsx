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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Loader2, RefreshCw } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { StaticDataTable } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { useMediaQuery } from '@/hooks'
import { toIntlLocale } from '@/i18n/languages'
import { hasPermission } from '@/lib/admin-permissions'
import { formatNumber, formatTimestampRelative } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { getNovelAIAccount, updateChannelBalance } from '../../api'
import { channelsQueryKeys } from '../../lib'
import {
  describeNovelAIKey,
  novelAINeedsAttention,
  novelAIStateVariant,
  novelAITierName,
  sortNovelAIKeys,
  toastNovelAIReadGaps,
} from '../../lib/novelai-account'
import type { Channel, NovelAIAccountDetail, NovelAIKeyView } from '../../types'
import { useChannels } from '../channels-provider'

// Past this many keys the list can be narrowed to the keys needing
// attention.
const NOVELAI_KEYS_FILTER_FROM = 8
const SENSITIVE_MASK = '••••'

type NovelAIAccountDialogProps = {
  channel: Channel
  open: boolean
  onOpenChange: (open: boolean) => void
}

/**
 * Every key of a NovelAI channel as last read: the subscription, the V5
 * allowance as "subscription X% + purchased Y%", whether V5 images are free
 * now and when they are expected back, the Anlas and when each key was read.
 * Keys show by number only.
 */
export function NovelAIAccountDialog(props: NovelAIAccountDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const { sensitiveVisible } = useChannels()
  const user = useAuthStore((state) => state.auth.user)
  const isMobile = useMediaQuery('(max-width: 640px)')
  const filterId = useId()
  const [attentionOnly, setAttentionOnly] = useState(false)
  const [updating, setUpdating] = useState(false)
  const [justUpdated, setJustUpdated] = useState<number>()
  const channelId = props.channel.id
  const query = useQuery({
    queryKey: channelsQueryKeys.novelaiAccount(channelId),
    queryFn: ({ signal }) => getNovelAIAccount(channelId, signal),
    enabled: props.open,
    refetchOnWindowFocus: false,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  // An answer of another shape is a channel without readings.
  const detail: NovelAIAccountDetail | undefined = Array.isArray(
    query.data?.keys
  )
    ? query.data
    : undefined
  const keys = useMemo(() => sortNovelAIKeys(detail?.keys ?? []), [detail])
  // The filter applies only while its switch shows.
  const attentionFilter =
    attentionOnly && keys.length > NOVELAI_KEYS_FILTER_FROM
  const shownKeys = attentionFilter
    ? keys.filter((key) => key.enabled && novelAINeedsAttention(key))
    : keys
  // The Anlas of the enabled keys as last read, which the channel's balance
  // sums too; without them, what this dialog's update returned, or else the
  // row's balance.
  const anlas = detail?.anlas ?? justUpdated ?? props.channel.balance
  const multiKey = props.channel.channel_info?.is_multi_key === true
  const canOperate = hasPermission(user, 'channel', 'operate')
  const canSeeBilling = hasPermission(user, 'billing', 'read')
  const now = Date.now() / 1000
  const figure = (value: number) =>
    sensitiveVisible ? formatNumber(value, locale) : SENSITIVE_MASK

  const handleUpdate = async () => {
    setUpdating(true)
    try {
      const response = await updateChannelBalance(channelId)
      if (!response.success || response.balance === undefined) {
        handleServerError(response, t('Failed to update balance'))
        return
      }
      setJustUpdated(response.balance)
      toast.success(
        t('Balance updated: {{balance}}', {
          balance: t('{{anlas}} Anlas', {
            anlas: formatNumber(response.balance, locale),
          }),
        })
      )
      toastNovelAIReadGaps(response, t)
      void queryClient.invalidateQueries({
        queryKey: channelsQueryKeys.novelaiAccount(channelId),
      })
      void queryClient.invalidateQueries({
        queryKey: channelsQueryKeys.lists(),
      })
    } catch (error: unknown) {
      handleServerError(error, t('Failed to update balance'))
    } finally {
      setUpdating(false)
    }
  }

  const keyTitle = (key: NovelAIKeyView) => (
    <span className='flex flex-wrap items-center gap-1'>
      <span className='font-medium'>
        {t('Key #{{index}}', { index: key.index + 1 })}
      </span>
      {!key.enabled && (
        <StatusBadge label={t('Disabled')} variant='neutral' copyable={false} />
      )}
    </span>
  )
  const subscriptionOf = (key: NovelAIKeyView) => {
    if (key.state === 'unread' || key.state === 'read_failed') return '-'
    const tier =
      novelAITierName(key.tier) ??
      (key.tier != null ? t('Tier {{tier}}', { tier: key.tier }) : '-')
    return (
      <span className='flex flex-wrap items-center gap-1'>
        <span>{tier}</span>
        {key.state === 'inactive' && (
          <StatusBadge
            label={t('Subscription inactive')}
            variant='danger'
            copyable={false}
          />
        )}
      </span>
    )
  }
  const allowanceOf = (key: NovelAIKeyView) => {
    if (key.state === 'unread') {
      return <span className='text-muted-foreground'>{t('Not read yet')}</span>
    }
    if (key.state === 'read_failed') {
      return (
        <StatusBadge
          label={t('Read failed')}
          variant={novelAIStateVariant(key.state)}
          copyable={false}
        />
      )
    }
    const shareShown =
      key.usage != null &&
      !key.contradiction &&
      (key.state === 'available' ||
        key.state === 'low' ||
        key.state === 'used_up')
    let stateLabel: string | undefined
    if (key.state === 'used_up') stateLabel = t('V5 used up')
    if (key.state === 'low') {
      stateLabel = key.estimated ? t('V5 low (estimated)') : t('V5 low')
    }
    const share = key.usage && {
      percent: figure(key.usage.percent),
      purchased: figure(key.usage.purchased_percent),
    }
    return (
      <span className='flex flex-col items-start gap-1'>
        {shareShown && share && !key.estimated && (
          <span>
            {t('Subscription {{percent}}% + purchased {{purchased}}%', share)}
          </span>
        )}
        {shareShown && share && key.estimated && (
          <span className='text-muted-foreground'>
            {t(
              'As last read: subscription {{percent}}% + purchased {{purchased}}%',
              share
            )}
          </span>
        )}
        {stateLabel && (
          <StatusBadge
            label={stateLabel}
            variant={novelAIStateVariant(key.state)}
            copyable={false}
          />
        )}
        {/* A failed read shows whether or not an older reading is kept. */}
        {key.error && (
          <StatusBadge
            label={t('Read failed')}
            variant={novelAIStateVariant('read_failed')}
            copyable={false}
          />
        )}
        {key.recover_at && key.state === 'used_up' ? (
          <span className='text-muted-foreground text-xs'>
            {t('Expected back {{when}}', {
              when: formatTimestampRelative(key.recover_at, 'seconds', locale),
            })}
          </span>
        ) : null}
      </span>
    )
  }
  const anlasOf = (key: NovelAIKeyView) => {
    if (key.anlas == null) return '-'
    return (
      <span className='flex flex-col items-start gap-0.5'>
        <span>{t('{{anlas}} Anlas', { anlas: figure(key.anlas) })}</span>
        {key.anlas_low && (
          <StatusBadge
            label={t('Anlas low')}
            variant='warning'
            copyable={false}
          />
        )}
      </span>
    )
  }
  const readOf = (key: NovelAIKeyView) => {
    const stale =
      key.read_at != null &&
      detail != null &&
      now - key.read_at > detail.thresholds.stale_hours * 3600
    return (
      <span className='flex flex-col items-start gap-0.5 text-xs'>
        <span className={stale ? 'text-muted-foreground' : undefined}>
          {key.read_at
            ? formatTimestampRelative(key.read_at, 'seconds', locale)
            : '-'}
        </span>
        {key.stale && detail && (
          <span className='text-warning'>
            {t(
              'Last read over {{hours}} hours ago; update the balance to read it again',
              { hours: detail.thresholds.stale_hours }
            )}
          </span>
        )}
      </span>
    )
  }
  const notesOf = (key: NovelAIKeyView) => (
    <ul className='text-muted-foreground space-y-0.5 text-xs'>
      {describeNovelAIKey(key, t, {
        locale,
        masked: !sensitiveVisible,
        now,
        anlasLowBelow: detail?.thresholds.anlas_low_below,
      }).map((line) => (
        <li key={line} className='wrap-anywhere'>
          {line}
        </li>
      ))}
    </ul>
  )

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('NovelAI account')}
      description={sensitiveVisible ? props.channel.name : SENSITIVE_MASK}
      contentClassName='sm:max-w-5xl'
      bodyClassName='space-y-4'
      footer={
        <Button variant='outline' onClick={() => props.onOpenChange(false)}>
          {t('Close')}
        </Button>
      }
    >
      <div className='flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between'>
        <div className='space-y-1'>
          <p className='text-2xl font-bold'>
            {t('{{anlas}} Anlas', { anlas: figure(anlas) })}
          </p>
          {multiKey && detail && (
            <p className='text-muted-foreground text-sm'>
              {t('Sum of {{count}} keys', { count: detail.anlas_keys })}
            </p>
          )}
          {detail?.recover_at ? (
            <p className='text-muted-foreground text-sm'>
              {t('Soonest refill {{when}}', {
                when: formatTimestampRelative(
                  detail.recover_at,
                  'seconds',
                  locale
                ),
              })}
            </p>
          ) : null}
        </div>
        {canOperate && (
          <Button onClick={handleUpdate} disabled={updating}>
            {updating ? (
              <Loader2 className='mr-2 h-4 w-4 animate-spin' aria-hidden />
            ) : (
              <RefreshCw className='mr-2 h-4 w-4' aria-hidden />
            )}
            {updating ? t('Querying...') : t('Update Balance')}
          </Button>
        )}
      </div>
      <div className='text-muted-foreground space-y-1 text-sm'>
        <p>
          {t(
            'The V5 allowance covers V5 images within the basic size (up to 1 MP and 28 steps, one image per call) on an active Opus subscription. V4.5 and older models at the basic size do not use it. Once it is used up, V5 images spend Anlas.'
          )}
        </p>
        {detail && (
          <p>
            {t(
              'Used up: under {{margin}}% left, or NovelAI marks it negative. Low: under {{low}}% left.',
              {
                margin: detail.thresholds.free_margin_percent,
                low: detail.thresholds.low_percent,
              }
            )}
          </p>
        )}
      </div>
      {canSeeBilling && (
        <Alert role='note'>
          <AlertDescription className='space-y-1'>
            <p>
              {multiKey
                ? t(
                    "To buy more, sign in to the NovelAI account of each key on NovelAI's website and open its subscription settings."
                  )
                : t(
                    "To buy more, sign in to this key's NovelAI account on NovelAI's website and open its subscription settings."
                  )}
            </p>
            <p>
              {t('After buying, update the balance to read the account again.')}
            </p>
          </AlertDescription>
        </Alert>
      )}
      {keys.length > NOVELAI_KEYS_FILTER_FROM && (
        <div className='flex items-center gap-2'>
          <Switch
            id={filterId}
            checked={attentionOnly}
            onCheckedChange={setAttentionOnly}
          />
          <Label htmlFor={filterId}>{t('Only keys that need attention')}</Label>
        </div>
      )}
      {query.isPending && props.open && <LoadingState />}
      {query.isError && (
        <ErrorState
          title={t('Failed to load NovelAI account')}
          description={getServerErrorMessage(query.error)}
          onRetry={() => void query.refetch()}
        />
      )}
      {query.isSuccess && keys.length === 0 && (
        <p className='text-muted-foreground py-6 text-center text-sm'>
          {t('Not read yet')}
        </p>
      )}
      {keys.length > 0 && isMobile && (
        <ul className='space-y-3'>
          {shownKeys.map((key) => (
            <li key={key.index} className='space-y-2 rounded-lg border p-3'>
              {keyTitle(key)}
              <dl className='grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-sm'>
                <dt className='text-muted-foreground'>{t('Subscription')}</dt>
                <dd>{subscriptionOf(key)}</dd>
                <dt className='text-muted-foreground'>{t('V5 allowance')}</dt>
                <dd>{allowanceOf(key)}</dd>
                <dt className='text-muted-foreground'>Anlas</dt>
                <dd>{anlasOf(key)}</dd>
                <dt className='text-muted-foreground'>{t('Last read')}</dt>
                <dd>{readOf(key)}</dd>
              </dl>
              {notesOf(key)}
            </li>
          ))}
        </ul>
      )}
      {keys.length > 0 && !isMobile && (
        <StaticDataTable
          data={shownKeys}
          getRowKey={(key) => key.index}
          columns={[
            { id: 'key', header: t('Key'), cell: keyTitle },
            {
              id: 'subscription',
              header: t('Subscription'),
              cell: subscriptionOf,
            },
            // Table cells keep text on one line; these columns wrap
            // inside the dialog instead of running past its edge.
            {
              id: 'allowance',
              header: t('V5 allowance'),
              cell: allowanceOf,
              cellClassName: 'min-w-40 whitespace-normal',
            },
            { id: 'anlas', header: 'Anlas', cell: anlasOf },
            {
              id: 'read',
              header: t('Last read'),
              cell: readOf,
              cellClassName: 'min-w-28 whitespace-normal',
            },
            {
              id: 'notes',
              header: '',
              cell: notesOf,
              cellClassName: 'max-w-xs min-w-48 whitespace-normal',
            },
          ]}
        />
      )}
    </Dialog>
  )
}
