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
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { LogSettingsSection } from '../log-settings-section'

function Fixture(props: { rejectTexts?: string }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <LogSettingsSection
          defaultValues={{
            LogConsumeEnabled: true,
            LogResponseModelEnabled: false,
            UserIpRecordEnabled: true,
            UserIpRecordDays: 90,
            'log_setting.user_export_enabled': true,
            'log_setting.max_range_days': 30,
            'log_setting.reject_texts': props.rejectTexts ?? '{}',
            'system_task_setting.retention_days': 30,
          }}
        />
      </SettingsPageProvider>
    </>
  )
}

async function renderSettings(rejectTexts?: string) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Fixture rejectTexts={rejectTexts} />
    </QueryClientProvider>
  )
  return screen.findByRole('spinbutton', {
    name: 'Longest log time range (days)',
  })
}

beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/performance/logs'
          ? { enabled: true, log_dir: '/var/log/new-api', file_count: 3 }
          : null,
    },
  }))
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
})

test('the page shows the log modules in order, each with its own controls', async () => {
  await renderSettings()

  expect(
    screen.getAllByRole('heading', { level: 4 }).map((h) => h.textContent)
  ).toEqual([
    'Log recording',
    'API call addresses',
    'Log search and export',
    'Messages users see when there is no output',
    'System task records',
    'Clean history logs',
    'Server Log Management',
  ])
  const recording = screen.getByRole('group', { name: 'Log recording' })
  expect(within(recording).getAllByRole('switch')).toHaveLength(2)
  expect(
    within(recording).getByRole('switch', { name: 'Record quota usage' })
  ).toBeVisible()
  expect(
    within(recording).getByRole('switch', {
      name: 'Show response model in usage logs',
    })
  ).toBeVisible()
  const search = screen.getByRole('group', { name: 'Log search and export' })
  expect(
    within(search).getByRole('switch', { name: 'Allow users to export logs' })
  ).toBeVisible()
  expect(
    within(search).getByRole('spinbutton', {
      name: 'Longest log time range (days)',
    })
  ).toBeVisible()
  const tasks = screen.getByRole('group', { name: 'System task records' })
  expect(
    within(tasks).getByRole('spinbutton', {
      name: 'Keep finished tasks for (days)',
    })
  ).toHaveValue(30)
  const cleanup = screen.getByRole('group', { name: 'Clean history logs' })
  expect(
    within(cleanup).getByRole('button', { name: 'Clean logs' })
  ).toBeVisible()
  const server = screen.getByRole('group', { name: 'Server Log Management' })
  expect(
    await within(server).findByRole('button', { name: 'Clean Up Log Files' })
  ).toBeVisible()
})

afterEach(() => {
  useAuthStore.setState(useAuthStore.getInitialState(), true)
})

test('an admin without Recharge users and manage plans gets no history log cleanup', async () => {
  // A deputy admin: operations, but never billing:write, which the cleanup
  // needs because it also deletes top-up records.
  useAuthStore.getState().auth.setUser({
    id: 7,
    username: 'deputy',
    role: ROLE.ADMIN,
    admin_role: 'deputy',
    permissions: {
      admin_permissions: {
        option: { read: true, write: true },
        ops: { read: true, write: true },
        billing: { read: false, write: false },
      },
    },
  })
  await renderSettings()

  expect(
    screen.queryByRole('group', { name: 'Clean history logs' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Clean logs' })
  ).not.toBeInTheDocument()
  expect(
    screen.getByRole('group', { name: 'Server Log Management' })
  ).toBeVisible()
})

test('an admin without Operations: Edit sees the server log files without the cleanup', async () => {
  useAuthStore.getState().auth.setUser({
    id: 5,
    username: 'viewer',
    role: ROLE.ADMIN,
    permissions: {
      admin_permissions: {
        option: { read: true, write: true },
        ops: { read: true, write: false },
        billing: { read: true, write: true },
      },
    },
  })
  await renderSettings()
  const server = screen.getByRole('group', { name: 'Server Log Management' })

  expect(
    await within(server).findByText('Total Log Size', { exact: false })
  ).toBeVisible()
  expect(
    within(server).queryByRole('button', { name: 'Clean Up Log Files' })
  ).toBeNull()
  expect(
    screen.queryByRole('group', { name: 'Clean history logs' })
  ).not.toBeInTheDocument()
})

test('root saves the recording of addresses and its days with one request', async () => {
  const user = userEvent.setup()
  await renderSettings()
  const addresses = within(
    screen.getByRole('group', { name: 'API call addresses' })
  )
  const recording = addresses.getByRole('switch', {
    name: 'Record the IP address of every API call',
  })
  const days = addresses.getByRole('spinbutton', {
    name: 'Keep the address list for (days)',
  })
  expect(recording).toBeChecked()
  expect(days).toHaveValue(90)

  await user.click(recording)
  fireEvent.change(days, { target: { value: '30' } })
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    options: [
      { key: 'UserIpRecordEnabled', value: false },
      { key: 'UserIpRecordDays', value: 30 },
    ],
  })
})

