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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useMemo, useState } from 'react'
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { SSRFSection } from '../ssrf-section'

type StoredPorts = Array<string | number>

function Fixture(props: { ports: StoredPorts }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  const defaultValues = useMemo(
    () => ({
      'fetch_setting.enable_ssrf_protection': true,
      'fetch_setting.allow_private_ip': false,
      'fetch_setting.domain_filter_mode': false,
      'fetch_setting.ip_filter_mode': false,
      'fetch_setting.domain_list': [],
      'fetch_setting.ip_list': [],
      'fetch_setting.allowed_ports': props.ports,
      'fetch_setting.apply_ip_filter_for_domain': true,
    }),
    [props.ports]
  )
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <SSRFSection defaultValues={defaultValues} />
      </SettingsPageProvider>
    </>
  )
}

function renderSection(ports: StoredPorts) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Fixture ports={ports} />
    </QueryClientProvider>
  )
  return screen.getByRole('textbox', { name: 'Allowed Ports' })
}

async function save() {
  await userEvent.click(
    screen.getByRole('button', { name: 'Save SSRF settings' })
  )
}

beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

afterEach(() => {
  vi.restoreAllMocks()
})

test.each([
  ['443', '["443"]'],
  ['80, 443 ,8000-9000,', '["80","443","8000-9000"]'],
  [' ', '[]'],
])('saves the allowed ports %j as the texts %s', async (typed, value) => {
  const input = renderSection(['80', '8080'])

  await userEvent.clear(input)
  await userEvent.type(input, typed)
  await save()

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'fetch_setting.allowed_ports',
    value,
  })
})

test.each([
  ['80,http', 'http'],
  ['443.5', '443.5'],
  ['0', '0'],
  ['65536', '65536'],
  ['9000-8000', '9000-8000'],
  ['8000-65536', '8000-65536'],
  ['80-90-100', '80-90-100'],
  ['8000-', '8000-'],
  ['80 443', '80 443'],
])(
  'the allowed ports %j are refused at the field and not saved',
  async (typed, refused) => {
    const input = renderSection(['80', '8080'])

    await userEvent.clear(input)
    await userEvent.type(input, typed)
    await save()

    expect(
      await screen.findByText(
        `"${refused}" is not a port or port range. Use numbers from 1 to 65535, such as 443 or 8000-9000.`
      )
    ).toBeVisible()
    expect(input).toHaveAttribute('aria-invalid', 'true')
    expect(api.put).not.toHaveBeenCalled()
  }
)

test('ports stored as numbers by an older page show as they are and leave nothing to save', async () => {
  const info = vi.spyOn(toast, 'info')
  const input = renderSection([443, 3000])
  expect(input).toHaveValue('443,3000')

  await save()

  await waitFor(() => expect(info).toHaveBeenCalledWith('No changes to save'))
  expect(api.put).not.toHaveBeenCalled()
})
