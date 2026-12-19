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
import { toast } from 'sonner'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import type { AnnouncementPopupState } from '../announcement-popup'
import { AnnouncementsSection } from '../announcements-section'

const IMAGE_URL = '/api/notice/image/3f5c.png'
const NO_POPUP: AnnouncementPopupState = {
  enabled: false,
  revision: 0,
  source: '',
  content: '',
  announcementId: 0,
}
const SAVED = JSON.stringify([
  {
    id: 7,
    content: 'Maintenance tonight',
    publishDate: '2026-12-01T10:00:00.000Z',
    type: 'warning',
  },
])

type SectionProps = {
  data?: string
  maxLength?: number
  popup?: AnnouncementPopupState
  readOnly?: boolean
}

function Fixture(props: Required<SectionProps>) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider
        actionsContainer={container}
        readOnly={props.readOnly}
      >
        <AnnouncementsSection
          enabled
          data={props.data}
          maxLength={props.maxLength}
          popup={props.popup}
        />
      </SettingsPageProvider>
    </>
  )
}

function renderSection(props: SectionProps = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Fixture
        data={props.data ?? SAVED}
        maxLength={props.maxLength ?? 2000}
        popup={props.popup ?? NO_POPUP}
        readOnly={props.readOnly ?? false}
      />
    </QueryClientProvider>
  )
}

async function openAddDialog(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: 'Add Announcement' }))
  const dialog = await screen.findByRole('dialog', { name: 'Add Announcement' })
  return {
    dialog,
    content: within(dialog).getByRole('textbox', { name: 'Content' }),
  }
}

function pngFile(name = 'chart.png') {
  return new File([new Uint8Array([137, 80, 78, 71])], name, {
    type: 'image/png',
  })
}

function imageUploads() {
  return vi
    .mocked(api.post)
    .mock.calls.filter(([url]) => url === '/api/option/notice/image')
}

/** Holds the next image upload until `release` is called. */
function holdImageUpload() {
  let release!: () => void
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  const reply = vi.mocked(api.post).getMockImplementation()
  vi.mocked(api.post).mockImplementation(async (url, ...rest) => {
    if (url === '/api/option/notice/image') await held
    return reply?.(url, ...rest)
  })
  return release
}

async function openRowMenu(
  user: ReturnType<typeof userEvent.setup>,
  content: string
) {
  const row = screen.getByText(content).closest('tr')
  if (!row) throw new Error(`No table row shows ${content}`)
  await user.click(within(row).getByRole('button', { name: 'Open menu' }))
  return screen.findByRole('menuitem', { name: 'Publish as popup' })
}

beforeEach(() => {
  vi.stubGlobal(
    'createImageBitmap',
    vi.fn(async () => ({ width: 1200, height: 1800, close: vi.fn() }))
  )
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: [] } })
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/option/notice/image') {
      return {
        data: {
          success: true,
          data: {
            url: IMAGE_URL,
            hash: '3f5c',
            mime_type: 'image/png',
            size: 4,
            width: 1200,
            height: 1800,
          },
        },
      }
    }
    if (url === '/api/option/notice/popup') {
      return {
        data: {
          success: true,
          data: {
            revision: 1797616200000,
            published_at: 1797616200,
            version: 'a',
          },
        },
      }
    }
    throw new Error(`Unexpected POST ${url}`)
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

test('content longer than the saved maximum is refused with that maximum', async () => {
  const user = userEvent.setup()
  renderSection({ maxLength: 10 })
  const { dialog, content } = await openAddDialog(user)

  await user.type(content, '12345678901')
  await user.click(within(dialog).getByRole('button', { name: 'Add' }))

  expect(
    await within(dialog).findByText('Must be 10 characters or fewer')
  ).toBeVisible()
  expect(within(dialog).getByText('11 / 10')).toHaveClass('text-destructive')
})

