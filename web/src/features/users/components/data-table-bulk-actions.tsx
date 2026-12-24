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
import type { Table } from '@tanstack/react-table'
import { Power, PowerOff, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { DataTableBulkActions as BulkActionsToolbar } from '@/components/data-table'
import { Button } from '@/components/ui/button'
import type { AdminUserBatchAction } from '@/features/auth/secure-verification'

import { batchTargets } from '../lib'
import type { User } from '../types'
import { useUsers } from './users-provider'

interface DataTableBulkActionsProps {
  table: Table<User>
}

export function DataTableBulkActions(props: DataTableBulkActionsProps) {
  const { t } = useTranslation()
  const { setBatchRequest } = useUsers()
  const selected = props.table
    .getFilteredSelectedRowModel()
    .rows.map((row) => row.original)

  // The dialog keeps the users selected now, whatever the list shows by the
  // time the action is confirmed.
  const request = (action: AdminUserBatchAction) =>
    setBatchRequest({
      action,
      users: batchTargets(action, selected),
      onDone: () => props.table.resetRowSelection(),
    })

  return (
    <BulkActionsToolbar table={props.table} entityName={t('user')}>
      <Button
        variant='outline'
        size='sm'
        disabled={batchTargets('enable', selected).length === 0}
        onClick={() => request('enable')}
      >
        <Power aria-hidden />
        {t('Enable')}
      </Button>
      <Button
        variant='outline'
        size='sm'
        disabled={batchTargets('disable', selected).length === 0}
        onClick={() => request('disable')}
      >
        <PowerOff aria-hidden />
        {t('Disable')}
      </Button>
      <Button variant='destructive' size='sm' onClick={() => request('delete')}>
        <Trash2 aria-hidden />
        {t('Delete')}
      </Button>
    </BulkActionsToolbar>
  )
}
