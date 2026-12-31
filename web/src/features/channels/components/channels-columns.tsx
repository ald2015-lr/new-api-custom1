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
/* eslint-disable react-refresh/only-export-components */
import { useQueryClient } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  ListOrdered,
  Shuffle,
  SlidersHorizontal,
} from 'lucide-react'
import { useState, useMemo, useContext, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { BadgeListCell } from '@/components/data-table'
import { GroupBadge } from '@/components/group-badge'
import { LazyDialog } from '@/components/lazy-dialog'
import { ProviderBadge } from '@/components/provider-badge'
import { StatusBadge, type StatusBadgeProps } from '@/components/status-badge'
import { TableId } from '@/components/table-id'
import { TruncatedText } from '@/components/truncated-text'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { toIntlLocale } from '@/i18n/languages'
import { canSeeSiteTotals } from '@/lib/admin-permissions'
import {
  formatCurrencyFromUSD,
  formatQuotaWithCurrency,
  getCurrencyLabel,
} from '@/lib/currency'
import {
  formatCompactNumber,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { lazyWithRetry } from '@/lib/lazy-with-retry'
import {
  createServerError,
  translateServerText,
} from '@/lib/server-error-message'
import { cn, truncateText } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'

import { getCodexUsage, updateChannelBalance } from '../api'
import {
  CHANNEL_STATUS_CONFIG,
  CHANNEL_TYPE_NOVELAI,
  CHANNEL_TYPE_TASK_PLUGIN,
  CHANNEL_TYPE_VLLM,
  CHANNEL_TYPE_SGLANG,
} from '../constants'
import { useChannelQuotaLimit } from '../hooks/use-channel-quota-limits'
import {
  useChannelBalanceQueryable,
  useChannelModelFetchable,
} from '../hooks/use-task-plugin-option'
import {
  formatRelativeTime,
  formatResponseTime,
  getBalanceVariant,
  getChannelTypeIcon,
  getChannelTypeLabel,
  getResponseTimeConfig,
  isChannelEnabled,
  isMultiKeyChannel,
  parseModelsList,
  parseGroupsList,
  parseChannelSettings,
  channelsQueryKeys,
  handleUpdateChannelField,
  handleUpdateTagField,
  createChannelFieldUpdateScheduler,
  isTagAggregateRow,
  type TagRow,
} from '../lib'
import {
  formatChannelBalanceSummary,
  getChannelBalanceUsedPercent,
} from '../lib/channel-balance'
import { toastNovelAIReadGaps } from '../lib/novelai-account'
import { parseUpstreamUpdateMeta } from '../lib/upstream-update-utils'
import type { Channel } from '../types'
import { ChannelBalanceDetails } from './channel-balance-details'
import { ChannelRowActionsLayoutContext } from './channel-row-actions-context'
import { TaskPluginChannelBadge } from './channel-type-badge'
import { useChannels } from './channels-provider'
import { DataTableRowActions } from './data-table-row-actions'
import { DataTableTagRowActions } from './data-table-tag-row-actions'
import type { CodexUsageDialogData } from './dialogs/codex-usage-dialog'
import { NovelAIAccountSummaryRow } from './novelai-account-summary'
import { NumericSpinnerInput } from './numeric-spinner-input'

// The balance dialogs are chunks of their own (the raw-response viewer brings
// a code editor), loaded when a row first opens one.
const BalanceQueryDialog = lazyWithRetry(() =>
  import('./dialogs/balance-query-dialog').then((module) => ({
    default: module.BalanceQueryDialog,
  }))
)
const CodexUsageDialog = lazyWithRetry(() =>
  import('./dialogs/codex-usage-dialog').then((module) => ({
    default: module.CodexUsageDialog,
  }))
)

function parseIonetMeta(otherInfo: string | null | undefined): null | {
  source?: string
  deployment_id?: string
} {
  if (!otherInfo) {
    return null
  }
  try {
    const parsed = JSON.parse(otherInfo)
    if (parsed && typeof parsed === 'object') {
      return parsed
    }
  } catch {
    return null
  }
  return null
}

/**
 * Upstream update tags (+N / -N) shown on channel name for model-fetchable channels
 */
function UpstreamUpdateTags({ channel }: { channel: Channel }) {
  const { upstream, setCurrentRow } = useChannels()
  const modelFetchable = useChannelModelFetchable(channel)
  if (!modelFetchable) {
    return null
  }

  const meta = parseUpstreamUpdateMeta(channel.settings)
  if (!meta.enabled) {
    return null
  }

  const addCount = meta.pendingAddModels.length
  const removeCount = meta.pendingRemoveModels.length
  if (addCount === 0 && removeCount === 0) {
    return null
  }

  return (
    <div className='flex items-center gap-0.5'>
      {addCount > 0 && (
        <StatusBadge
          label={`+${addCount}`}
          variant='success'
          size='sm'
          copyable={false}
          className='cursor-pointer'
          onClick={(e: React.MouseEvent) => {
            e.stopPropagation()
            setCurrentRow(channel)
            upstream.openModal(
              channel,
              meta.pendingAddModels,
              meta.pendingRemoveModels,
              'add'
            )
          }}
        />
      )}
      {removeCount > 0 && (
        <StatusBadge
          label={`-${removeCount}`}
          variant='danger'
          size='sm'
          copyable={false}
          className='cursor-pointer'
          onClick={(e: React.MouseEvent) => {
            e.stopPropagation()
            setCurrentRow(channel)
            upstream.openModal(
              channel,
              meta.pendingAddModels,
              meta.pendingRemoveModels,
              'remove'
            )
          }}
        />
      )}
    </div>
  )
}

/**
 * Priority or weight of a channel or of all channels with a tag, edited in the
 * list.
 */
function RoutingFieldCell(props: {
  channel: Channel
  field: 'priority' | 'weight'
}) {
  const { channel, field } = props
  const min = field === 'priority' ? -999 : 0
  if (isTagAggregateRow(channel)) {
    return <TagFieldCell channel={channel} field={field} min={min} />
  }

  return (
    <ChannelFieldCell
      channelId={channel.id}
      value={channel[field]}
      field={field}
      min={min}
    />
  )
}

function TagFieldCell(props: {
  channel: TagRow
  field: 'priority' | 'weight'
  min: number
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [pendingValue, setPendingValue] = useState<number | null>(null)
  // The value entered shows until it is stored or given up.
  const [draft, setDraft] = useState<number | null>(null)
  const tag = props.channel.tag || ''
  const descriptionParams = {
    value: pendingValue,
    count: props.channel.children?.length || 0,
    tag,
  }

  return (
    <>
      <NumericSpinnerInput
        value={draft ?? props.channel[props.field] ?? 0}
        onChange={(value) => {
          setPendingValue(value)
          setDraft(value)
          setConfirmOpen(true)
        }}
        min={props.min}
      />
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={(open) => {
          setConfirmOpen(open)
          if (!open) setDraft(null)
        }}
        title={t('Confirm Batch Update')}
        desc={
          props.field === 'priority'
            ? t(
                'This will update the priority to {{value}} for all {{count}} channel(s) with tag "{{tag}}". Continue?',
                descriptionParams
              )
            : t(
                'This will update the weight to {{value}} for all {{count}} channel(s) with tag "{{tag}}". Continue?',
                descriptionParams
              )
        }
        confirmText={t('Update')}
        handleConfirm={async () => {
          setConfirmOpen(false)
          if (pendingValue !== null) {
            await handleUpdateTagField(
              tag,
              props.field,
              pendingValue,
              queryClient
            )
          }
          setDraft(null)
        }}
      />
    </>
  )
}

function ChannelFieldCell({
  channelId,
  value,
  field,
  min,
}: {
  channelId: number
  value: number | null | undefined
  field: 'priority' | 'weight'
  min: number
}) {
  const queryClient = useQueryClient()
  // The value entered shows until it is stored; when it cannot be stored, the
  // stored one comes back.
  const [draft, setDraft] = useState<number | null>(null)
  const fieldUpdateScheduler = useMemo(
    () =>
      createChannelFieldUpdateScheduler(
        (nextValue) =>
          handleUpdateChannelField(channelId, field, nextValue, queryClient),
        undefined,
        () => setDraft(null)
      ),
    [channelId, field, queryClient]
  )

  useEffect(() => () => fieldUpdateScheduler.flush(), [fieldUpdateScheduler])

  return (
    <NumericSpinnerInput
      value={draft ?? value ?? 0}
      onChange={(nextValue) => {
        setDraft(nextValue)
        fieldUpdateScheduler.schedule(nextValue)
      }}
      onCommit={fieldUpdateScheduler.flush}
      min={min}
    />
  )
}

/**
 * Inline balance/used values longer than this switch to locale-aware compact
 * notation (e.g. "$28万"); the precise value stays available in the tooltip.
 */
const MAX_INLINE_BALANCE_CHARS = 8
const SENSITIVE_MASK = '••••'

/**
 * Keeps the channel status badge and adds a warning badge once the channel's
 * quota limit is exhausted (channel selection then skips it).
 */
function ChannelStatusWithQuotaLimit(props: {
  channelId: number
  children: React.ReactNode
}) {
  const { t } = useTranslation()
  const quotaLimit = useChannelQuotaLimit(props.channelId)
  if (!quotaLimit?.exhausted) {
    return props.children
  }
  return (
    <div className='flex flex-wrap items-center gap-1'>
      {props.children}
      <StatusBadge
        label={t('Limit Reached')}
        variant='warning'
        size='sm'
        copyable={false}
      />
    </div>
  )
}

/**
 * Balance cell component with click to update
 */
export function BalanceCell({ channel }: { channel: Channel }) {
  const { t, i18n } = useTranslation()
  const queryClient = useQueryClient()
  const layout = useContext(ChannelRowActionsLayoutContext)
  const { sensitiveVisible, setCurrentRow, setOpen } = useChannels()
  const isTagRow = isTagAggregateRow(channel)
  const balance = channel.balance || 0
  // Undefined for a viewer who may not see what channels used.
  const usedQuota = channel.used_quota
  const quotaLimit = useChannelQuotaLimit(channel.id)
  const balanceQueryable = useChannelBalanceQueryable(channel)
  const detail = channel.balance_detail
  const usedPercent = getChannelBalanceUsedPercent(detail?.windows)
  const ownCurrency =
    detail?.amount != null &&
    Boolean(detail.currency?.trim()) &&
    detail.currency?.trim().toUpperCase() !== 'USD'
  const [isUpdating, setIsUpdating] = useState(false)
  const [rawBalanceResponse, setRawBalanceResponse] = useState<string | null>(
    null
  )
  const [codexUsageOpen, setCodexUsageOpen] = useState(false)
  const [codexUsageResponse, setCodexUsageResponse] =
    useState<CodexUsageDialogData | null>(null)
  const currencyLabel = getCurrencyLabel()
  const tokenSuffix = currencyLabel === 'Tokens' ? ' Tokens' : ''
  const withSuffix = (value: string) =>
    tokenSuffix && value !== '-' ? `${value}${tokenSuffix}` : value

  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const balanceFormatOptions = {
    digitsLarge: 2,
    digitsSmall: 4,
    abbreviate: false,
    showSymbol: layout !== 'card',
  } as const
  // Precise values are kept for the tooltip; long values are shown compactly inline.
  const formatQuotaFull = (quota: number) =>
    withSuffix(
      formatQuotaWithCurrency(quota, {
        digitsLarge: 2,
        digitsSmall: 4,
        abbreviate: true,
        showSymbol: layout !== 'card',
      })
    )
  const formatQuotaInline = (quota: number) => {
    const full = formatQuotaFull(quota)
    if (full.length <= MAX_INLINE_BALANCE_CHARS) {
      return full
    }
    return withSuffix(
      formatQuotaWithCurrency(quota, {
        compact: true,
        locale,
        showSymbol: layout !== 'card',
      })
    )
  }
  const usedFull = formatQuotaFull(usedQuota ?? 0)
  let remainingFull = withSuffix(
    formatCurrencyFromUSD(balance, balanceFormatOptions)
  )
  const usedDisplay = formatQuotaInline(usedQuota ?? 0)
  let remainingDisplay =
    remainingFull.length > MAX_INLINE_BALANCE_CHARS
      ? withSuffix(
          formatCurrencyFromUSD(balance, {
            compact: true,
            locale,
            showSymbol: layout !== 'card',
          })
        )
      : remainingFull
  // A NovelAI channel's balance is its account's Anlas, not USD.
  const isAnlasBalance = channel.type === CHANNEL_TYPE_NOVELAI
  const novelai = channel.novelai_account
  if (!balanceQueryable) {
    remainingFull = '-'
    remainingDisplay = '-'
  } else if (isAnlasBalance) {
    const anlas = formatNumber(balance, locale)
    remainingFull = t('{{anlas}} Anlas', { anlas })
    remainingDisplay =
      anlas.length > MAX_INLINE_BALANCE_CHARS
        ? t('{{anlas}} Anlas', { anlas: formatCompactNumber(balance, locale) })
        : remainingFull
  } else if (
    detail?.unlimited ||
    ownCurrency ||
    (detail?.amount == null && usedPercent !== null)
  ) {
    // The upstream's own currency, an unlimited balance or its limits
    // replace the USD amount when the upstream reports them.
    remainingFull = formatChannelBalanceSummary(detail, balance, {
      ...balanceFormatOptions,
      locale,
    })
    remainingDisplay =
      remainingFull.length > MAX_INLINE_BALANCE_CHARS
        ? formatChannelBalanceSummary(detail, balance, {
            compact: true,
            locale,
          })
        : remainingFull
  }
  const usedLabel = `${t('Used:')} ${usedFull}`
  const remainingLabel = `${t('Remaining:')} ${remainingFull}`
  const maskedUsedLabel = `${t('Used:')} ${SENSITIVE_MASK}`
  const maskedRemainingLabel = `${t('Remaining:')} ${SENSITIVE_MASK}`

  // Tag row: only show cumulative used quota
  if (isTagRow && usedQuota === undefined) {
    return <span className='text-muted-foreground'>-</span>
  }
  if (isTagRow) {
    return (
      <TooltipProvider>
        <Tooltip>
          <TooltipTrigger
            render={
              <StatusBadge
                label={
                  sensitiveVisible
                    ? `${t('Used:')} ${usedDisplay}`
                    : maskedUsedLabel
                }
                variant='neutral'
                size='sm'
                copyable={false}
                showDot={false}
                className='-ml-1.5 cursor-help'
              />
            }
          />
          <TooltipContent>
            <p>{sensitiveVisible ? usedLabel : maskedUsedLabel}</p>
          </TooltipContent>
        </Tooltip>
      </TooltipProvider>
    )
  }

  // Regular channel row: show used and remaining with click to update
  let variant = getBalanceVariant(balance)
  if (isAnlasBalance) {
    variant = balance > 0 ? 'success' : 'neutral'
  }
  const isInferenceChannel =
    channel.type === CHANNEL_TYPE_VLLM || channel.type === CHANNEL_TYPE_SGLANG
  const inferenceStatusLabel =
    channel.type === CHANNEL_TYPE_SGLANG ? t('SGLang status') : t('vLLM status')

  const handleClickUpdate = async () => {
    if (isInferenceChannel) {
      setCurrentRow(channel)
      setOpen('inference-status')
      return
    }
    if (isUpdating) {
      return
    }

    setIsUpdating(true)
    if (channel.type === 57) {
      try {
        const res = await getCodexUsage(channel.id)
        if (!res.success) {
          throw createServerError(res, t('Failed to fetch usage'))
        }
        setCodexUsageResponse(res)
        setCodexUsageOpen(true)
      } catch (error) {
        handleServerError(error, t('Failed to fetch usage'))
      } finally {
        setIsUpdating(false)
      }
      return
    }

    try {
      const response = await updateChannelBalance(channel.id)
      if (response.success && response.balance !== undefined) {
        const updatedBalance = isAnlasBalance
          ? t('{{anlas}} Anlas', {
              anlas: formatNumber(response.balance, locale),
            })
          : formatChannelBalanceSummary(
              response.balance_detail,
              response.balance,
              { digitsLarge: 2, digitsSmall: 4, abbreviate: false, locale }
            )
        toast.success(
          t('Balance updated: {{balance}}', { balance: updatedBalance })
        )
        toastNovelAIReadGaps(response, t)
        void queryClient.invalidateQueries({
          queryKey: channelsQueryKeys.lists(),
        })
      } else if (response.success && response.raw_response !== undefined) {
        setCurrentRow(channel)
        setRawBalanceResponse(response.raw_response)
      } else {
        handleServerError(response, t('Failed to update balance'))
      }
    } catch (error: unknown) {
      handleServerError(error, t('Failed to update balance'))
    } finally {
      setIsUpdating(false)
    }
  }
  let remainingBadgeLabel = sensitiveVisible ? remainingDisplay : SENSITIVE_MASK
  if (sensitiveVisible && isUpdating) {
    remainingBadgeLabel = t('Updating...')
  } else if (sensitiveVisible && channel.type === 57) {
    remainingBadgeLabel = t('Account Info')
  } else if (sensitiveVisible && isInferenceChannel) {
    remainingBadgeLabel = inferenceStatusLabel
  }
  let remainingTooltipLabel = remainingLabel
  if (!sensitiveVisible) {
    remainingTooltipLabel = maskedRemainingLabel
  } else if (channel.type === 57) {
    remainingTooltipLabel = t('Click to view Codex usage')
  } else if (isInferenceChannel) {
    remainingTooltipLabel = inferenceStatusLabel
  }
  let remainingBadgeVariant: StatusBadgeProps['variant'] = variant
  if (channel.type === 57 || isInferenceChannel) {
    remainingBadgeVariant = 'info'
  } else if (isUpdating || !balanceQueryable) {
    remainingBadgeVariant = 'neutral'
  } else if (detail?.unlimited) {
    remainingBadgeVariant = 'success'
  } else if (detail?.amount == null && usedPercent !== null) {
    remainingBadgeVariant = 'success'
    if (usedPercent >= 70) remainingBadgeVariant = 'warning'
    if (usedPercent >= 90) remainingBadgeVariant = 'danger'
  }
  const balanceClickable = !isInferenceChannel && balanceQueryable
  const remainingBadge = (
    <StatusBadge
      label={remainingBadgeLabel}
      variant={remainingBadgeVariant}
      icon={sensitiveVisible && detail?.error ? AlertTriangle : undefined}
      size='sm'
      copyable={false}
      showDot={false}
      className={balanceClickable ? 'cursor-pointer' : 'cursor-help'}
      onClick={balanceClickable ? handleClickUpdate : undefined}
    />
  )
  const balanceQueryHint = balanceClickable && channel.type !== 57
  const masked = (text: string) => (sensitiveVisible ? text : SENSITIVE_MASK)

  return (
    <TooltipProvider>
      <div className='-ml-1.5 flex items-center gap-1'>
        {usedQuota !== undefined && (
          <Tooltip>
            <TooltipTrigger
              render={
                <StatusBadge
                  label={sensitiveVisible ? usedDisplay : SENSITIVE_MASK}
                  variant='neutral'
                  size='sm'
                  copyable={false}
                  showDot={false}
                  className='cursor-help'
                />
              }
            />
            <TooltipContent>
              <p>{sensitiveVisible ? usedLabel : maskedUsedLabel}</p>
            </TooltipContent>
          </Tooltip>
        )}
        <Tooltip>
          <TooltipTrigger
            render={
              isInferenceChannel ? (
                <Button
                  variant='ghost'
                  size='sm'
                  className='h-auto rounded-full p-0'
                  aria-haspopup='dialog'
                  onClick={handleClickUpdate}
                >
                  {remainingBadge}
                </Button>
              ) : (
                remainingBadge
              )
            }
          />
          <TooltipContent className='flex-col items-start'>
            <p>{remainingTooltipLabel}</p>
            {sensitiveVisible && balanceQueryHint && (
              <ChannelBalanceDetails
                result={detail}
                updatedTime={channel.balance_updated_time}
              />
            )}
            {isAnlasBalance && isMultiKeyChannel(channel) && novelai && (
              <p>{t('Sum of {{count}} keys', { count: novelai.anlas_keys })}</p>
            )}
            {isAnlasBalance && novelai && novelai.keys_unread > 0 && (
              <p>
                {t('Not read yet: {{count}} keys', {
                  count: novelai.keys_unread,
                })}
              </p>
            )}
            {balanceQueryHint && <p>{t('Click to update balance')}</p>}
          </TooltipContent>
        </Tooltip>
      </div>
      {isAnlasBalance && <NovelAIAccountSummaryRow channel={channel} />}
      {quotaLimit && (
        <div
          className={cn(
            'mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs tabular-nums',
            quotaLimit.exhausted ? 'text-warning' : 'text-muted-foreground'
          )}
        >
          {quotaLimit.limit_quota > 0 && (
            <span className='whitespace-nowrap'>
              {quotaLimit.current_used === undefined
                ? t('Limit {{limit}}', {
                    limit: masked(formatQuotaInline(quotaLimit.limit_quota)),
                  })
                : t('Limit {{used}} / {{limit}}', {
                    used: masked(formatQuotaInline(quotaLimit.current_used)),
                    limit: masked(formatQuotaInline(quotaLimit.limit_quota)),
                  })}
            </span>
          )}
          {quotaLimit.limit_count > 0 && (
            <span className='whitespace-nowrap'>
              {quotaLimit.current_used_count === undefined
                ? t('Up to {{limit}} requests', {
                    limit: masked(formatNumber(quotaLimit.limit_count, locale)),
                  })
                : t('Requests {{used}} / {{limit}}', {
                    used: masked(
                      formatNumber(quotaLimit.current_used_count, locale)
                    ),
                    limit: masked(formatNumber(quotaLimit.limit_count, locale)),
                  })}
            </span>
          )}
          {quotaLimit.daily_reset && (
            <StatusBadge
              label={t('Daily')}
              variant='info'
              size='sm'
              copyable={false}
              className='h-4 px-1 text-xs'
            />
          )}
        </div>
      )}

      <LazyDialog
        open={codexUsageOpen}
        onLoadError={() => setCodexUsageOpen(false)}
      >
        <CodexUsageDialog
          open={codexUsageOpen}
          onOpenChange={setCodexUsageOpen}
          channelName={channel.name}
          channelId={channel.id}
          channelDisplayName={sensitiveVisible ? undefined : SENSITIVE_MASK}
          channelDisplayId={sensitiveVisible ? undefined : SENSITIVE_MASK}
          response={codexUsageResponse}
          onRefresh={async () => {
            if (isUpdating) {
              return
            }
            setIsUpdating(true)
            try {
              const res = await getCodexUsage(channel.id)
              if (!res.success) {
                throw createServerError(res, t('Failed to fetch usage'))
              }
              setCodexUsageResponse(res)
            } catch (error) {
              handleServerError(error, t('Failed to fetch usage'))
            } finally {
              setIsUpdating(false)
            }
          }}
          isRefreshing={isUpdating}
        />
      </LazyDialog>
      {rawBalanceResponse !== null && (
        <LazyDialog open onLoadError={() => setRawBalanceResponse(null)}>
          <BalanceQueryDialog
            initialRawResponse={rawBalanceResponse}
            open
            onOpenChange={(open) => {
              if (!open) {
                setRawBalanceResponse(null)
              }
            }}
          />
        </LazyDialog>
      )}
    </TooltipProvider>
  )
}

/**
 * Generate channels columns configuration
 */
export function useChannelsColumns(
  options: {
    enableSelection?: boolean
  } = {}
): ColumnDef<Channel>[] {
  const { t, i18n } = useTranslation()
  const { sensitiveVisible } = useChannels()
  const canSeeTotals = useAuthStore((state) =>
    canSeeSiteTotals(state.auth.user)
  )
  const enableSelection = options.enableSelection ?? true
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  // The column definitions only depend on the translation function, the active
  // locale, and sensitive-data visibility. Memoizing keeps the array (and every
  // cell renderer reference) stable across unrelated re-renders, so react-table
  // does not invalidate the whole row model on each parent render.
  return useMemo<ColumnDef<Channel>[]>(
    () => [
      // Checkbox column
      ...(enableSelection
        ? [
            {
              id: 'select',
              header: ({ table }) => (
                <Checkbox
                  checked={table.getIsAllPageRowsSelected()}
                  indeterminate={table.getIsSomePageRowsSelected()}
                  onCheckedChange={(value) =>
                    table.toggleAllPageRowsSelected(!!value)
                  }
                  aria-label={t('Select all')}
                />
              ),
              cell: ({ row }) => {
                const isTagRow = isTagAggregateRow(row.original)

                // Don't show checkbox for tag rows
                if (isTagRow) {
                  return null
                }

                return (
                  <Checkbox
                    checked={row.getIsSelected()}
                    onCheckedChange={(value) => row.toggleSelected(!!value)}
                    aria-label={t('Select row')}
                  />
                )
              },
              enableSorting: false,
              enableHiding: false,
              enableResizing: false,
              size: 40,
            } satisfies ColumnDef<Channel>,
          ]
        : []),

      // ID column
      {
        accessorKey: 'id',
        header: t('ID'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const id = row.getValue('id') as number
          return <TableId value={sensitiveVisible ? id : SENSITIVE_MASK} />
        },
        size: 80,
      },
      // Name column
      {
        accessorKey: 'name',
        header: t('Name'),
        meta: { mobileTitle: true },
        cell: ({ row }) => {
          const isTagRow = isTagAggregateRow(row.original)
          const name = row.getValue('name') as string
          const channel = row.original

          // Tag row with expand/collapse
          if (isTagRow) {
            const tag = (row.original as TagRow).tag || name
            const childrenCount = (row.original as TagRow).children?.length || 0

            return (
              <div className='flex items-center gap-2'>
                <Button
                  variant='ghost'
                  size='sm'
                  className='h-6 w-6 p-0'
                  onClick={row.getToggleExpandedHandler()}
                >
                  {row.getIsExpanded() ? (
                    <ChevronDown className='h-4 w-4' />
                  ) : (
                    <ChevronRight className='h-4 w-4' />
                  )}
                </Button>
                <div className='flex items-center gap-1.5'>
                  <span className='font-semibold'>
                    {t('Tag:')} {tag}
                  </span>
                  <StatusBadge
                    label={t('{{count}} channels', { count: childrenCount })}
                    variant='blue'
                    size='sm'
                    copyable={false}
                  />
                </div>
              </div>
            )
          }

          // Regular channel row
          const settings = parseChannelSettings(channel.setting)
          const isPassThrough = settings?.pass_through_body_enabled === true
          const hasParamOverride =
            channel.has_param_override ??
            Boolean(channel.param_override?.trim())

          return (
            <div className='flex max-w-full min-w-0 items-center gap-2'>
              <div className='flex max-w-full min-w-0 flex-col gap-1'>
                <div className='flex max-w-full min-w-0 items-center gap-1.5'>
                  <TruncatedText
                    text={sensitiveVisible ? name : SENSITIVE_MASK}
                    className='font-medium'
                    maxWidth='max-w-full'
                  />
                  {isPassThrough && (
                    <TooltipProvider delay={100}>
                      <Tooltip>
                        <TooltipTrigger
                          render={
                            <AlertTriangle className='h-3.5 w-3.5 flex-shrink-0 text-amber-500' />
                          }
                        />
                        <TooltipContent side='top'>
                          {t(
                            'Request body pass-through is enabled. The request body will be sent directly to the upstream without any conversion.'
                          )}
                        </TooltipContent>
                      </Tooltip>
                    </TooltipProvider>
                  )}
                  {hasParamOverride && (
                    <TooltipProvider delay={100}>
                      <Tooltip>
                        <TooltipTrigger
                          render={
                            <SlidersHorizontal
                              aria-label={t('Override request parameters')}
                              className='text-info h-3.5 w-3.5 flex-shrink-0'
                            />
                          }
                        />
                        <TooltipContent side='top'>
                          {t('Override request parameters')}
                        </TooltipContent>
                      </Tooltip>
                    </TooltipProvider>
                  )}
                  <UpstreamUpdateTags channel={channel} />
                </div>
                {channel.remark && (
                  <TooltipProvider delay={200}>
                    <Tooltip>
                      <TooltipTrigger
                        render={
                          <span className='text-muted-foreground text-xs' />
                        }
                      >
                        {truncateText(channel.remark, 40)}
                      </TooltipTrigger>
                      <TooltipContent side='bottom' className='max-w-xs'>
                        {channel.remark}
                      </TooltipContent>
                    </Tooltip>
                  </TooltipProvider>
                )}
              </div>
            </div>
          )
        },
        size: 260,
        minSize: 200,
      },

      // Type column
      {
        accessorKey: 'type',
        header: t('Type'),
        cell: ({ row }) => {
          const isTagRow = isTagAggregateRow(row.original)

          if (isTagRow) {
            return (
              <StatusBadge
                label={t('Tag Aggregate')}
                variant='blue'
                size='sm'
                copyable={false}
                className='-ml-1.5'
              />
            )
          }

          const type = row.getValue('type') as number
          const typeNameKey = getChannelTypeLabel(type)
          const typeName = t(typeNameKey)
          const iconName = getChannelTypeIcon(type)
          const channel = row.original as Channel
          const isMultiKey = isMultiKeyChannel(channel)
          const multiKeyMode = channel.channel_info?.multi_key_mode ?? 'random'
          const MultiKeyModeIcon =
            multiKeyMode === 'random' ? Shuffle : ListOrdered
          const multiKeyTooltip =
            multiKeyMode === 'random'
              ? t('Multi-key: Random rotation')
              : t('Multi-key: Polling rotation')

          const ionetMeta = parseIonetMeta(channel.other_info)
          const isIonet = ionetMeta?.source === 'ionet'
          const deploymentId =
            typeof ionetMeta?.deployment_id === 'string'
              ? ionetMeta?.deployment_id
              : undefined

          return (
            <div className='flex max-w-full min-w-0 items-center gap-2 overflow-hidden'>
              {isMultiKey && (
                <TooltipProvider delay={100}>
                  <Tooltip>
                    <TooltipTrigger
                      render={
                        <span className='border-border bg-muted text-primary inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-md border' />
                      }
                    >
                      <MultiKeyModeIcon className='h-3 w-3' />
                    </TooltipTrigger>
                    <TooltipContent side='top'>
                      {multiKeyTooltip}
                    </TooltipContent>
                  </Tooltip>
                </TooltipProvider>
              )}
              {type === CHANNEL_TYPE_TASK_PLUGIN ? (
                <TaskPluginChannelBadge
                  pluginKey={
                    parseChannelSettings(channel.setting)?.task_plugin_key
                  }
                />
              ) : (
                <TooltipProvider delay={300}>
                  <Tooltip>
                    <TooltipTrigger
                      render={
                        <div className='max-w-full min-w-0 overflow-hidden' />
                      }
                    >
                      <ProviderBadge
                        iconKey={`${iconName}.Color`}
                        iconSize={18}
                        label={typeName}
                        colorText={false}
                        copyable={false}
                        showDot={false}
                        className='max-w-full min-w-0 overflow-hidden'
                      />
                    </TooltipTrigger>
                    <TooltipContent side='top'>{typeName}</TooltipContent>
                  </Tooltip>
                </TooltipProvider>
              )}
              {isIonet && (
                <TooltipProvider delay={100}>
                  <Tooltip>
                    <TooltipTrigger
                      render={
                        <span
                          className='flex cursor-pointer items-center gap-1.5 text-xs font-medium'
                          onClick={(e) => {
                            e.stopPropagation()
                            if (!deploymentId) {
                              return
                            }
                            const targetUrl = `/models/deployments?dFilter=${encodeURIComponent(String(deploymentId))}`
                            window.open(targetUrl, '_blank', 'noopener')
                          }}
                        />
                      }
                    >
                      <StatusBadge
                        label='IO.NET'
                        variant='purple'
                        size='sm'
                        copyable={false}
                        className='cursor-pointer'
                      />
                    </TooltipTrigger>
                    <TooltipContent side='top'>
                      <div className='max-w-xs space-y-1'>
                        <div className='text-xs'>
                          {t('From IO.NET deployment')}
                        </div>
                        {deploymentId && (
                          <div className='text-muted-foreground font-mono text-xs'>
                            {t('Deployment ID')}: {deploymentId}
                          </div>
                        )}
                        <div className='text-muted-foreground text-xs'>
                          {t('Click to open deployment')}
                        </div>
                      </div>
                    </TooltipContent>
                  </Tooltip>
                </TooltipProvider>
              )}
            </div>
          )
        },
        filterFn: (row, id, value) => {
          if (!value || value.length === 0 || value.includes('all')) {
            return true
          }
          return value.includes(String(row.getValue(id)))
        },
        size: 220,
        enableSorting: false,
      },

      // Status column
      {
        accessorKey: 'status',
        header: t('Status'),
        meta: { mobileBadge: true },
        cell: ({ row }) => {
          const isTagRow = isTagAggregateRow(row.original)
          const status = row.getValue('status') as number
          const channel = row.original as Channel

          // Tag row: show aggregated status
          if (isTagRow) {
            const tagged = (row.original as TagRow).children ?? []
            const enabledCount = tagged.filter(isChannelEnabled).length
            return (
              <StatusBadge
                label={`${enabledCount > 0 ? t('Enabled') : t('Disabled')} (${enabledCount}/${tagged.length})`}
                variant={enabledCount > 0 ? 'success' : 'neutral'}
                size='sm'
                copyable={false}
                className='-ml-1.5'
              />
            )
          }

          // Regular channel row
          const config =
            CHANNEL_STATUS_CONFIG[
              status as keyof typeof CHANNEL_STATUS_CONFIG
            ] || CHANNEL_STATUS_CONFIG[0]

          const isMultiKey = isMultiKeyChannel(channel)
          const keySize = channel.channel_info?.multi_key_size ?? 0
          const disabledCount = channel.channel_info?.multi_key_status_list
            ? Object.keys(channel.channel_info.multi_key_status_list).length
            : 0
          const enabledCount = Math.max(0, keySize - disabledCount)
          const label =
            isMultiKey && keySize > 0
              ? `${t(config.label)} (${enabledCount}/${keySize})`
              : t(config.label)

          // Auto-disabled: show reason and time tooltip
          if (status === 3) {
            let statusReason = ''
            let statusTime = ''
            try {
              const otherInfo = channel.other_info
                ? JSON.parse(channel.other_info)
                : null
              if (otherInfo) {
                statusReason = otherInfo.status_reason || ''
                statusTime = otherInfo.status_time
                  ? formatTimestampToDate(otherInfo.status_time)
                  : ''
              }
            } catch {
              /* empty */
            }

            if (statusReason || statusTime) {
              return (
                <ChannelStatusWithQuotaLimit channelId={channel.id}>
                  <TooltipProvider delay={100}>
                    <Tooltip>
                      <TooltipTrigger render={<span />}>
                        <StatusBadge
                          label={label}
                          variant={config.variant}
                          size='sm'
                          copyable={false}
                        />
                      </TooltipTrigger>
                      <TooltipContent side='top' className='max-w-xs'>
                        <div className='space-y-1 text-xs'>
                          {statusReason && (
                            <div className='wrap-anywhere'>
                              {t('Reason:')}{' '}
                              {translateServerText(t, statusReason)}
                            </div>
                          )}
                          {statusTime && (
                            <div>
                              {t('Time:')} {statusTime}
                            </div>
                          )}
                        </div>
                      </TooltipContent>
                    </Tooltip>
                  </TooltipProvider>
                </ChannelStatusWithQuotaLimit>
              )
            }
          }

          return (
            <ChannelStatusWithQuotaLimit channelId={channel.id}>
              <StatusBadge
                label={label}
                variant={config.variant}
                size='sm'
                copyable={false}
              />
            </ChannelStatusWithQuotaLimit>
          )
        },
        filterFn: (row, id, value) => {
          if (!value || value.length === 0 || value.includes('all')) {
            return true
          }
          const status = row.getValue(id) as number
          if (value.includes('enabled')) {
            return status === 1
          }
          if (value.includes('disabled')) {
            return status !== 1
          }
          return false
        },
        size: 120,
        enableSorting: false,
      },

      // Models column
      {
        accessorKey: 'models',
        header: t('Models'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const models = row.getValue('models') as string
          const modelArray = parseModelsList(models)
          return (
            <BadgeListCell
              items={modelArray.map((model) => (
                <StatusBadge
                  key={model}
                  label={model}
                  autoColor={model}
                  size='sm'
                  className='font-mono'
                />
              ))}
            />
          )
        },
        size: 200,
        enableSorting: false,
      },

      // Group column
      {
        accessorKey: 'group',
        header: t('Groups'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const group = row.getValue('group') as string
          const groupArray = parseGroupsList(group)
          return (
            <BadgeListCell
              items={groupArray.map((g) => (
                <GroupBadge
                  key={g}
                  group={g}
                  label={sensitiveVisible ? undefined : SENSITIVE_MASK}
                  size='sm'
                />
              ))}
            />
          )
        },
        filterFn: (row, id, value) => {
          if (!value || value.length === 0 || value.includes('all')) {
            return true
          }
          const group = row.getValue(id) as string
          const groupArray = parseGroupsList(group)
          return groupArray.some((g) => value.includes(g))
        },
        size: 150,
        enableSorting: false,
      },

      // Tag column
      {
        accessorKey: 'tag',
        header: t('Tag'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const tag = row.getValue('tag') as string | null
          if (!tag) {
            return <span className='text-muted-foreground text-xs'>-</span>
          }

          return (
            <StatusBadge
              label={tag}
              autoColor={tag}
              size='sm'
              className='-ml-1.5'
            />
          )
        },
        size: 120,
        enableSorting: false,
      },

      // Priority column
      {
        accessorKey: 'priority',
        header: t('Priority'),
        meta: { mobileHidden: true },
        cell: ({ row }) => (
          <RoutingFieldCell channel={row.original} field='priority' />
        ),
        size: 100,
      },

      // Weight column
      {
        accessorKey: 'weight',
        header: t('Weight'),
        meta: { mobileHidden: true },
        cell: ({ row }) => (
          <RoutingFieldCell channel={row.original} field='weight' />
        ),
        size: 90,
        enableSorting: false,
      },

      // Balance column (Used/Remaining)
      {
        accessorKey: 'balance',
        header: canSeeTotals ? t('Used / Remaining') : t('Remaining'),
        cell: ({ row }) => <BalanceCell channel={row.original} />,
        size: 180,
      },

      // The V5 allowance filter's column, never shown: the server filters.
      {
        id: 'novelai_v5',
        accessorFn: (row) => row.novelai_account?.state,
        header: t('V5 allowance'),
        cell: () => null,
        enableSorting: false,
        enableHiding: false,
        meta: { mobileHidden: true },
      },

      // Response Time column
      {
        accessorKey: 'response_time',
        header: t('Response'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const responseTime = row.getValue('response_time') as number
          const config = getResponseTimeConfig(responseTime)

          return (
            <StatusBadge
              label={formatResponseTime(responseTime, t)}
              variant={config.variant}
              size='sm'
              copyable={false}
              className='-ml-1.5'
            />
          )
        },
        size: 110,
      },

      // Test Time column
      {
        accessorKey: 'test_time',
        header: t('Last Tested'),
        meta: { mobileHidden: true },
        cell: ({ row }) => {
          const testTime = row.getValue('test_time') as number

          // For invalid timestamps, show "Never" badge
          if (!testTime || testTime === 0) {
            return <span className='text-muted-foreground text-xs'>-</span>
          }

          const timeText = formatRelativeTime(testTime, locale)
          const fullDate = formatTimestampToDate(testTime)

          // For valid timestamps, show tooltip with full date
          return (
            <TooltipProvider>
              <Tooltip>
                <TooltipTrigger
                  render={
                    <StatusBadge
                      label={timeText}
                      variant='neutral'
                      size='sm'
                      copyable={false}
                      className='-ml-1.5 cursor-pointer'
                    />
                  }
                />
                <TooltipContent side='top'>
                  <p className='font-mono text-sm'>{fullDate}</p>
                </TooltipContent>
              </Tooltip>
            </TooltipProvider>
          )
        },
        size: 120,
        enableSorting: false,
      },

      // Actions column
      {
        id: 'actions',
        header: () => t('Actions'),
        cell: ({ row }) => {
          // Check if this is a tag row (has children)
          const isTagRow = isTagAggregateRow(row.original)

          if (isTagRow) {
            return (
              <DataTableTagRowActions
                // eslint-disable-next-line @typescript-eslint/no-explicit-any
                row={row as any}
              />
            )
          }

          return <DataTableRowActions row={row} />
        },
        enableSorting: false,
        enableHiding: false,
        meta: { pinned: 'right' as const },
      },
    ],
    [enableSelection, t, locale, sensitiveVisible, canSeeTotals]
  )
}
