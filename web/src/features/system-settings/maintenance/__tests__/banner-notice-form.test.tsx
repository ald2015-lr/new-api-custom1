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
import { toast } from 'sonner'
import { beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import {
  BannerNoticeForm,
  type BannerNoticeSettings,
} from '../banner-notice-form'

const CONTENT = 'console_setting.banner_content'
const ENABLED = 'console_setting.banner_enabled'

function form(saved: BannerNoticeSettings, readOnly = false) {
  return (
    <SettingsPageProvider actionsContainer={null} readOnly={readOnly}>
      <BannerNoticeForm {...saved} />
    </SettingsPageProvider>
  )
}

function renderForm(saved: BannerNoticeSettings, readOnly = false) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  return render(form(saved, readOnly), {
    wrapper: (props) => (
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    ),
  })
}

const text = () => screen.getByRole('textbox', { name: 'Banner text' })
const toggle = () => screen.getByRole('switch', { name: 'Show the banner' })
const save = () => screen.getByRole('button', { name: 'Save banner' })

/** The options saved so far, in order. */
function saved() {
  return vi.mocked(api.put).mock.calls.map(([, body]) => {
    const { key, value } = body as { key: string; value: unknown }
    return [key, value]
  })
}

beforeEach(() => {
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

test('one save turns the banner on with its trimmed text, the text first', async () => {
  const user = userEvent.setup()
  renderForm({ enabled: false, content: '' })

  await user.type(text(), ' Maintenance tonight ')
  await user.click(toggle())
  expect(saved()).toEqual([])
  await user.click(save())

  await waitFor(() =>
    expect(saved()).toEqual([
      [CONTENT, 'Maintenance tonight'],
      [ENABLED, true],
    ])
  )
  await waitFor(() => expect(text()).toHaveValue('Maintenance tonight'))
})

test('turning the banner off while changing the text takes it down before the text changes', async () => {
  const user = userEvent.setup()
  renderForm({ enabled: true, content: 'Old' })

  await user.click(toggle())
  await user.clear(text())
  await user.click(save())

  await waitFor(() =>
    expect(saved()).toEqual([
      [ENABLED, false],
      [CONTENT, ''],
    ])
  )
})

test('turning the banner on with a blank text is refused at the text field', async () => {
  const user = userEvent.setup()
  renderForm({ enabled: false, content: '' })

  await user.type(text(), '  ')
  await user.click(toggle())
  await user.click(save())

  expect(
    await screen.findByText(
      'Enter the text of the banner, or turn the banner off'
    )
  ).toBeVisible()
  expect(text()).toHaveAttribute('aria-invalid', 'true')
  expect(saved()).toEqual([])
})

test('the counter counts like the server, and one character too many is refused', async () => {
  const user = userEvent.setup()
  renderForm({ enabled: true, content: 'Old' })
  await user.clear(text())
  await user.click(text())
  // An emoji is two characters.
  await user.paste('😀'.repeat(250))
  expect(screen.getByText('500 / 500')).toBeVisible()

  await user.paste('a')
  await user.click(save())

  expect(screen.getByText('501 / 500')).toBeVisible()
  expect(
    await screen.findByText('The banner notice cannot exceed 500 characters')
  ).toBeVisible()
  expect(saved()).toEqual([])
})

test('a refetch between the two requests of a save does not undo the switch', async () => {
  const user = userEvent.setup()
  let finishSecond = () => {}
  vi.mocked(api.put)
    .mockResolvedValueOnce({ data: { success: true } })
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishSecond = () => resolve({ data: { success: true } })
        })
    )
  const view = renderForm({ enabled: false, content: '' })
  await user.type(text(), 'New')
  await user.click(toggle())
  await user.click(save())
  await waitFor(() => expect(saved()).toHaveLength(2))

  view.rerender(form({ enabled: false, content: 'New' }))
  expect(toggle()).toBeChecked()
  finishSecond()
  await waitFor(() => expect(save()).toBeEnabled())

  expect(toggle()).toBeChecked()
  expect(text()).toHaveValue('New')
})

test('a failed save reports the reason and keeps what was typed', async () => {
  const user = userEvent.setup()
  const error = vi.spyOn(toast, 'error')
  vi.mocked(api.put).mockResolvedValue({
    data: { success: false, message: 'Database is locked' },
  })
  renderForm({ enabled: true, content: 'Old' })
  await user.type(text(), ' and new')

  await user.click(save())

  await waitFor(() => expect(error).toHaveBeenCalledWith('Database is locked'))
  expect(text()).toHaveValue('Old and new')
})

test('saving without a change sends nothing', async () => {
  const user = userEvent.setup()
  const info = vi.spyOn(toast, 'info')
  renderForm({ enabled: true, content: 'Old' })

  await user.click(save())

  await waitFor(() => expect(info).toHaveBeenCalledWith('No changes to save'))
  expect(saved()).toEqual([])
})

test('read-only mode shows the banner settings without a way to change them', () => {
  renderForm({ enabled: true, content: 'Old' }, true)

  expect(text()).toHaveAttribute('readonly')
  expect(toggle()).toHaveAttribute('aria-disabled', 'true')
  expect(save()).toBeDisabled()
})
