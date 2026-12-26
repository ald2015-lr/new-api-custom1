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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { X } from 'lucide-react'
import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from '@/components/ui/input-group'
import { listAllRefunds, revokeRefund } from '@/features/empty-refund/api'
import { RefundList } from '@/features/empty-refund/components/refund-list'
import { RefundLogsDialog } from '@/features/empty-refund/components/refund-logs-dialog'
import {
  RefundPeriodSwitch,
  RefundSwitch,
} from '@/features/empty-refund/components/refund-switch'
import {
  ALL_REFUNDS_QUERY_KEY,
  REVOKE_REFUND_KEY,
} from '@/features/empty-refund/constants'
import { useRefundColumns } from '@/features/empty-refund/hooks/use-refund-columns'
import type {
  AllRefundsPage,
  RefundFilter,
  RefundRecord,
} from '@/features/empty-refund/types'
import { toIntlLocale } from '@/i18n/languages'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { formatNumber, formatQuota } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'

type EmptyRefundListProps = {
  /** Refunds of the old refund site were imported. */
  hasImported: boolean
  /** The text in the search box; `filter` holds what was searched for. */
  search: string
  onSearchChange: (search: string) => void
  filter: RefundFilter
  onFilterChange: (filter: RefundFilter) => void
  /** Counts the users picked elsewhere: each brings this list into view. */
  picks: number
}

/**
 * A refund that can still be taken back: the money of an imported one is in
 * its redemption code, so only until somebody redeems it.
 */
function canTakeBack(refund: RefundRecord): boolean {
  return (
    refund.status === 'granted' &&
    (!refund.imported || refund.code_usable === true)
  )
}

