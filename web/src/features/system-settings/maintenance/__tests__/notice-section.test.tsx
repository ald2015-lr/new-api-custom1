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
import { formatDateTimeObject } from '@/lib/time'

import { SettingsPageProvider } from '../../components/settings-page-context'
import type { NoticePopupSettings } from '../notice-popup-controls'
import { NoticeSection } from '../notice-section'

const IMAGE_URL = '/api/notice/image/3f5c.png'
const PUBLISHED = {
  enabled: true,
  revision: 1797616147000,
  publishedAt: 1797616147,
}
const NEVER_PUBLISHED = { enabled: false, revision: 0, publishedAt: 0 }

function Fixture(props: {
  notice: string
  popup: NoticePopupSettings
  readOnly: boolean
}) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider
        actionsContainer={container}
        readOnly={props.readOnly}
      >
        <NoticeSection
          defaultValue={props.notice}
          popup={props.popup}
          banner={{ enabled: false, content: '' }}
        />
      </SettingsPageProvider>
    </>
  )
}

function renderSection(
  props: {
    notice?: string
    popup?: NoticePopupSettings
    readOnly?: boolean
  } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <Fixture
        notice={props.notice ?? 'Saved notice'}
        popup={props.popup ?? PUBLISHED}
        readOnly={props.readOnly ?? false}
      />
    </QueryClientProvider>
  )
  return screen.getByRole('textbox', { name: 'Announcement content' })
}

function pngFile(name = 'bench chart.png') {
  return new File([new Uint8Array([137, 80, 78, 71])], name, {
    type: 'image/png',
  })
}

function imageUploads() {
  return vi
    .mocked(api.post)
    .mock.calls.filter(([url]) => url === '/api/option/notice/image')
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
})

test('confirming the publish sends the unsaved editor text and reports success', async () => {
  const user = userEvent.setup()
  const success = vi.spyOn(toast, 'success')
  const textarea = renderSection()
  await user.clear(textarea)
  await user.type(textarea, 'Unsaved draft')

  await user.click(screen.getByRole('button', { name: 'Publish as popup' }))
  const confirm = await screen.findByRole('alertdialog', {
    name: 'Publish this notice as a popup?',
  })
  await user.click(
    within(confirm).getByRole('button', { name: 'Publish as popup' })
  )

  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith('/api/option/notice/popup', {
      notice: 'Unsaved draft',
    })
  )
  await waitFor(() => expect(success).toHaveBeenCalledWith('Popup published'))
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
})

test('the publish button is disabled while the editor is blank', async () => {
  const user = userEvent.setup()
  const textarea = renderSection()

  await user.clear(textarea)

  expect(
    screen.getByRole('button', { name: 'Publish as popup' })
  ).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Preview popup' })).toBeDisabled()
})

test('a chosen PNG is uploaded and inserted at the cursor as a linked image', async () => {
  const user = userEvent.setup()
  const textarea = renderSection({ notice: 'Hello world' })
  ;(textarea as HTMLTextAreaElement).setSelectionRange(5, 5)

  await user.upload(
    screen.getByLabelText('Insert image', { selector: 'input' }),
    pngFile()
  )

  await waitFor(() =>
    expect(textarea).toHaveValue(
      `Hello\n[![bench chart](${IMAGE_URL})](${IMAGE_URL})\n world`
    )
  )
  expect(imageUploads()).toHaveLength(1)
  expect(imageUploads()[0][1]).toBeInstanceOf(File)
})

test('an SVG file is refused without an upload request', async () => {
  const user = userEvent.setup({ applyAccept: false })
  const error = vi.spyOn(toast, 'error')
  renderSection()

  await user.upload(
    screen.getByLabelText('Insert image', { selector: 'input' }),
    new File(['<svg/>'], 'logo.svg', { type: 'image/svg+xml' })
  )

  await waitFor(() =>
    expect(error).toHaveBeenCalledWith(
      'Only PNG, JPEG, GIF and WebP images can be uploaded'
    )
  )
  expect(imageUploads()).toHaveLength(0)
})

test('pasting an image file into the editor uploads it', async () => {
  const textarea = renderSection({ notice: '' })

  fireEvent.paste(textarea, { clipboardData: { files: [pngFile('shot.png')] } })

  await waitFor(() =>
    expect(textarea).toHaveValue(`\n[![shot](${IMAGE_URL})](${IMAGE_URL})\n`)
  )
  expect(imageUploads()).toHaveLength(1)
})

test('the popup switch is disabled until the notice has been published once', () => {
  renderSection({ popup: NEVER_PUBLISHED })

  expect(screen.getByRole('switch', { name: 'Show as popup' })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
  expect(screen.getByText('Not published as a popup yet')).toBeVisible()
})

test('turning the popup switch off saves the setting', async () => {
  const user = userEvent.setup()
  renderSection()

  await user.click(screen.getByRole('switch', { name: 'Show as popup' }))

  await waitFor(() =>
    expect(api.put).toHaveBeenCalledWith('/api/option/', {
      key: 'console_setting.notice_popup_enabled',
      value: false,
    })
  )
})

test('the status line shows when the popup was last published', () => {
  renderSection()

  expect(
    screen.getByText(
      `Last published: ${formatDateTimeObject(new Date(PUBLISHED.publishedAt * 1000))}`
    )
  ).toBeVisible()
})

test('preview opens the popup with the draft text', async () => {
  const user = userEvent.setup()
  const textarea = renderSection()
  await user.clear(textarea)
  await user.type(textarea, 'Draft for preview')

  await user.click(screen.getByRole('button', { name: 'Preview popup' }))

  const dialog = await screen.findByRole('dialog', { name: 'System Notice' })
  expect(await within(dialog).findByText('Draft for preview')).toBeVisible()
  expect(
    within(dialog).getByRole('button', { name: 'I understand (5s)' })
  ).toBeDisabled()
})

test('with option:write the editor offers Save notice', async () => {
  renderSection()

  expect(
    await screen.findByRole('button', { name: 'Save notice' })
  ).toBeEnabled()
})

test('read-only mode disables publishing, inserting images and the popup switch and offers no Save notice', async () => {
  renderSection({ readOnly: true })

  expect(
    screen.getByRole('button', { name: 'Publish as popup' })
  ).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Insert image' })).toBeDisabled()
  expect(screen.getByRole('switch', { name: 'Show as popup' })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
  expect(screen.getByRole('button', { name: 'Preview popup' })).toBeEnabled()
  await waitFor(() =>
    expect(screen.queryByRole('button', { name: 'Save notice' })).toBeNull()
  )
})

test('read-only mode uploads nothing when an image is pasted', async () => {
  const textarea = renderSection({ notice: 'Saved notice', readOnly: true })

  fireEvent.paste(textarea, { clipboardData: { files: [pngFile('shot.png')] } })

  await waitFor(() => expect(textarea).toHaveValue('Saved notice'))
  expect(imageUploads()).toHaveLength(0)
})

test('a popup published from an announcement is named on the notice page', () => {
  renderSection({ popup: { ...PUBLISHED, source: 'announcement' } })

  expect(
    screen.getByText(
      `The current popup is an announcement published on ${formatDateTimeObject(new Date(PUBLISHED.publishedAt * 1000))} from Console Content → Announcements. Publishing the notice here replaces it.`
    )
  ).toBeVisible()
})

test('a popup published from the notice names no announcement', () => {
  renderSection({ popup: { ...PUBLISHED, source: '' } })

  expect(screen.queryByText(/The current popup is an announcement/)).toBeNull()
})
