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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { useState } from 'react'
import { I18nextProvider } from 'react-i18next'
import { beforeAll, expect, it } from 'vitest'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { SystemInfoSection } from '../system-info-section'

// As in the app: values are not HTML-escaped (React escapes them).
const testI18n = createInstance()

beforeAll(async () => {
  await testI18n.init({
    lng: 'en',
    resources: { en: { translation: {} } },
    nsSeparator: false,
    interpolation: { escapeValue: false },
  })
})

function Fixture(props: { serverAddress: string }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <SystemInfoSection
          defaultValues={{
            SystemName: 'New API',
            ServerAddress: props.serverAddress,
            TaskPublicAddress: '',
            Logo: '',
            Footer: '',
            About: '',
            HomePageContent: '',
            general_setting: { docs_link: '' },
            legal: { user_agreement: '', privacy_policy: '' },
          }}
        />
      </SettingsPageProvider>
    </>
  )
}

function renderSection(serverAddress: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => <Fixture serverAddress={serverAddress} />,
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(
    <I18nextProvider i18n={testI18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
}

const warning = (address: string) =>
  `This differs from the address you are using now (${window.location.origin}). Password reset emails, OAuth callbacks and passkeys use the server address, so links in emails will open ${address}.`

it('when the server address names another site, warns that emailed links open that site', async () => {
  renderSection('https://other-site.example')

  expect(
    await screen.findByText(warning('https://other-site.example'))
  ).toBeInTheDocument()
})

it.each([
  ['the address in use', () => window.location.origin],
  [
    'the address in use with a trailing slash',
    () => `${window.location.origin}/`,
  ],
  ['no address', () => ''],
  ['an address that is not a URL', () => 'not a url'],
])('when the server address is %s, shows no warning', async (_case, value) => {
  renderSection(value())

  expect(await screen.findByLabelText('Server Address')).toBeInTheDocument()
  expect(screen.queryByText(/This differs from the address/)).toBeNull()
})

it('when the administrator types another site, warns at once', async () => {
  const user = userEvent.setup()
  renderSection(window.location.origin)
  const input = await screen.findByLabelText('Server Address')

  await user.clear(input)
  await user.type(input, 'https://dazhouzi.example')

  expect(
    screen.getByText(warning('https://dazhouzi.example'))
  ).toBeInTheDocument()
})