test('content at the saved maximum is added to the list', async () => {
  const user = userEvent.setup()
  renderSection({ maxLength: 10 })
  const { dialog, content } = await openAddDialog(user)

  await user.type(content, '1234567890')
  await user.click(within(dialog).getByRole('button', { name: 'Add' }))

  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByText('1234567890')).toBeVisible()
})

test('an invalid saved maximum falls back to 2000 characters', async () => {
  const user = userEvent.setup()
  renderSection({ maxLength: 0 })
  const { dialog } = await openAddDialog(user)

  expect(
    within(dialog).getByText(
      'Maximum 2,000 characters. Supports Markdown and HTML.'
    )
  ).toBeVisible()
  expect(within(dialog).getByText('0 / 2,000')).not.toHaveClass(
    'text-destructive'
  )
})

test('a chosen PNG is inserted into the announcement as a linked image', async () => {
  const user = userEvent.setup()
  renderSection()
  const { dialog, content } = await openAddDialog(user)
  await user.type(content, 'Hi')

  await user.upload(
    within(dialog).getByLabelText('Insert image', { selector: 'input' }),
    new File([new Uint8Array([137, 80, 78, 71])], 'chart.png', {
      type: 'image/png',
    })
  )

  await waitFor(() =>
    expect(content).toHaveValue(`Hi\n[![chart](${IMAGE_URL})](${IMAGE_URL})\n`)
  )
})

test('the Add button stays disabled while an image uploads and is enabled once it is inserted', async () => {
  const user = userEvent.setup()
  const release = holdImageUpload()
  renderSection()
  const { dialog, content } = await openAddDialog(user)

  await user.upload(
    within(dialog).getByLabelText('Insert image', { selector: 'input' }),
    pngFile()
  )

  await waitFor(() =>
    expect(within(dialog).getByRole('button', { name: 'Add' })).toBeDisabled()
  )
  expect(
    within(dialog).getByRole('button', { name: 'Uploading...' })
  ).toBeDisabled()
  release()
  await waitFor(() =>
    expect(content).toHaveValue(`\n[![chart](${IMAGE_URL})](${IMAGE_URL})\n`)
  )
  expect(within(dialog).getByRole('button', { name: 'Add' })).toBeEnabled()
})

test('an image still uploading when the dialog is cancelled is not inserted into the next announcement', async () => {
  const user = userEvent.setup()
  const release = holdImageUpload()
  renderSection()
  const added = await openAddDialog(user)
  await user.upload(
    within(added.dialog).getByLabelText('Insert image', { selector: 'input' }),
    pngFile()
  )
  await waitFor(() => expect(imageUploads()).toHaveLength(1))
  await user.click(within(added.dialog).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  const row = screen.getByText('Maintenance tonight').closest('tr')
  if (!row) throw new Error('No table row shows Maintenance tonight')
  await user.click(within(row).getByRole('button', { name: 'Edit' }))
  const dialog = await screen.findByRole('dialog', {
    name: 'Edit Announcement',
  })
  const content = within(dialog).getByRole('textbox', { name: 'Content' })
  expect(within(dialog).getByRole('button', { name: 'Update' })).toBeEnabled()
  await user.click(content)
  release()
  // Uploads run one after another: once this one is in, the cancelled one
  // has finished.
  await user.upload(
    within(dialog).getByLabelText('Insert image', { selector: 'input' }),
    pngFile('second.png')
  )

  await waitFor(() => expect(imageUploads()).toHaveLength(2))
  await waitFor(() =>
    expect(content).toHaveValue(
      `Maintenance tonight\n[![second](${IMAGE_URL})](${IMAGE_URL})\n`
    )
  )
})

test('read-only mode uploads nothing when an image is pasted into the dialog', async () => {
  const user = userEvent.setup()
  renderSection({ readOnly: true })
  const { content } = await openAddDialog(user)
  await user.type(content, 'Hi')

  const notPrevented = fireEvent.paste(content, {
    clipboardData: { files: [pngFile('shot.png')] },
  })

  expect(notPrevented).toBe(false)
  await waitFor(() => expect(content).toHaveValue('Hi'))
  expect(imageUploads()).toHaveLength(0)
})

test('read-only mode disables inserting images in the dialog', async () => {
  const user = userEvent.setup()
  renderSection({ readOnly: true })
  const { dialog } = await openAddDialog(user)

  expect(
    within(dialog).getByRole('button', { name: 'Insert image' })
  ).toBeDisabled()
})

test('publishing a saved announcement sends its id and reports success', async () => {
  const user = userEvent.setup()
  const success = vi.spyOn(toast, 'success')
  renderSection()

  await user.click(await openRowMenu(user, 'Maintenance tonight'))
  const confirm = await screen.findByRole('alertdialog', {
    name: 'Publish this announcement as a popup?',
  })
  await user.click(
    within(confirm).getByRole('button', { name: 'Publish as popup' })
  )

  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/option/notice/popup', {
      announcement_id: 7,
      expected_content: 'Maintenance tonight',
    })
  )
  await waitFor(() => expect(success).toHaveBeenCalledWith('Popup published'))
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
})

