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
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Info } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { DetailRow } from '@/features/usage-logs/components/dialogs/log-detail-layout'
import { toIntlLocale } from '@/i18n/languages'
import {
  formatLogQuota,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'
import {
  createServerError,
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { cn } from '@/lib/utils'

import { getUserIps } from '../../api'
import {
  CALL_IP_DAYS,
  DEFAULT_CALL_IP_DAYS,
  isNewIp,
  spentShare,
} from '../../lib/call-ips'
import type {
  UserIp,
  UserIpsOrder,
  UserIpsReport,
  UserIpToken,
} from '../../types'
import {
  CallIpList,
  CallIpUsageRows,
  CallLogsLink,
  WRAP_BETWEEN_WORDS,
} from '../call-ip-list'
import { IpUsersDialog } from './ip-users-dialog'

/** So many keys of an address are listed before the rest is asked for. */
const KEYS_AT_ONCE = 3

interface UserIpsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: { id: number; username: string }
}

/** Where a user's API calls came from, to judge whether a key was stolen. */
export function UserIpsDialog(props: UserIpsDialogProps) {
  const { t } = useTranslation()
  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('API call addresses')}
      description={`${props.user.username} (ID: ${props.user.id})`}
      descriptionClassName='[overflow-wrap:anywhere]'
      contentClassName='sm:max-w-3xl'
      contentHeight='min(76dvh, 760px)'
      bodyClassName='space-y-4'
    >
      <UserIps key={props.user.id} user={props.user} />
    </Dialog>
  )
}

