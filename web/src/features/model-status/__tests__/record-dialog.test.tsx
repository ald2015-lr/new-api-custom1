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
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import RecordDialog from '../components/record-dialog'

/** The canonical JSON of a log entry: the server's envelope around a body. */
function envelope(body: Record<string, unknown>): string {
  return JSON.stringify({
    body,
    schema: 'fp-log/v1',
    time: 1765600001,
    type: 'state_change',
  })
}

const ENTRY = {
  index: 123,
  type: 'state_change',
  leaf_hash: 'ab12cd34',
  canonical_json: envelope({
    model: 'secret-model-key',
    path: 'e2e',
    from: 'consistent',
    to: 'pending_review',
    reason: 'review_pending',
    purity_flags: ['flag-x'],
    at: 1765600000,
    audit_log_indexes: [77001, 77002],
    baseline_log_index: 66001,
    incident_id: 'incident-9',
  }),
  created_at: 1765600001,
}

function renderDialog() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <RecordDialog open onOpenChange={vi.fn()} index={123} publicLog />
    </QueryClientProvider>
  )
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('state record dialog', () => {
  it('reads the record and shows the change and its reason in words', async () => {
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValue({ data: { success: true, data: ENTRY } })
    renderDialog()

    expect(
      await screen.findByText(
        'Change: Matches the official model (deep comparison) → Pending review'
      )
    ).toBeInTheDocument()
    expect(
      screen.getByText('Reason: An audit failed; review under way')
    ).toBeInTheDocument()
    expect(get).toHaveBeenCalledWith('/api/fingerprints/log/entries/123')
    expect(screen.getByText('ab12cd34')).toBeInTheDocument()
  })

  it('never shows the model key, the indexes or the other internals of the record', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: ENTRY },
    })
    renderDialog()
    await screen.findByText(/^Change:/)

    const text = document.body.textContent ?? ''
    for (const hidden of [
      'secret-model-key',
      '77001',
      '66001',
      'flag-x',
      'incident-9',
      'canonical_json',
    ]) {
      expect(text).not.toContain(hidden)
    }
  })

  it('shows an unknown reason code as it is', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: {
          ...ENTRY,
          canonical_json: envelope({
            from: '',
            to: 'x',
            reason: 'new_code',
            at: 1,
          }),
        },
      },
    })
    renderDialog()

    expect(await screen.findByText('Reason: new_code')).toBeInTheDocument()
  })

  it('a failed read shows the error and Retry reads it again', async () => {
    const get = vi
      .spyOn(api, 'get')
      .mockRejectedValueOnce(new Error('Network Error'))
      .mockResolvedValue({ data: { success: true, data: ENTRY } })
    renderDialog()

    expect(
      await screen.findByText('The record could not be loaded')
    ).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))

    expect(await screen.findByText(/^Change:/)).toBeInTheDocument()
    expect(get).toHaveBeenCalledTimes(2)
  })
})