test('a legacy announcement without an id is published by its stored position', async () => {
  const user = userEvent.setup()
  renderSection({
    // Stored order differs from the table's newest-first order.
    data: JSON.stringify([
      { content: 'Older', publishDate: '2026-01-01T00:00:00.000Z' },
      { content: 'Newer', publishDate: '2026-06-01T00:00:00.000Z' },
    ]),
  })

  await user.click(await openRowMenu(user, 'Older'))
  const confirm = await screen.findByRole('alertdialog')
  await user.click(
    within(confirm).getByRole('button', { name: 'Publish as popup' })
  )

  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/option/notice/popup', {
      announcement_id: 1,
      expected_content: 'Older',
    })
  )
})

test('a failed publish keeps the confirmation open', async () => {
  const user = userEvent.setup()
  const error = vi.spyOn(toast, 'error')
  vi.mocked(api.post).mockResolvedValue({
    data: {
      success: false,
      message:
        'The announcement was not found. Save the announcement list first.',
      message_key:
        'The announcement was not found. Save the announcement list first.',
    },
  })
  renderSection()

  await user.click(await openRowMenu(user, 'Maintenance tonight'))
  const confirm = await screen.findByRole('alertdialog')
  await user.click(
    within(confirm).getByRole('button', { name: 'Publish as popup' })
  )

  await waitFor(() =>
    expect(error).toHaveBeenCalledWith(
      'The announcement was not found. Save the announcement list first.'
    )
  )
  expect(screen.getByRole('alertdialog')).toBeVisible()
})

test('publishing is disabled while the list has unsaved changes', async () => {
  const user = userEvent.setup()
  renderSection()
  const { dialog, content } = await openAddDialog(user)
  await user.type(content, 'Draft')
  await user.click(within(dialog).getByRole('button', { name: 'Add' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  const publish = await openRowMenu(user, 'Maintenance tonight')

  expect(publish).toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.getByText(
      'Save the announcement list before publishing it as a popup'
    )
  ).toBeVisible()
})

test('publishing is disabled in read-only mode', async () => {
  const user = userEvent.setup()
  renderSection({ readOnly: true })

  const publish = await openRowMenu(user, 'Maintenance tonight')

  expect(publish).toHaveAttribute('aria-disabled', 'true')
})

test('publishing is enabled for a saved announcement with content', async () => {
  const user = userEvent.setup()
  renderSection()

  const publish = await openRowMenu(user, 'Maintenance tonight')

  expect(publish).not.toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.queryByText(
      'Save the announcement list before publishing it as a popup'
    )
  ).toBeNull()
})

test('repeated ids on load are renumbered and saved as unique ids', async () => {
  const user = userEvent.setup()
  renderSection({
    data: JSON.stringify([
      { id: 3, content: 'First', publishDate: '2026-01-01T00:00:00.000Z' },
      { id: 3, content: 'Second', publishDate: '2026-02-01T00:00:00.000Z' },
    ]),
  })

  await user.click(screen.getByRole('button', { name: 'Save Settings' }))

  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'console_setting.announcements',
      value: expect.any(String),
    })
  )
  const saved = JSON.parse(
    (vi.mocked(api.put).mock.calls[0][1] as { value: string }).value
  ) as Array<{ id: number; content: string }>
  expect(saved.map((item) => [item.content, item.id])).toEqual([
    ['First', 3],
    ['Second', 4],
  ])
})