function UserIps(props: { user: UserIpsDialogProps['user'] }) {
  const { t } = useTranslation()
  const [days, setDays] = useState<number>(DEFAULT_CALL_IP_DAYS)
  // Who spent the most comes first: a thief who stopped a few days ago would
  // stand below all the addresses that a phone had since.
  const [order, setOrder] = useState<UserIpsOrder>('quota')
  const userId = props.user.id
  const query = useQuery({
    queryKey: ['user-ips', userId, days, order],
    queryFn: async ({ signal }) => {
      const { data } = requireServerSuccess(
        await getUserIps(userId, days, order, signal)
      )
      if (!data) throw createServerError(null)
      return data
    },
    placeholderData: keepPreviousData,
    // The dialog shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })

  let content
  if (query.data) {
    content = (
      <UserIpsContent
        report={query.data}
        user={props.user}
        order={order}
        onOrderChange={setOrder}
      />
    )
  } else if (query.isLoading) {
    content = <LoadingState />
  } else {
    content = (
      <ErrorState
        title={t('Failed to load')}
        description={getServerErrorMessage(
          query.error,
          t('Please try again later.')
        )}
        onRetry={() => void query.refetch()}
      />
    )
  }

  return (
    <>
      <Tabs
        value={String(days)}
        onValueChange={(value) => setDays(Number(value))}
      >
        <TabsList aria-label={t('Period')}>
          {CALL_IP_DAYS.map((value) => (
            <TabsTrigger key={value} value={String(value)} className='px-3'>
              {t('{{count}} days', { count: value })}
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>
      <div
        aria-busy={query.isPlaceholderData}
        className={cn(
          'space-y-4 transition-opacity',
          query.isPlaceholderData && 'opacity-40'
        )}
      >
        {content}
      </div>
    </>
  )
}

function UserIpsContent(props: {
  report: UserIpsReport
  user: UserIpsDialogProps['user']
  order: UserIpsOrder
  onOrderChange: (order: UserIpsOrder) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [now] = useState(() => Date.now() / 1000)
  // The address stays set while the dialog closes.
  const [selectedIp, setSelectedIp] = useState('')
  const [usersOpen, setUsersOpen] = useState(false)
  const report = props.report
  // Recording began within the period, or older records were deleted.
  const recordedSince =
    report.recorded_since > now - report.days * 24 * 3600
      ? t('The records begin on {{time}}. Earlier calls are not listed.', {
          time: formatTimestampToDate(report.recorded_since),
        })
      : undefined
  const settingsLink = (
    <Button
      variant='outline'
      size='sm'
      render={
        <Link
          to='/system-settings/operations/$section'
          params={{ section: 'logs' }}
        />
      }
    >
      {t('Open settings')}
    </Button>
  )

  if (report.ips.length === 0 && !report.others) {
    const noCalls = report.recorded_since
      ? t('No API call of this user was recorded in the last {{days}} days.', {
          days: report.days,
        })
      : t('The next API calls will be listed here.')
    return report.enabled ? (
      <EmptyState
        title={t('No calls recorded yet')}
        description={[noCalls, recordedSince].filter(Boolean).join(' ')}
      />
    ) : (
      <EmptyState
        title={t('IP recording is off')}
        description={t(
          'Turn it on in the log settings to see where API calls come from.'
        )}
        action={settingsLink}
      />
    )
  }

  const totals = [
    {
      label: t('IP addresses'),
      value: formatNumber(report.totals.ips, locale),
    },
    { label: t('Spent'), value: formatLogQuota(report.totals.quota) },
    {
      label: t('Requests'),
      value: formatNumber(report.totals.requests, locale),
    },
    { label: t('Failed'), value: formatNumber(report.totals.errors, locale) },
  ]

  return (
    <>
      {!report.enabled && (
        <Alert role='note'>
          <Info aria-hidden='true' />
          <AlertDescription className='flex flex-wrap items-center gap-2'>
            <span>{t('IP recording is off. New calls are not listed.')}</span>
            {settingsLink}
          </AlertDescription>
        </Alert>
      )}
      <dl className='grid grid-cols-2 gap-3 sm:grid-cols-4'>
        {totals.map((total) => (
          <div key={total.label} className='min-w-0'>
            <dt className='text-muted-foreground text-xs'>{total.label}</dt>
            <dd className='text-base font-semibold [overflow-wrap:anywhere] tabular-nums'>
              {total.value}
            </dd>
          </div>
        ))}
      </dl>
      <Alert role='note'>
        <Info aria-hidden='true' />
        <AlertDescription className='space-y-1 text-xs'>
          <p className='!mb-1'>
            {t(
              'Phones, VPNs and cloud servers change addresses, so many addresses alone do not prove a theft. Look for a new address that spends a lot with an API key the user does not recognise.'
            )}
          </p>
          <p className='!mb-1'>
            {t(
              'If you find one, ask the user to delete that API key and create a new one. While it still costs money, disable the user.'
            )}
          </p>
          <p>{t('Click an address to see who else used it.')}</p>
        </AlertDescription>
      </Alert>
      {recordedSince && (
        <p className='text-muted-foreground text-xs'>{recordedSince}</p>
      )}
      {report.ips.length > 1 && (
        <Tabs
          value={props.order}
          onValueChange={(value) => props.onOrderChange(value as UserIpsOrder)}
        >
          <TabsList aria-label={t('Order')}>
            <TabsTrigger value='quota' className='px-3'>
              {t('Highest spending')}
            </TabsTrigger>
            <TabsTrigger value='last_at' className='px-3'>
              {t('Latest use')}
            </TabsTrigger>
          </TabsList>
        </Tabs>
      )}
      <CallIpList
        label={t('IP addresses')}
        items={report.ips}
        getKey={(ip) => ip.ip}
        renderItem={(ip) => (
          <UserIpEntry
            ip={ip}
            isNew={isNewIp(ip, report, now)}
            share={
              ip.quota > 0 && (report.totals.ips > 1 || report.others)
                ? spentShare(ip.quota, report.totals.quota)
                : undefined
            }
            logsLink={
              // The rest was no call to a model, and has no logs.
              ip.requests > 0 && (
                <CallLogsLink
                  ip={ip.ip}
                  username={props.user.username}
                  usage={ip}
                  days={report.days}
                  now={now}
                />
              )
            }
            onSelect={() => {
              setSelectedIp(ip.ip)
              setUsersOpen(true)
            }}
          />
        )}
      />
      {report.truncated && (
        <p className='text-muted-foreground text-xs'>
          {props.order === 'quota'
            ? t(
                'Only the {{count}} addresses that spent the most are listed.',
                {
                  count: report.ips.length,
                }
              )
            : t('Only the {{count}} addresses used last are listed.', {
                count: report.ips.length,
              })}
        </p>
      )}
      {report.others && (
        <div className='min-w-0 space-y-2 rounded-lg border p-3'>
          <p className='text-sm font-medium'>{t('Other addresses')}</p>
          <p className='text-muted-foreground text-xs'>
            {t(
              'On some days the calls came from too many addresses to list them one by one. The rest is added up here.'
            )}
          </p>
          <CallIpUsageRows usage={report.others} />
        </div>
      )}
      <IpUsersDialog
        open={usersOpen}
        onOpenChange={setUsersOpen}
        ip={selectedIp}
        days={report.days}
        userId={props.user.id}
      />
    </>
  )
}

function UserIpEntry(props: {
  ip: UserIp
  isNew: boolean
  share?: string
  logsLink: ReactNode
  onSelect: () => void
}) {
  const { t } = useTranslation()
  const ip = props.ip

  return (
    <>
      <div className='flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1'>
        <span className='flex max-w-full min-w-0 items-center'>
          <Button
            type='button'
            variant='link'
            aria-haspopup='dialog'
            aria-label={t('Who used {{ip}}', { ip: ip.ip })}
            onClick={props.onSelect}
            className='text-foreground decoration-muted-foreground/60 h-auto min-h-7 min-w-0 shrink px-0 py-0 text-left font-mono text-sm break-all whitespace-normal underline'
          >
            {ip.ip}
          </Button>
          <CopyButton
            value={ip.ip}
            aria-label={`${t('Copy')}: ${ip.ip}`}
            className='size-7'
            iconClassName='size-3.5'
          />
        </span>
        {props.isNew && (
          <StatusBadge
            label={t('New in the last 3 days')}
            variant='warning'
            copyable={false}
            className='bg-warning/10'
          />
        )}
        {ip.other_users > 0 && (
          <StatusBadge
            label={t('Also used by other users: {{count}}', {
              count: ip.other_users,
            })}
            variant='info'
            copyable={false}
            className='bg-info/10'
          />
        )}
        {props.logsLink}
      </div>
      <CallIpUsageRows
        usage={ip}
        share={props.share}
        userAgent={ip.user_agent}
      />
      {ip.tokens.length > 0 && (
        <DetailRow
          label={t('API Keys')}
          value={<UserIpKeys tokens={ip.tokens} />}
        />
      )}
    </>
  )
}

/** The keys an address used; what each one spent when there are several. */
function UserIpKeys(props: { tokens: UserIpToken[] }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [expanded, setExpanded] = useState(false)
  const several = props.tokens.length > 1
  const shown = expanded ? props.tokens : props.tokens.slice(0, KEYS_AT_ONCE)

  return (
    <>
      <ul className={cn(WRAP_BETWEEN_WORDS, 'space-y-0.5')}>
        {shown.map((token) => {
          const name =
            token.id === 0 ? t('Playground') : token.name || `#${token.id}`
          return (
            <li key={token.id}>
              <span className='font-medium'>{name}</span>
              {token.deleted && (
                <span className='text-muted-foreground'>
                  {' '}
                  ({t('Deleted', { context: 'instance' })})
                </span>
              )}
              {several && (
                <span className='text-muted-foreground tabular-nums'>
                  {' · '}
                  {t('{{requests}} requests, {{spent}}', {
                    requests: formatNumber(token.requests, locale),
                    spent: formatLogQuota(token.quota),
                  })}
                </span>
              )}
            </li>
          )
        })}
      </ul>
      {props.tokens.length > KEYS_AT_ONCE && (
        <Button
          type='button'
          variant='link'
          aria-expanded={expanded}
          className='h-auto min-h-7 px-0 py-0 text-xs'
          onClick={() => setExpanded(!expanded)}
        >
          {expanded
            ? t('Collapse')
            : t('Show all {{count}} API keys', { count: props.tokens.length })}
        </Button>
      )}
    </>
  )
}
