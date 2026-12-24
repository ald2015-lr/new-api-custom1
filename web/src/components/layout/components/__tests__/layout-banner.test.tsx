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
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { AuthLayout } from '@/features/auth/auth-layout'
import { api } from '@/lib/api'
import { STATUS_QUERY_KEY, STATUS_STORAGE_KEY } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

import { AuthenticatedLayout } from '../authenticated-layout'
import { PublicLayout } from '../public-layout'

// The console's own header and sidebar need providers and requests that have
// nothing to do with where the banner goes.
vi.mock('../app-header', () => ({ AppHeader: () => <header>header</header> }))
vi.mock('../app-sidebar', () => ({ AppSidebar: () => <nav>sidebar</nav> }))
vi.mock('@/components/command-menu', () => ({ CommandMenu: () => null }))

let client: QueryClient

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/notice') return { data: { success: true, data: '' } }
    // The status never answers, unless a test puts it in the cache.
    return new Promise(() => {})
  })
  useAuthStore.getState().auth.setUser({ id: 1, username: 'u', role: 1 })
})

afterEach(() => {
  client.clear()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
})

async function renderLayout(layout: ReactNode) {
  const router = createRouter({
    routeTree: createRootRoute({ component: () => layout }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

function banner() {
  return screen.queryByRole('region', { name: 'Announcement' })
}

const PAGE = <p>page content</p>
const LAYOUTS: [string, ReactNode][] = [
  ['console', <AuthenticatedLayout key='1'>{PAGE}</AuthenticatedLayout>],
  ['public', <PublicLayout key='2'>{PAGE}</PublicLayout>],
  [
    'custom public',
    <PublicLayout key='3' showMainContainer={false} customPage>
      {PAGE}
    </PublicLayout>,
  ],
  ['sign-in', <AuthLayout key='4'>{PAGE}</AuthLayout>],
]

test.each(LAYOUTS)(
  'the %s layout shows the banner above its content and follows the status',
  async (_name, layout) => {
    client.setQueryData(STATUS_QUERY_KEY, { banner: 'Maintenance tonight' })
    await renderLayout(layout)

    expect(banner()).toHaveTextContent('Maintenance tonight')
    expect(
      banner()?.compareDocumentPosition(screen.getByText('page content'))
    ).toBe(Node.DOCUMENT_POSITION_FOLLOWING)

    client.setQueryData(STATUS_QUERY_KEY, { banner: 'Maintenance is over' })
    await waitFor(() =>
      expect(banner()).toHaveTextContent('Maintenance is over')
    )

    client.setQueryData(STATUS_QUERY_KEY, { system_name: 'Demo' })
    await waitFor(() => expect(banner()).toBeNull())
  }
)

test('the first render has the banner of the last visit before the status answers', async () => {
  localStorage.setItem(
    STATUS_STORAGE_KEY,
    JSON.stringify({ banner: 'Maintenance tonight' })
  )

  await renderLayout(<PublicLayout>{PAGE}</PublicLayout>)

  expect(banner()).toHaveTextContent('Maintenance tonight')
})

test('the banner of the last visit stays while the status fails, until one has answered', async () => {
  localStorage.setItem(
    STATUS_STORAGE_KEY,
    JSON.stringify({ banner: 'Maintenance tonight' })
  )
  vi.spyOn(api, 'get').mockRejectedValue(new Error('Too many requests'))

  await renderLayout(<PublicLayout>{PAGE}</PublicLayout>)
  await waitFor(() =>
    expect(client.getQueryState(STATUS_QUERY_KEY)?.status).toBe('error')
  )
  expect(banner()).toHaveTextContent('Maintenance tonight')

  client.setQueryData(STATUS_QUERY_KEY, { system_name: 'Demo' })
  await waitFor(() => expect(banner()).toBeNull())
})
