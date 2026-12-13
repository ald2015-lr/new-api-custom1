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
import { getCoreRowModel, useReactTable } from '@tanstack/react-table'
import { render, screen } from '@testing-library/react'
import { expect, test } from 'vitest'

import { DataTablePage } from '../data-table-page'

const rows = [{ name: 'Row one' }]
const columns = [
  {
    accessorKey: 'name',
    header: 'Name',
    cell: (info: { getValue: () => unknown }) => String(info.getValue()),
  },
]

function Page(props: { beforeTable?: React.ReactNode }) {
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
  })
  return (
    <DataTablePage
      table={table}
      columns={columns}
      toolbar={<div>Toolbar</div>}
      beforeTable={props.beforeTable}
      afterTable={<div>After</div>}
    />
  )
}

test('content before the table renders between the toolbar and the table', () => {
  render(<Page beforeTable={<div role='status'>Banner</div>} />)

  const toolbar = screen.getByText('Toolbar')
  const banner = screen.getByRole('status')
  const table = screen.getByRole('table')
  expect(
    toolbar.compareDocumentPosition(banner) & Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  expect(
    banner.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  expect(screen.getByText('Row one')).toBeInTheDocument()
})

test('without content before the table the page keeps its toolbar, table and footer', () => {
  render(<Page />)

  expect(screen.queryByRole('status')).not.toBeInTheDocument()
  const toolbar = screen.getByText('Toolbar')
  const table = screen.getByRole('table')
  const after = screen.getByText('After')
  expect(toolbar.parentElement).toBe(after.parentElement)
  expect(
    toolbar.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
})