test.each(['0', '366', '1.5'])(
  'keeping addresses for %s days shows a field error and is not saved',
  async (value) => {
    const user = userEvent.setup()
    await renderSettings()
    fireEvent.change(
      screen.getByRole('spinbutton', {
        name: 'Keep the address list for (days)',
      }),
      { target: { value } }
    )
    await user.click(screen.getByRole('button', { name: 'Save log settings' }))

    expect(
      await screen.findByText(
        'The days to keep IP addresses must be a whole number between 1 and 365'
      )
    ).toBeVisible()
    expect(api.put).not.toHaveBeenCalled()
  }
)

test('an administrator who may change every setting is told nothing about the addresses', async () => {
  useAuthStore.getState().auth.setUser({
    id: 6,
    username: 'admin',
    role: ROLE.ADMIN,
    permissions: {
      admin_permissions: {
        option: { read: true, write: true },
        ops: { read: true, write: true },
        billing: { read: true, write: true },
      },
    },
  })
  await renderSettings()

  expect(
    screen.getByRole('group', { name: 'Clean history logs' })
  ).toBeVisible()
  expect(
    screen.queryByRole('group', { name: 'API call addresses' })
  ).not.toBeInTheDocument()
  expect(document.body).not.toHaveTextContent(/address/i)
})

test('confirming a history cleanup starts the task and shows its progress in that module', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        task_id: 'systask_1',
        status: 'running',
        state: { total: 40, processed: 10, progress: 25, remaining: 30 },
      },
    },
  })
  await renderSettings()
  const cleanup = screen.getByRole('group', { name: 'Clean history logs' })

  await user.click(within(cleanup).getByRole('button', { name: 'Clean logs' }))
  await user.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Delete logs',
    })
  )

  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith(
      '/api/system-task/log-cleanup',
      null,
      { params: { target_timestamp: expect.any(Number) } }
    )
  )
  expect(
    await within(cleanup).findByText('10 of 40 log entries processed.')
  ).toBeVisible()
  expect(
    within(cleanup).getByRole('button', { name: 'Cleaning...' })
  ).toBeDisabled()
})

test('saving sends only the log export settings that changed', async () => {
  const user = userEvent.setup()
  const days = await renderSettings()
  expect(days).toHaveValue(30)

  await user.click(
    screen.getByRole('switch', { name: 'Allow users to export logs' })
  )
  fireEvent.change(days, { target: { value: '90' } })
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    options: [
      { key: 'log_setting.user_export_enabled', value: false },
      { key: 'log_setting.max_range_days', value: 90 },
    ],
  })
})

test('turning on the response model switch saves only that option', async () => {
  const user = userEvent.setup()
  await renderSettings()

  await user.click(
    screen.getByRole('switch', { name: 'Show response model in usage logs' })
  )
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'LogResponseModelEnabled',
    value: true,
  })
})

test('a time range under one day shows a field error and is not saved', async () => {
  const user = userEvent.setup()
  const days = await renderSettings()

  fireEvent.change(days, { target: { value: '0' } })
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(days).toHaveAttribute('aria-invalid', 'true'))
  expect(api.put).not.toHaveBeenCalled()
})

test('the task retention saves whole days and rejects less than one day', async () => {
  const user = userEvent.setup()
  await renderSettings()
  const retention = screen.getByRole('spinbutton', {
    name: 'Keep finished tasks for (days)',
  })
  const save = screen.getByRole('button', { name: 'Save log settings' })

  fireEvent.change(retention, { target: { value: '0' } })
  await user.click(save)
  await waitFor(() => expect(retention).toHaveAttribute('aria-invalid', 'true'))
  expect(api.put).not.toHaveBeenCalled()

  fireEvent.change(retention, { target: { value: '7' } })
  await user.click(save)
  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'system_task_setting.retention_days',
    value: 7,
  })
})

