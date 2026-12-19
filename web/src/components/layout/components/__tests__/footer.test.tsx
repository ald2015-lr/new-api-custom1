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
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { Footer } from '../footer'

afterEach(() => {
  cleanup()
  useSystemConfigStore.getState().setConfig({ footerHtml: undefined })
  delete (window as { x?: unknown }).x
  localStorage.clear()
})

/** Renders the home page footer with `footerHtml` as the site's footer. */
async function renderFooter(footerHtml: string) {
  useSystemConfigStore.getState().setConfig({ footerHtml })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  client.setQueryData(STATUS_QUERY_KEY, {})
  const router = createRouter({
    routeTree: createRootRoute({ component: () => <Footer /> }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return screen.findByRole('contentinfo')
}

// Administrators can edit the footer, and it renders on the home page that
// root opens too, so it must never run script.
describe('custom footer HTML', () => {
  const footer =
    '<a href="/x">x</a><img src=x onerror="alert(1)"><script>window.x=1</script>'

  it('keeps a link with its address', async () => {
    await renderFooter(footer)

    expect(await screen.findByRole('link', { name: 'x' })).toHaveAttribute(
      'href',
      '/x'
    )
  })

  it('drops the event handler of an image', async () => {
    const contentinfo = await renderFooter(footer)

    const image = contentinfo.querySelector('img[src="x"]')
    expect(image).not.toBeNull()
    expect(image).not.toHaveAttribute('onerror')
  })

  it('drops a script element without running it', async () => {
    const contentinfo = await renderFooter(footer)

    expect(contentinfo.querySelector('script')).toBeNull()
    expect((window as { x?: unknown }).x).toBeUndefined()
  })
})