test('the live popup announcement shows the In popup badge', () => {
  renderSection({
    popup: {
      enabled: true,
      revision: 1797616147000,
      source: 'announcement',
      content: 'Maintenance tonight',
      announcementId: 7,
    },
  })

  expect(screen.getByText('In popup')).toBeVisible()
  expect(
    screen.queryByText(
      'The popup shows this announcement as it was when published. Publish it again to update the popup.'
    )
  ).toBeNull()
})

test('an announcement edited since it was published says the popup shows the old text', () => {
  renderSection({
    popup: {
      enabled: true,
      revision: 1797616147000,
      source: 'announcement',
      content: 'Maintenance at 22:00',
      announcementId: 7,
    },
  })

  expect(
    screen.getByText(
      'The popup shows this announcement as it was when published. Publish it again to update the popup.'
    )
  ).toBeVisible()
})

test('a new announcement does not take the id of the deleted published announcement', async () => {
  const user = userEvent.setup()
  renderSection({
    // Announcement 8 was published, then deleted from the list.
    popup: {
      enabled: true,
      revision: 1797616147000,
      source: 'announcement',
      content: 'Deleted announcement',
      announcementId: 8,
    },
  })
  const { dialog, content } = await openAddDialog(user)
  await user.type(content, 'New announcement')
  await user.click(within(dialog).getByRole('button', { name: 'Add' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

  expect(screen.queryByText('In popup')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Save Settings' }))
  await waitFor(() => expect(api.put).toHaveBeenCalled())
  const saved = JSON.parse(
    (vi.mocked(api.put).mock.calls[0][1] as { value: string }).value
  ) as Array<{ id: number; content: string }>
  expect(saved.map((item) => [item.content, item.id])).toEqual([
    ['Maintenance tonight', 7],
    ['New announcement', 9],
  ])
})

test('no badge is shown while the popup is turned off', () => {
  renderSection({
    popup: {
      enabled: false,
      revision: 1797616147000,
      source: 'announcement',
      content: 'Maintenance tonight',
      announcementId: 7,
    },
  })

  expect(screen.queryByText('In popup')).toBeNull()
})

test('the popup switch is disabled until a popup was published once', () => {
  renderSection({ popup: NO_POPUP })

  expect(screen.getByRole('switch', { name: 'Show as popup' })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
})

test('a maximum the server refuses shows its reason and leaves the dialog limit unchanged', async () => {
  const user = userEvent.setup()
  const error = vi.spyOn(toast, 'error')
  vi.mocked(api.put).mockResolvedValue({
    data: {
      success: false,
      message: 'The longest saved announcement has 300 characters.',
      message_key:
        'The longest saved announcement has {{length}} characters. The limit cannot be lower than that.',
      message_params: { length: 300 },
    },
  })
  renderSection()
  const input = screen.getByRole('spinbutton', {
    name: 'Maximum characters per announcement',
  })

  await user.tripleClick(input)
  await user.keyboard('100')
  await user.click(screen.getByRole('button', { name: 'Save' }))

  await waitFor(() =>
    expect(error).toHaveBeenCalledWith(
      'The longest saved announcement has 300 characters. The limit cannot be lower than that.'
    )
  )
  expect(api.put).toHaveBeenCalledWith('/api/option/', {
    key: 'console_setting.announcement_max_length',
    value: 100,
  })
  expect(input).toHaveValue(100)
  const { dialog } = await openAddDialog(user)
  expect(within(dialog).getByText('0 / 2,000')).toBeVisible()
})
