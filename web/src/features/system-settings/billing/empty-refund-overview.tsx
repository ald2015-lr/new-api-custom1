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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import {
  getRefundOverview,
  listAllRefunds,
  revokeRefund,
} from '@/features/empty-refund/api'
import { RefundList } from '@/features/empty-refund/components/refund-list'
import { RefundLogsDialog } from '@/features/empty-refund/components/refund-logs-dialog'
import { RefundUser } from '@/features/empty-refund/components/refund-user'
import {
  ALL_REFUNDS_QUERY_KEY,
  REVOKE_REFUND_KEY,
} from '@/features/empty-refund/constants'
import { useRefundColumns } from '@/features/empty-refund/hooks/use-refund-columns'
import type {
  RefundOverview,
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
import { useAuthStore } from '@/stores/auth-store'

/** Who got how much back, and the list to look into or take back a refund. */
export function EmptyRefundOverview() {
  const { t } = useTranslation()
  const overviewQuery = useQuery({
    queryKey: [...ALL_REFUNDS_QUERY_KEY, 'overview'],
    queryFn: getRefundOverview,
    // The section shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })

  return (
    <div className='flex flex-col gap-6 border-t pt-6'>
      <div className='flex flex-col gap-3'>
        <h4 className='text-sm font-medium'>{t('Refund overview')}</h4>
        {overviewQuery.isLoading && <Skeleton className='h-20 w-full' />}
        {overviewQuery.isError && (
          <ErrorState
            title={t('Failed to load refunds')}
            description={overviewQuery.error.message}
            onRetry={() => void overviewQuery.refetch()}
            className='min-h-32'
          />
        )}
        {overviewQuery.data && !overviewQuery.isError && (
          <RefundTotalsAndTopUsers overview={overviewQuery.data} />
        )}
      </div>
      <AllRefunds />
    </div>
  )
}

function RefundTotalsAndTopUsers(props: { overview: RefundOverview }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const totals = [
    { label: t('Refunded today'), value: props.overview.today },
    { label: t('Refunded in total'), value: props.overview.total },
  ]
  return (
    <>
      <dl className='grid gap-3 sm:grid-cols-2'>
        {totals.map((total) => (
          <div key={total.label} className='rounded-lg border px-3 py-2'>
            <dt className='text-muted-foreground text-xs'>{total.label}</dt>
            <dd>
              <div className='text-lg font-semibold tabular-nums'>
                {formatQuota(total.value.quota)}
              </div>
              <div className='text-muted-foreground text-xs'>
                {t('{{users}} users, {{requests}} requests', {
                  users: formatNumber(total.value.user_count, locale),
                  requests: formatNumber(total.value.log_count, locale),
                })}
              </div>
            </dd>
          </div>
        ))}
      </dl>
      {props.overview.top_users.length > 0 && (
        <>
          <h4 className='mt-3 text-sm font-medium'>
            {t('Users with the most refunds')}
          </h4>
          <StaticDataTable
            data={props.overview.top_users}
            getRowKey={(user) => user.user_id}
            columns={[
              {
                id: 'user',
                header: t('User'),
                cell: (user) => (
                  <RefundUser id={user.user_id} username={user.username} />
                ),
              },
              {
                id: 'requests',
                header: t('Requests'),
                className: 'text-right',
                cellClassName: 'text-right',
                cell: (user) => formatNumber(user.log_count, locale),
              },
              {
                id: 'amount',
                header: t('Amount'),
                className: 'text-right',
                cellClassName: 'text-right',
                cell: (user) => formatQuota(user.quota),
              },
            ]}
          />
        </>
      )}
    </>
  )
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

function AllRefunds() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  // The refund list needs billing:read, as the whole section does.
  const canWrite = holdsAdminPermission(
    useAuthStore((s) => s.auth.user),
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.WRITE
  )
  const [draft, setDraft] = useState('')
  const [keyword, setKeyword] = useState('')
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

  const handleSearch = (event: FormEvent) => {
    event.preventDefault()
    setKeyword(draft.trim())
  }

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
    <div className='flex flex-col gap-3'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <h4 className='text-sm font-medium'>{t('All refunds')}</h4>
        <form className='flex gap-2' onSubmit={handleSearch}>
          <Input
            aria-label={t('Username or user ID')}
            placeholder={t('Username or user ID')}
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
          />
          <Button type='submit' variant='outline'>
            {t('Search')}
          </Button>
        </form>
      </div>
      <RefundList
        key={keyword}
        queryKey={[...ALL_REFUNDS_QUERY_KEY, 'list', keyword]}
        load={(page, pageSize) => listAllRefunds(keyword, page, pageSize)}
        pageSize={20}
        columns={columns}
        getRowId={(refund) => String(refund.id)}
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
