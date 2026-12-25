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
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'

import { listAnyRefundLogs, listOwnRefundLogs } from '../api'
import { ALL_REFUNDS_QUERY_KEY, OWN_REFUNDS_QUERY_KEY } from '../constants'
import { useRefundLogColumns } from '../hooks/use-refund-log-columns'
import type { RefundLog } from '../types'
import { RefundList } from './refund-list'

type RefundLogsDialogProps = {
  /** The refund whose requests are listed; null keeps the dialog closed. */
  refundId: number | null
  /** Reads any user's refund; without it only the user's own. */
  admin?: boolean
  onClose: () => void
}

/** The requests one refund paid. */
export function RefundLogsDialog(props: RefundLogsDialogProps) {
  const { t } = useTranslation()
  const columns = useRefundLogColumns<RefundLog>()
  const refundId = props.refundId
  const listLogs = props.admin ? listAnyRefundLogs : listOwnRefundLogs
  const scope = props.admin ? ALL_REFUNDS_QUERY_KEY : OWN_REFUNDS_QUERY_KEY

  return (
    <Dialog
      open={refundId !== null}
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={t('Refund Details')}
      contentClassName='sm:max-w-4xl'
    >
      {refundId !== null && (
        <RefundList
          key={refundId}
          queryKey={[...scope, 'logs', refundId]}
          load={(page, pageSize) => listLogs(refundId, page, pageSize)}
          pageSize={10}
          columns={columns}
          getRowKey={(_log, index) => index}
        />
      )}
    </Dialog>
  )
}
