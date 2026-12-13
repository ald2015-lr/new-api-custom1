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
import { useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Label } from '@/components/ui/label'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import {
  getServerErrorMessage,
  getServerMessage,
} from '@/lib/server-error-message'

import { QUICK_CHECK_START_MAX, startQuickChecks } from '../api'
import {
  OPTION_KEYS,
  QUICK_CHECK_SET_LABELS,
  SKIP_REASONS,
  codeLabel,
} from '../constants'
import {
  QUICK_CHECK_CHANGE_KEYS,
  markAuditWrite,
  modelAuditKeys,
  useQuickCheckEstimate,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import type {
  QuickCheckEstimate,
  QuickCheckEstimateItem,
  QuickCheckEstimateRequest,
  QuickCheckSet,
  StartQuickChecksResult,
} from '../types'
import { PagedNameTable } from './paged-name-table'

const ESTIMATE_CHANGED = 'The estimate changed to {{amount}} USD; confirm again'

type QuickCheckCostDialogProps = {
  /** The checks to estimate: target ids and a path, or the daily plan. */
  request: QuickCheckEstimateRequest
  onOpenChange: (open: boolean) => void
  /**
   * Daily estimates only: what confirming does (turning daily checks on);
   * manual estimates queue the checks themselves.
   */
  onConfirmDaily?: () => void
  confirmDailyPending?: boolean
  /** Called with the target ids of each start that was queued. */
  onStarted?: (targetIds: number[]) => void
}

/** A price basis as a sentence: per call with its price, tokens, or unknown. */
function priceText(
  t: (key: string, params?: Record<string, unknown>) => string,
  item: QuickCheckEstimateItem,
  locale: string | undefined
) {
  if (item.price_basis === 'per_call') {
    return t('{{price}} per request', {
      price: formatUsd(item.per_call_usd, locale),
    })
  }
  if (item.price_basis === 'tokens') return t('Priced by tokens')
  return t('Cost cannot be estimated')
}

/**
 * The cost of quick checks before they run (spec 8.8): requests and price
 * per name, the total at this site's prices, today's budget, the audit
 * account's balance, and an explicit acknowledgement for names whose cost
 * cannot be estimated. A changed estimate is shown and asked again.
 */
export function QuickCheckCostDialog(props: QuickCheckCostDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const updateOption = useUpdateOption()
  const unknownId = useId()
  const daily = props.request.daily
  const [checkSet, setCheckSet] = useState<QuickCheckSet>(
    props.request.check_set
  )
  const [acceptUnknown, setAcceptUnknown] = useState(false)
  const [starting, setStarting] = useState(false)
  // One start takes at most QUICK_CHECK_START_MAX names: more are estimated
  // and checked in turns, each turn here after the previous one was
  // queued, so the cost shown is the cost of what this confirmation runs.
  const selectedIds = props.request.target_ids ?? []
  const [startedCount, setStartedCount] = useState(0)
  const inTurns = !daily && selectedIds.length > QUICK_CHECK_START_MAX
  const targetIds = inTurns
    ? selectedIds.slice(startedCount, startedCount + QUICK_CHECK_START_MAX)
    : selectedIds
  const body: QuickCheckEstimateRequest = {
    ...props.request,
    ...(props.request.target_ids ? { target_ids: targetIds } : {}),
    check_set: checkSet,
  }
  const estimateQuery = useQuickCheckEstimate(body)
  const estimate = estimateQuery.data

  const refreshEstimate = () =>
    queryClient.invalidateQueries({
      queryKey: modelAuditKeys.quickCheckEstimate,
    })

  const raiseCap = (amount: number) => {
    updateOption.mutate(
      { key: OPTION_KEYS.quickBudget, value: String(amount) },
      {
        onSuccess: () => {
          markAuditWrite()
          void refreshEstimate()
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.budget,
          })
        },
      }
    )
  }

  const start = async (shown: QuickCheckEstimate) => {
    setStarting(true)
    try {
      const response = await startQuickChecks({
        target_ids: targetIds,
        path: props.request.path,
        check_set: checkSet,
        confirm_usd: shown.total_usd,
        confirm_unknown_price: acceptUnknown,
      })
      if (response.success) {
        markAuditWrite()
        const result = response.data as StartQuickChecksResult | undefined
        toast.success(
          getServerMessage(response) ||
            t('Quick checks queued: {{count}}', {
              count: result?.check_ids.length ?? 0,
            })
        )
        for (const queryKey of QUICK_CHECK_CHANGE_KEYS) {
          void queryClient.invalidateQueries({ queryKey })
        }
        props.onStarted?.(targetIds)
        const next = startedCount + targetIds.length
        if (next < selectedIds.length) {
          // The next turn is estimated here and confirmed on its own.
          setStartedCount(next)
          setAcceptUnknown(false)
          return
        }
        props.onOpenChange(false)
      } else if (response.data && 'items' in response.data) {
        // Every refusal of a start (changed estimate, budget, unknown
        // prices) carries the server's estimate now: show it and ask again.
        queryClient.setQueryData(
          modelAuditKeys.quickCheckEstimateFor(body),
          response.data
        )
        if (response.message_key === ESTIMATE_CHANGED) setAcceptUnknown(false)
        toast.warning(
          getServerMessage(response) ||
            t(ESTIMATE_CHANGED, response.message_params ?? {})
        )
      } else {
        handleServerError(response, t('Failed to start the quick checks'))
      }
    } catch (error) {
      handleServerError(error, t('Failed to start the quick checks'))
    } finally {
      setStarting(false)
    }
  }

  const columns: StaticDataTableColumn<QuickCheckEstimateItem>[] = [
    {
      id: 'name',
      header: t('Site name'),
      cell: (item) => <span className='font-mono'>{item.public_name}</span>,
    },
    {
      id: 'requests',
      header: t('Requests'),
      cell: (item) => (
        <div className='flex flex-col'>
          <span>
            {t('At most {{count}} requests', {
              count: formatNumber(item.requests_max, locale),
            })}
          </span>
          {item.channels > 1 && (
            <span className='text-muted-foreground text-xs'>
              {t('{{count}} channels', {
                count: formatNumber(item.channels, locale),
              })}
            </span>
          )}
        </div>
      ),
    },
    {
      id: 'price',
      header: t('Price'),
      cell: (item) => priceText(t, item, locale),
    },
    {
      id: 'estimate',
      header: t('Estimated cost'),
      cell: (item) => {
        if (item.skip) return codeLabel(t, SKIP_REASONS, item.skip)
        return item.estimate_known ? formatUsd(item.estimate_usd, locale) : '-'
      },
    },
  ]

  let content = <LoadingState size='sm' />
  if (estimateQuery.isError) {
    content = (
      <Alert variant='destructive'>
        <AlertDescription className='flex flex-wrap items-center gap-2'>
          {getServerErrorMessage(estimateQuery.error)}
          <Button
            type='button'
            size='sm'
            variant='outline'
            onClick={() => void estimateQuery.refetch()}
          >
            {t('Retry')}
          </Button>
        </AlertDescription>
      </Alert>
    )
  } else if (estimate) {
    const budget = estimate.budget
    const left = Math.max(
      0,
      budget.cap_usd - budget.spent_today_usd - budget.reserved_today_usd
    )
    const account = estimate.audit_account
    content = (
      <div className='space-y-3 text-sm'>
        {daily ? (
          // The daily plan covers every name: paged, never one long list.
          <PagedNameTable
            columns={columns}
            rows={estimate.items}
            getRowKey={(item) => item.target_id}
            searchText={(item) => item.public_name}
          />
        ) : (
          <StaticDataTable
            columns={columns}
            data={estimate.items}
            getRowKey={(item) => `${item.target_id}:${item.public_name}`}
            className='overflow-x-auto'
          />
        )}
        {daily && estimate.planned_names != null && (
          <p>
            {t('Planned today: {{planned}} names ({{rechecks}} re-checks)', {
              planned: formatNumber(estimate.planned_names, locale),
              rechecks: formatNumber(estimate.recheck_names ?? 0, locale),
            })}
            {(estimate.cycle_days ?? 0) > 0 && (
              <>
                {' '}
                {t(
                  "With today's budget each name is checked about every {{days}} days.",
                  { days: formatNumber(estimate.cycle_days ?? 0, locale) }
                )}
              </>
            )}
          </p>
        )}
        <dl className='grid gap-x-4 gap-y-1 sm:grid-cols-[auto_1fr]'>
          <dt className='text-muted-foreground'>
            {t('At most {{count}} requests', {
              count: formatNumber(estimate.total_requests_max, locale),
            })}
          </dt>
          <dd>
            {t('Estimated total: {{amount}}', {
              amount: formatUsd(estimate.total_usd, locale),
            })}
          </dd>
          <dt className='text-muted-foreground'>{t('Daily cap')}</dt>
          <dd>
            {t('Budget left today: {{amount}}', {
              amount: formatUsd(left, locale),
            })}{' '}
            / {formatUsd(budget.cap_usd, locale)}
          </dd>
          {account && (
            <>
              <dt className='text-muted-foreground'>{t('Audit account')}</dt>
              <dd>{formatUsd(account.balance_usd, locale)}</dd>
            </>
          )}
        </dl>
        {account && !account.covers && (
          <Alert variant='destructive'>
            <AlertDescription>
              {t("The audit account's balance does not cover this")}
            </AlertDescription>
          </Alert>
        )}
        {daily && (estimate.over_cap_names ?? 0) > 0 && (
          <p className='text-destructive'>
            {t('{{count}} names would not be checked that day', {
              count: formatNumber(estimate.over_cap_names ?? 0, locale),
            })}
          </p>
        )}
        {!estimate.fits_today && (
          <Alert variant='destructive'>
            <AlertDescription className='flex flex-wrap items-center gap-2'>
              <span>{t('Not enough budget today')}</span>
              {estimate.raise_cap_to_usd != null &&
                estimate.raise_cap_to_usd > 0 && (
                  <>
                    <Button
                      type='button'
                      size='sm'
                      variant='outline'
                      disabled={updateOption.isPending}
                      onClick={() => raiseCap(estimate.raise_cap_to_usd ?? 0)}
                    >
                      {t('Raise the daily quick-check cap to {{amount}}', {
                        amount: formatUsd(estimate.raise_cap_to_usd, locale),
                      })}
                    </Button>
                    <span className='text-muted-foreground w-full text-xs'>
                      {t(
                        'The cap stays raised on the following days too, daily checks included, until you lower it under Budgets.'
                      )}
                    </span>
                  </>
                )}
            </AlertDescription>
          </Alert>
        )}
        {!daily && estimate.unknown_price_names > 0 && (
          <div className='flex items-start gap-2'>
            <Checkbox
              id={unknownId}
              checked={acceptUnknown}
              onCheckedChange={(checked) => setAcceptUnknown(checked === true)}
            />
            <Label htmlFor={unknownId} className='font-normal'>
              {t(
                '{{count}} names have no price estimate; I accept they may cost more (limited by the daily token cap)',
                {
                  count: formatNumber(estimate.unknown_price_names, locale),
                }
              )}
            </Label>
          </div>
        )}
      </div>
    )
  }

  const runnable =
    estimate != null && estimate.items.some((item) => item.skip === '')
  const canConfirm = daily
    ? estimate != null
    : runnable &&
      estimate.fits_today &&
      (estimate.unknown_price_names === 0 || acceptUnknown)

  return (
    <ConfirmDialog
      open
      onOpenChange={props.onOpenChange}
      title={
        daily
          ? t('Schedule daily quick checks automatically')
          : t('Quick check')
      }
      desc={t("Estimated at this site's prices")}
      // The alert dialog's default size caps the width at max-w-sm, which
      // clips the price column: widen it the way other wide confirms do.
      className='data-[size=default]:max-w-[calc(100%-2rem)] data-[size=default]:sm:max-w-3xl'
      disabled={!canConfirm || estimateQuery.isFetching}
      isLoading={starting || props.confirmDailyPending === true}
      handleConfirm={() => {
        if (!estimate) return
        if (daily) {
          props.onConfirmDaily?.()
          return
        }
        void start(estimate)
      }}
    >
      <div className='max-h-[60vh] space-y-3 overflow-y-auto'>
        {inTurns && (
          <Alert>
            <AlertDescription>
              {t(
                'One check takes at most {{max}} names: names {{from}} to {{to}} of {{count}} are estimated here. Once you confirm them, the next ones are estimated here.',
                {
                  count: formatNumber(selectedIds.length, locale),
                  max: formatNumber(QUICK_CHECK_START_MAX, locale),
                  from: formatNumber(startedCount + 1, locale),
                  to: formatNumber(startedCount + targetIds.length, locale),
                }
              )}
            </AlertDescription>
          </Alert>
        )}
        {!daily && (
          <div className='flex flex-wrap items-center gap-2 text-sm'>
            <Label htmlFor='fp-quick-set'>{t('Check set')}</Label>
            <NativeSelect
              id='fp-quick-set'
              value={checkSet}
              onChange={(event) =>
                setCheckSet(
                  event.target.value === 'standard' ? 'standard' : 'lite'
                )
              }
            >
              {Object.keys(QUICK_CHECK_SET_LABELS).map((set) => (
                <NativeSelectOption key={set} value={set}>
                  {codeLabel(t, QUICK_CHECK_SET_LABELS, set)}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
        )}
        {content}
      </div>
    </ConfirmDialog>
  )
}
