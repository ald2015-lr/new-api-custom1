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
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'

import type { StaticDataTableColumn } from '@/components/data-table'

import { PagedNameTable } from '../components/paged-name-table'

type Row = { id: number; name: string }

const COLUMNS: StaticDataTableColumn<Row>[] = [
  { id: 'name', header: 'Site name', cell: (row) => row.name },
]

function rowsOf(count: number): Row[] {
  return Array.from({ length: count }, (_, i) => ({
    id: i + 1,
    name: `name-${String(i + 1).padStart(2, '0')}`,
  }))
}

function table(rows: Row[]) {
  return (
    <PagedNameTable
      columns={COLUMNS}
      rows={rows}
      getRowKey={(row) => row.id}
      searchText={(row) => row.name}
      emptyContent='No site name is audited yet'
    />
  )
}

function shownNames() {
  const body = document.querySelector('tbody') as HTMLElement
  return within(body)
    .getAllByRole('row')
    .map((row) => row.textContent)
}

describe('paged site-name table', () => {
  it('shows twenty names a page and the next twenty on request', async () => {
    render(table(rowsOf(45)))

    expect(shownNames()).toHaveLength(20)
    expect(shownNames()[0]).toBe('name-01')
    await userEvent.click(
      screen.getAllByRole('button', { name: 'Go to next page' })[0]
    )

    expect(shownNames()[0]).toBe('name-21')
    expect(shownNames()).toHaveLength(20)
  })

  it('filters by the search and starts again on the first page', async () => {
    render(table(rowsOf(45)))
    await userEvent.click(
      screen.getAllByRole('button', { name: 'Go to next page' })[0]
    )

    await userEvent.type(
      screen.getByRole('searchbox', { name: 'Search names or models' }),
      'name-4'
    )

    expect(shownNames()).toEqual([
      'name-40',
      'name-41',
      'name-42',
      'name-43',
      'name-44',
      'name-45',
    ])
  })

  it('says that no name matches a search that finds none', async () => {
    render(table(rowsOf(45)))

    await userEvent.type(
      screen.getByRole('searchbox', { name: 'Search names or models' }),
      'zzz'
    )

    expect(screen.getByText('No matching names')).toBeVisible()
  })

  it('shows neither a search nor a pager for a short list', () => {
    render(table(rowsOf(8)))

    expect(shownNames()).toHaveLength(8)
    expect(screen.queryByRole('searchbox')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Go to next page' })
    ).not.toBeInTheDocument()
  })

  it('keeps the page when the names refresh and moves back when it runs out', async () => {
    const { rerender } = render(table(rowsOf(45)))
    await userEvent.click(
      screen.getAllByRole('button', { name: 'Go to next page' })[0]
    )

    rerender(table(rowsOf(45)))
    expect(shownNames()[0]).toBe('name-21')

    rerender(table(rowsOf(15)))
    expect(await screen.findByText('name-01')).toBeVisible()
  })
})