/** The refunds of everyone, to look into or take back. */
export function EmptyRefundList(props: EmptyRefundListProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  // The refund list needs billing:read, as the whole section does.
  const canWrite = holdsAdminPermission(
    useAuthStore((s) => s.auth.user),
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.WRITE
  )
  const [detailsOf, setDetailsOf] = useState<number | null>(null)
  const [takeBack, setTakeBack] = useState<RefundRecord | null>(null)
  const [confirmOpen, setConfirmOpen] = useState(false)

  const revoke = useMutation({
    mutationKey: REVOKE_REFUND_KEY,
    mutationFn: revokeRefund,
    onSuccess: () => {
      setConfirmOpen(false)
      toast.success(t('The refund was taken back'))
    },
    onError: (error) =>
      handleServerError(error, t('Failed to take back the refund')),
    // Also after a refusal: somebody else may have been faster.
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: ALL_REFUNDS_QUERY_KEY })
    },
  })

  const actions = useCallback(
    (refund: RefundRecord) => (
      <>
        <Button
          id={`refund-details-${refund.id}`}
          variant='outline'
          size='sm'
          onClick={() => setDetailsOf(refund.id)}
        >
          {t('Details')}
        </Button>
        {canWrite && canTakeBack(refund) && (
          <Button
            variant='destructive'
            size='sm'
            onClick={() => {
              setTakeBack(refund)
              setConfirmOpen(true)
            }}
          >
            {t('Take back')}
          </Button>
        )}
      </>
    ),
    [t, canWrite]
  )
  const columns = useRefundColumns({ showUser: true, actions })

  const handleTakeBack = (refundId: number) => {
    // The second click of a double click can come before the button is disabled.
    if (queryClient.isMutating({ mutationKey: REVOKE_REFUND_KEY })) return
    revoke.mutate(refundId)
  }

  const { filter, onFilterChange, picks } = props
  const headingRef = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    if (picks === 0) return
    headingRef.current?.scrollIntoView({ block: 'start' })
    headingRef.current?.focus({ preventScroll: true })
  }, [picks])

  const applySearch = (keyword: string) =>
    onFilterChange({ source: filter.source, days: filter.days, keyword })

  const handleSearch = (event: FormEvent) => {
    event.preventDefault()
    applySearch(props.search.trim())
  }

  const clearSearch = () => {
    props.onSearchChange('')
    applySearch('')
  }

  const isFiltered = Boolean(
    filter.keyword || filter.userId || filter.source || filter.days
  )

  // `takeBack` stays set while the dialog closes, so its text stays too.
  let takeBackText = ''
  if (takeBack) {
    const params = {
      user: takeBack.username || takeBack.user_id,
      amount: formatQuota(takeBack.quota),
    }
    takeBackText = takeBack.imported
      ? t(
          'The unredeemed code of {{user}} over {{amount}} is disabled. These requests cannot be refunded again.',
          params
        )
      : t(
          '{{amount}} is deducted from the balance of {{user}}, which can become negative. These requests cannot be refunded again.',
          params
        )
  }

  return (
    // After a pick there is room below the heading, so it reaches the top of
    // the screen before the refunds are loaded.
    <div className={cn('flex flex-col gap-3', picks > 0 && 'min-h-svh')}>
      <h4
        ref={headingRef}
        tabIndex={-1}
        className='scroll-mt-4 text-sm font-medium outline-none'
      >
        {t('All refunds')}
      </h4>
      <div className='flex flex-wrap items-center gap-2'>
        {props.hasImported && (
          <RefundSwitch
            label={t('Refunded by')}
            options={[
              { value: 'all', label: t('All') },
              { value: 'site', label: t('This site') },
              { value: 'imported', label: t('Old system') },
            ]}
            value={filter.source ?? 'all'}
            onValueChange={(value) =>
              onFilterChange({
                ...filter,
                source: value === 'all' ? undefined : value,
                // The old system's refunds have no period to choose.
                days: value === 'imported' ? undefined : filter.days,
              })
            }
          />
        )}
        {filter.source !== 'imported' && (
          <RefundPeriodSwitch
            days={filter.days}
            onDaysChange={(days) => onFilterChange({ ...filter, days })}
          />
        )}
        <form
          className='flex gap-2 max-sm:w-full sm:ms-auto'
          onSubmit={handleSearch}
        >
          <InputGroup>
            <InputGroupInput
              aria-label={t('Username or user ID')}
              placeholder={t('Username or user ID')}
              value={props.search}
              onChange={(event) => props.onSearchChange(event.target.value)}
            />
            {props.search !== '' && (
              <InputGroupAddon align='inline-end'>
                <InputGroupButton
                  size='icon-xs'
                  aria-label={t('Clear search')}
                  onClick={clearSearch}
                >
                  <X aria-hidden='true' />
                </InputGroupButton>
              </InputGroupAddon>
            )}
          </InputGroup>
          <Button type='submit' variant='outline'>
            {t('Search')}
          </Button>
        </form>
      </div>
      <RefundList<RefundRecord, AllRefundsPage>
        key={JSON.stringify(filter)}
        queryKey={[...ALL_REFUNDS_QUERY_KEY, 'list', filter]}
        load={(page, pageSize) => listAllRefunds(filter, page, pageSize)}
        pageSize={20}
        columns={columns}
        getRowId={(refund) => String(refund.id)}
        summary={(page) => <RefundSums sums={page.sums} />}
        emptyTitle={isFiltered ? t('No matching refunds') : undefined}
      />
      <RefundLogsDialog
        admin
        refundId={detailsOf}
        onClose={() => setDetailsOf(null)}
      />
      {takeBack && (
        <ConfirmDialog
          open={confirmOpen}
          onOpenChange={(open) => {
            if (!revoke.isPending) setConfirmOpen(open)
          }}
          title={t('Take back this refund?')}
          desc={takeBackText}
          confirmText={t('Take back')}
          destructive
          isLoading={revoke.isPending}
          // The button that opened the dialog goes once the refund is taken back.
          finalFocus={() =>
            revoke.variables !== takeBack.id ||
            document.querySelector<HTMLElement>(
              `#refund-details-${takeBack.id}`
            )
          }
          handleConfirm={() => handleTakeBack(takeBack.id)}
        />
      )}
    </div>
  )
}

/** Adds up the whole list, not only the page shown. */
function RefundSums(props: { sums: AllRefundsPage['sums'] }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { site, imported, revoked } = props.sums
  return (
    <div
      role='status'
      className='bg-muted/50 flex flex-col gap-1 rounded-lg px-3 py-2 text-sm'
    >
      <p className='font-medium'>
        {t('{{refunds}} refunds, {{requests}} requests, {{amount}} in total', {
          refunds: formatNumber(
            site.refund_count + imported.refund_count,
            locale
          ),
          requests: formatNumber(site.log_count + imported.log_count, locale),
          amount: formatQuota(site.quota + imported.quota),
        })}
      </p>
      {imported.refund_count > 0 && (
        <p className='text-muted-foreground text-xs'>
          {t(
            'This site: {{site}}. Old refund system: {{imported}} (imported records, not paid again).',
            {
              site: formatQuota(site.quota),
              imported: formatQuota(imported.quota),
            }
          )}
        </p>
      )}
      {revoked.refund_count > 0 && (
        <p className='text-muted-foreground text-xs'>
          {t(
            'Not counted: {{refunds}} refunds taken back, {{requests}} requests, {{amount}}',
            {
              refunds: formatNumber(revoked.refund_count, locale),
              requests: formatNumber(revoked.log_count, locale),
              amount: formatQuota(revoked.quota),
            }
          )}
        </p>
      )}
    </div>
  )
}