/** The two text fields of a reason, named by its default short title. */
function rejectTextFields(reason: string) {
  const group = within(screen.getByRole('group', { name: reason }))
  return {
    label: group.getByRole('textbox', { name: 'Short title' }),
    explanation: group.getByRole('textbox', { name: 'Explanation' }),
  }
}

test('each reason for an answer without output shows its default texts as placeholders', async () => {
  await renderSettings()

  for (const [reason, explanation] of [
    ['The model refused', /^The model provider's safety restrictions may have/],
    ['Blocked by the content filter', /content filter may have blocked/],
    ['Prompt blocked', /^The prompt may have triggered/],
    ['Empty answer from the model', /^The model returned no content\.$/],
  ] as const) {
    const fields = rejectTextFields(reason)
    expect(fields.label).toHaveValue('')
    expect(fields.label).toHaveAttribute('placeholder', reason)
    expect(fields.explanation).toHaveValue('')
    expect(fields.explanation).toHaveAttribute(
      'placeholder',
      expect.stringMatching(explanation)
    )
  }
})

test('saving texts for one reason sends them trimmed in one option and keeps those of the others', async () => {
  const user = userEvent.setup()
  await renderSettings('{"empty_answer":{"label":"Nothing"}}')
  expect(rejectTextFields('Empty answer from the model').label).toHaveValue(
    'Nothing'
  )

  const refusal = rejectTextFields('The model refused')
  fireEvent.change(refusal.label, { target: { value: ' Official limit ' } })
  fireEvent.change(refusal.explanation, {
    target: { value: 'First line\n<b>Second</b> line\n' },
  })
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'log_setting.reject_texts',
    value: JSON.stringify({
      refusal: {
        label: 'Official limit',
        explanation: 'First line\n<b>Second</b> line',
      },
      empty_answer: { label: 'Nothing' },
    }),
  })
})

test('clearing a text removes it, so the default is back', async () => {
  const user = userEvent.setup()
  await renderSettings('{"refusal":{"label":"Limit","explanation":"Why"}}')
  const fields = rejectTextFields('The model refused')

  await user.clear(fields.label)
  fireEvent.change(fields.explanation, { target: { value: ' \n ' } })
  await user.click(screen.getByRole('button', { name: 'Save log settings' }))

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'log_setting.reject_texts',
    value: '{}',
  })
})

test('texts over 20 and 500 characters show a field error, an emoji counting as one', async () => {
  const user = userEvent.setup()
  await renderSettings()
  const { label, explanation } = rejectTextFields('Prompt blocked')
  const save = screen.getByRole('button', { name: 'Save log settings' })

  fireEvent.change(label, { target: { value: '字'.repeat(21) } })
  fireEvent.change(explanation, { target: { value: '字'.repeat(501) } })
  await user.click(save)

  expect(await screen.findByText('Enter at most 20 characters')).toBeVisible()
  expect(screen.getByText('Enter at most 500 characters')).toBeVisible()
  expect(label).toHaveAttribute('aria-invalid', 'true')
  expect(explanation).toHaveAttribute('aria-invalid', 'true')
  expect(api.put).not.toHaveBeenCalled()

  fireEvent.change(label, { target: { value: '👩‍💻'.repeat(20) } })
  fireEvent.change(explanation, { target: { value: '字'.repeat(500) } })
  await user.click(save)

  await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1))
})

test('cleans up server log files only after confirmation, closes the dialog and refreshes the file count', async () => {
  const user = userEvent.setup()
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { deleted_count: 2, freed_bytes: 256 } },
  })
  await renderSettings()
  const server = screen.getByRole('group', { name: 'Server Log Management' })
  await user.click(
    await within(server).findByRole('button', { name: 'Clean Up Log Files' })
  )
  expect(post).not.toHaveBeenCalled()
  vi.mocked(api.get).mockResolvedValueOnce({
    data: {
      success: true,
      data: { enabled: true, log_dir: '/var/log/new-api', file_count: 1 },
    },
  })
  await user.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Confirm Cleanup',
    })
  )
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/performance/logs/clear',
    undefined,
    {
      params: { mode: 'by_count', value: 10 },
    }
  )
  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(await within(server).findByText('1')).toBeVisible()
})
