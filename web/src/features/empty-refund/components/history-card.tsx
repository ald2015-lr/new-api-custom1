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
import { History } from 'lucide-react'
import { useCallback, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { TitledCard } from '@/components/ui/titled-card'

import { listOwnRefunds } from '../api'
import { OWN_REFUNDS_QUERY_KEY } from '../constants'
import { useRefundColumns } from '../hooks/use-refund-columns'
import type { RefundRecord } from '../types'
import { RefundList } from './refund-list'
import { RefundLogsDialog } from './refund-logs-dialog'

/** The user's refunds, with the redemption codes the old site paid with. */
export function HistoryCard() {
  const { t } = useTranslation()
  const [detailsOf, setDetailsOf] = useState<number | null>(null)
  const actions = useCallback(
    (refund: RefundRecord) => (
      <Button
        variant='outline'
        size='sm'
        onClick={() => setDetailsOf(refund.id)}
      >
        {t('Details')}
      </Button>
    ),
    [t]
  )
  const columns = useRefundColumns({ actions })

  return (
    <TitledCard
      title={t('Refund history')}
      icon={<History />}
      iconTone='info'
      disableHoverEffect
    >
      <RefundList
        queryKey={[...OWN_REFUNDS_QUERY_KEY, 'history']}
        load={listOwnRefunds}
        pageSize={10}
        columns={columns}
        getRowId={(refund) => String(refund.id)}
      />
      <RefundLogsDialog
        refundId={detailsOf}
        onClose={() => setDetailsOf(null)}
      />
    </TitledCard>
  )
}
