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
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { VendorKeysSection } from '../components/vendor-keys-section'
import { DATA_KEY_FIX } from '../lib/setup'
import {
  ADMIN,
  mockApi,
  ok,
  refused,
  renderWithClient,
  vendorKeysAnswer,
} from './fixtures'

function serve(answer = vendorKeysAnswer(['openrouter'])) {
  return mockApi({
    get: { [`${ADMIN}/vendor-keys`]: () => answer },
    put: {
      [`${ADMIN}/vendor-keys/openai`]: () => ok(answer.data[1]),
      [`${ADMIN}/vendor-keys/openrouter`]: () => ok(answer.data[0]),
    },
    post: {
      [`${ADMIN}/vendor-keys/openrouter/delete`]: () =>
        ok({ source: 'openrouter', references_using: 3 }),
    },
  })
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('vendor keys', () => {
  it('lists the four sources with a saved key shown only by its hint', async () => {
    serve()
    renderWithClient(<VendorKeysSection />)

    const row = (await screen.findByText('OpenRouter')).closest('tr')
    expect(within(row as HTMLElement).getByText('Saved …a1b2')).toBeVisible()
    expect(screen.getAllByText('Not filled in')).toHaveLength(3)
  })

  it('opens an empty key field when replacing a saved key and saves the new one', async () => {
    const api = serve()
    renderWithClient(<VendorKeysSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Replace: OpenRouter' })
    )
    const field = await screen.findByLabelText('API key')
    expect(field).toHaveValue('')
    await userEvent.type(field, 'sk-or-v1-synthetic')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/vendor-keys/openrouter`, {
        api_key: 'sk-or-v1-synthetic',
      })
    )
  })

  it('refuses a key with a space before sending it', async () => {
    const api = serve()
    renderWithClient(<VendorKeysSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Fill in: OpenAI official' })
    )
    await userEvent.type(await screen.findByLabelText('API key'), 'sk bad key')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(
      await screen.findByText(
        'Enter 8 to 1024 printable ASCII characters without spaces'
      )
    ).toBeVisible()
    expect(api.put).not.toHaveBeenCalled()
  })

  it('shows the stored outcome after a check the server refuses', async () => {
    let answer = vendorKeysAnswer(['openrouter'])
    const api = mockApi({
      get: { [`${ADMIN}/vendor-keys`]: () => answer },
      post: {
        [`${ADMIN}/vendor-keys/openrouter/check`]: () => {
          answer = vendorKeysAnswer(['openrouter'], {
            item: {
              last_check_at: 1765400100,
              last_check_status: 'unreachable',
            },
          })
          return refused('{{source}} could not be reached', {
            source: 'openrouter',
          })
        },
      },
    })
    renderWithClient(<VendorKeysSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Check: OpenRouter' })
    )

    const row = (await screen.findByText('OpenRouter')).closest('tr')
    expect(
      await within(row as HTMLElement).findByText('Unreachable')
    ).toBeVisible()
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('asks before deleting and names the references that lose their key', async () => {
    const api = serve()
    renderWithClient(<VendorKeysSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Delete: OpenRouter' })
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText(
        'After deleting it, 3 references cannot get a key and their registrations and drift checks will fail.'
      )
    ).toBeVisible()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    )

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        `${ADMIN}/vendor-keys/openrouter/delete`,
        {}
      )
    )
  })

  it('asks plainly before deleting a key no reference uses', async () => {
    serve(vendorKeysAnswer(['openrouter'], { item: { references_using: 0 } }))
    renderWithClient(<VendorKeysSection />)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Delete: OpenRouter' })
    )

    const dialog = await screen.findByRole('alertdialog')
    expect(
      within(dialog).getByText(
        'Delete the saved OpenRouter key? Automatic setup cannot use it afterwards.'
      )
    ).toBeVisible()
    expect(within(dialog).queryByText(/0 references/)).not.toBeInTheDocument()
  })

  it('disables key entry and shows the fix while the data key is missing', async () => {
    serve(vendorKeysAnswer([], { dataKeyOk: false }))
    renderWithClient(<VendorKeysSection />)

    expect(await screen.findByText(DATA_KEY_FIX)).toBeVisible()
    for (const button of screen.getAllByRole('button', { name: /^Fill in/ })) {
      expect(button).toBeDisabled()
    }
  })

  it('tells that every server needs the same data key when this one cannot open a saved key', async () => {
    serve(
      vendorKeysAnswer(['openrouter'], {
        node: 'node-b',
        item: { readable: false },
      })
    )
    renderWithClient(<VendorKeysSection />)

    expect(
      await screen.findByText(
        'Server node-b cannot open the saved keys: FINGERPRINT_DATA_KEY must be exactly the same on every server.'
      )
    ).toBeVisible()
  })
})
