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
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { TargetDialog } from '../components/target-dialog'
import type { AuditTarget, TargetSuggestion } from '../types'
import {
  ADMIN,
  auditTarget,
  mockApi,
  ok,
  refused,
  renderWithClient,
  suggestion,
} from './fixtures'

const ENABLED_MODELS = ['[Build]gemini-3.8-flash', 'gpt-5']

function serve(
  post: () => unknown = () => ok(auditTarget()),
  suggested: TargetSuggestion = suggestion()
) {
  return mockApi({
    get: {
      '/api/channel/models_enabled': () => ok(ENABLED_MODELS),
      [`${ADMIN}/target-suggestions`]: () => ok(suggested),
      [`${ADMIN}/references`]: () => ok([]),
    },
    post: { [`${ADMIN}/audit-targets`]: post },
    put: { [`${ADMIN}/audit-targets/7`]: () => ok(auditTarget()) },
  })
}

function renderDialog(target: AuditTarget | null = null) {
  const onOpenChange = vi.fn()
  renderWithClient(
    <TargetDialog
      open
      onOpenChange={onOpenChange}
      target={target}
      onConvert={vi.fn()}
    />
  )
  return { onOpenChange }
}

/** Types name literally: user-event reads "[" as a key descriptor. */
async function typeName(name: string) {
  const input = screen.getByRole('combobox', { name: 'Site name' })
  await userEvent.type(input, name.replaceAll('[', '[['))
  expect(input).toHaveValue(name)
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('adding a site name', () => {
  it('sends exactly the target members with the site name as model key and public name', async () => {
    const api = serve()
    renderDialog()

    await typeName('gpt-5')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.post).toHaveBeenCalled())
    expect(api.post).toHaveBeenCalledWith(`${ADMIN}/audit-targets`, {
      model_key: 'gpt-5',
      public_name: 'gpt-5',
      baseline_model_key: '',
      relay: false,
      audit_group: '',
      audits_per_day: 0,
      audit_interval_days: 0,
      audit_protocol: '',
      enabled: true,
    })
  })

  it('shows a field error for a name with a space and sends nothing', async () => {
    const api = serve()
    renderDialog()

    await typeName('bad name')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(
      await screen.findByText(
        'Enter 1 to 128 bytes without spaces or control characters'
      )
    ).toBeVisible()
    expect(screen.getByRole('combobox', { name: 'Site name' })).toHaveAttribute(
      'aria-invalid',
      'true'
    )
    expect(api.post).not.toHaveBeenCalled()
  })

  it('fills the baseline key only when a suggestion button is clicked', async () => {
    const flash = suggestion().suggestions[0]
    serve(
      undefined,
      suggestion({
        suggestions: [
          flash,
          { ...flash, baseline_model_key: 'gemini-3.8-pro', baseline: null },
        ],
      })
    )
    renderDialog()

    await typeName('[Build]gemini-3.8-flash')
    const useFlash = await screen.findByRole('button', {
      name: 'Use this key: gemini-3.8-flash',
    })
    expect(useFlash).toHaveTextContent('Use this key')
    expect(
      screen.getByRole('button', { name: 'Use this key: gemini-3.8-pro' })
    ).toBeVisible()
    const baseline = screen.getByRole('textbox', { name: 'Baseline model key' })
    expect(baseline).toHaveValue('')

    await userEvent.click(useFlash)

    expect(baseline).toHaveValue('gemini-3.8-flash')
  })

  it('disables the gemini protocol for a bracketed name', async () => {
    serve()
    renderDialog()

    await typeName('[Build]gemini-3.8-flash')

    expect(screen.getByRole('option', { name: 'gemini' })).toBeDisabled()
    expect(screen.getByRole('option', { name: 'openai_chat' })).toBeEnabled()
    expect(
      screen.getByText('This name cannot be sent on the Gemini path.')
    ).toBeVisible()
  })

  it('sets one audit a day when relay is ticked and the field was not changed', async () => {
    serve()
    renderDialog()

    await userEvent.click(
      screen.getByRole('checkbox', {
        name: 'Served through relays that add their own prompts',
      })
    )

    expect(
      screen.getByRole('spinbutton', { name: 'Audits per day' })
    ).toHaveValue(1)
  })

  it('maps a server refusal of the baseline to the baseline field', async () => {
    serve(() =>
      refused('Model {{model}} has no baseline that can be audited', {
        model: 'gemini-3.8-flash',
      })
    )
    renderDialog()

    await typeName('[Build]gemini-3.8-flash')
    await userEvent.type(
      screen.getByRole('textbox', { name: 'Baseline model key' }),
      'gemini-3.8-flash'
    )
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(
      await screen.findByText(
        'Model gemini-3.8-flash has no baseline that can be audited'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('textbox', { name: 'Baseline model key' })
    ).toHaveAttribute('aria-invalid', 'true')
  })
})

describe('editing a site name', () => {
  it('sends only the changed members of a legacy target and never its model key', async () => {
    const api = serve()
    const { onOpenChange } = renderDialog(
      auditTarget({
        model_key: 'gemini-3.8-flash',
        public_name: '[按次]gemini-3.8-flash',
        baseline_model_key: '',
      })
    )
    const perDay = screen.getByRole('spinbutton', { name: 'Audits per day' })

    await userEvent.clear(perDay)
    await userEvent.type(perDay, '3')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() => expect(api.put).toHaveBeenCalled())
    expect(api.put).toHaveBeenCalledWith(`${ADMIN}/audit-targets/7`, {
      audits_per_day: 3,
    })
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })
})
