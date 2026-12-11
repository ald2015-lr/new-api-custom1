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
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { Route as SectionRoute } from '@/routes/_authenticated/model-audit/$section'

import { PassiveAlarmsTable } from '../components/passive-alarms-table'
import { ADMIN, mockApi, ok, renderWithClient } from './fixtures'

afterEach(() => {
  vi.restoreAllMocks()
})

/** The alarms table under the real section route's id and search schema. */
function renderAlarms() {
  const root = createRootRoute()
  const layout = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const section = createRoute({
    getParentRoute: () => layout,
    path: 'model-audit/$section',
    validateSearch: SectionRoute.options.validateSearch,
    component: PassiveAlarmsTable,
  })
  const router = createRouter({
    routeTree: root.addChildren([layout.addChildren([section])]),
    history: createMemoryHistory({ initialEntries: ['/model-audit/alarms'] }),
  })
  return renderWithClient(<RouterProvider router={router as never} />)
}

describe('passive alarm filters', () => {
  it('filters a latency detector by the value alarms are stored with, metric included', async () => {
    const api = mockApi({
      get: {
        [`${ADMIN}/audit-targets`]: () => ok([]),
        [`${ADMIN}/passive/alarms`]: () =>
          ok({ page: 1, page_size: 20, total: 0, items: [] }),
      },
    })
    renderAlarms()
    const detector = await screen.findByRole('combobox', { name: 'Detector' })

    expect(
      screen.queryByRole('option', { name: 'Latency shift' })
    ).not.toBeInTheDocument()
    await userEvent.selectOptions(
      detector,
      screen.getByRole('option', {
        name: 'Latency shift (Time to first token)',
      })
    )

    await waitFor(() =>
      expect(api.get).toHaveBeenCalledWith(`${ADMIN}/passive/alarms`, {
        params: expect.objectContaining({ detector: 'latency_shift:ttft' }),
      })
    )
  })
})
