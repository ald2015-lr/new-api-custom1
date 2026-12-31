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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'

import type { User } from '../../types'
import { useUsersColumns } from '../users-columns'

function listedUser(
  id: number,
  username: string,
  extra: Partial<User> = {}
): User {
  return {
    id,
    username,
    display_name: '',
    role: 1,
    status: 1,
    quota: 0,
    used_quota: 0,
    request_count: 0,
    group: 'default',
    ...extra,
  }
}

function StatusTable(props: { users: User[] }) {
  const columns = useUsersColumns().filter((column) =>
    ['username', 'status'].includes(
      'accessorKey' in column ? String(column.accessorKey) : ''
    )
  )
  const table = useReactTable({
    columns,
    data: props.users,
    getCoreRowModel: getCoreRowModel(),
  })
  return (
    <table>
      <tbody>
        {table.getRowModel().rows.map((row) => (
          <tr key={row.id}>
            {row.getVisibleCells().map((cell) => (
              <td key={cell.id}>
                {flexRender(cell.column.columnDef.cell, cell.getContext())}
              </td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function renderStatus(users: User[]) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TooltipProvider>
        <StatusTable users={users} />
      </TooltipProvider>
    </QueryClientProvider>
  )
}

it('marks a restricted user and gives the counts in the tooltip', async () => {
  const user = userEvent.setup()
  renderStatus([
    listedUser(2, 'restricted-user', {
      access_restrictions: {
        denied_groups: ['vip'],
        denied_models: ['claude', 'gpt-4*'],
      },
    }),
  ])

  const row = screen.getByRole('row', { name: /restricted-user/ })
  await user.hover(within(row).getByText('Restricted'))

  expect(
    await screen.findByText('Denied groups: 1, denied model rules: 2')
  ).toBeInTheDocument()
})

it.each([
  ['empty lists', { denied_groups: [], denied_models: [] }],
  ['no restrictions field', undefined],
])('shows no restricted badge for a user with %s', (_case, restrictions) => {
  renderStatus([
    listedUser(3, 'free-user', { access_restrictions: restrictions }),
  ])

  const row = screen.getByRole('row', { name: /free-user/ })
  expect(within(row).getByText('Enabled')).toBeInTheDocument()
  expect(within(row).queryByText('Restricted')).not.toBeInTheDocument()
})
