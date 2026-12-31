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
import { QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import { toast } from 'sonner'
import { expect, it, vi } from 'vitest'

import { LogStatCards } from '@/features/dashboard/components/models/log-stat-cards'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'

it('says why the usage was refused instead of showing zeros', async () => {
  const reason = 'The time range cannot be longer than 30 days'
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: url.startsWith('/api/data/')
      ? { success: false, message: reason }
      : { success: true, data: {} },
  }))
  const toasted = vi.spyOn(toast, 'error').mockReturnValue('toast')
  const onDataUpdate = vi.fn()

  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <LogStatCards onDataUpdate={onDataUpdate} />
    </QueryClientProvider>
  )

  await waitFor(() => expect(onDataUpdate).toHaveBeenLastCalledWith([], false))
  const cards = screen.getAllByRole('group')
  expect(screen.getAllByText('--')).toHaveLength(cards.length)
  expect(toasted.mock.calls.map(([title]) => title)).toEqual([reason])
})
