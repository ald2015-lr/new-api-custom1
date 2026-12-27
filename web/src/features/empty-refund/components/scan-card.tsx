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
import { Search } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Spinner } from '@/components/ui/spinner'
import { TitledCard } from '@/components/ui/titled-card'
import { formatQuota } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import { createEmptyRefund, scanEmptyRefund } from '../api'
import { CREATE_REFUND_KEY, OWN_REFUNDS_QUERY_KEY } from '../constants'
import type { RefundScan } from '../types'
import { ScanResult } from './scan-result'

const DEFAULT_DAYS = 30
const PERIODS = [1, 7, 30, 90, 180]

/** Search the last days for requests without output, and refund them. */
export function ScanCard(props: { maxDays: number }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [chosenDays, setChosenDays] = useState(DEFAULT_DAYS)
  const [scan, setScan] = useState<RefundScan | null>(null)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const days = Math.min(chosenDays, props.maxDays)
  const periods = [
    ...PERIODS.filter((period) => period < props.maxDays),
    props.maxDays,
  ]

  // A search counts against a rate limit, so it runs on a click only, and a
  // failed one leaves the shown result.
  const search = useMutation({
    mutationFn: scanEmptyRefund,
    onSuccess: (result) => setScan(result),
    onError: (error) =>
      handleServerError(error, t('Failed to search your requests')),
  })

  const refund = useMutation({
    mutationKey: CREATE_REFUND_KEY,
    mutationFn: (confirmed: RefundScan) =>
      createEmptyRefund({
        since: confirmed.since,
        until: confirmed.until,
        expected_quota: confirmed.quota,
      }),
    onSuccess: (result) => {
      setConfirmOpen(false)
      setScan(result.scan)
      if (result.refund) {
        toast.success(
          t('Refunded {{amount}} to your balance', {
            amount: formatQuota(result.refund.quota),
          })
        )
        return
      }
      // Nothing was refunded: the user has to confirm the new sum.
      toast.warning(
        t('The amount changed since your search. Check it and confirm again.')
      )
    },
    onError: (error) => handleServerError(error, t('Failed to refund')),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: OWN_REFUNDS_QUERY_KEY })
    },
  })

  const handleConfirm = (confirmed: RefundScan) => {
    // The second click of a double click can come before the button is disabled.
    if (queryClient.isMutating({ mutationKey: CREATE_REFUND_KEY })) return
    refund.mutate(confirmed)
  }

  return (
    <TitledCard
      title={t('Find requests to refund')}
      icon={<Search />}
      disableHoverEffect
      action={
        <div className='flex flex-wrap items-center gap-2'>
          <NativeSelect
            aria-label={t('Period')}
            value={days}
            disabled={search.isPending}
            onChange={(event) => {
              setChosenDays(Number(event.target.value))
              setScan(null)
            }}
          >
            {periods.map((period) => (
              <NativeSelectOption key={period} value={period}>
                {t('Last {{days}} days', { days: period })}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          <Button
            onClick={() => search.mutate(days)}
            disabled={search.isPending}
          >
            <Search data-icon='inline-start' />
            {t('Search')}
          </Button>
        </div>
      }
    >
      {search.isPending && (
        <p
          role='status'
          className='text-muted-foreground flex items-center gap-2 text-sm'
        >
          <Spinner aria-hidden='true' />
          {t('Searching your requests...')}
        </p>
      )}
      {!search.isPending && !scan && (
        <p className='text-muted-foreground text-sm'>
          {t('Choose a period and search for requests without output.')}
        </p>
      )}
      {!search.isPending && scan && (
        <ScanResult scan={scan} onRefund={() => setConfirmOpen(true)} />
      )}
      {scan && (
        <ConfirmDialog
          open={confirmOpen}
          onOpenChange={(open) => {
            if (!refund.isPending) setConfirmOpen(open)
          }}
          title={t('Refund {{amount}} to your balance?', {
            amount: formatQuota(scan.quota),
          })}
          desc={t(
            '{{count}} requests without output will be refunded. Each request can be refunded only once.',
            { count: scan.count }
          )}
          confirmText={t('Refund {{amount}}', {
            amount: formatQuota(scan.quota),
          })}
          isLoading={refund.isPending}
          handleConfirm={() => handleConfirm(scan)}
        />
      )}
    </TitledCard>
  )
}
