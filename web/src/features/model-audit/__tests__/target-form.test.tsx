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

import {
  type ConfirmedTargetAction,
  TargetActionDialogs,
} from '../components/target-action-dialogs'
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

const LOCKED_HINT =
  'Cannot be changed after creation. To change it, delete it and create it again.'
const LOG_WARNING =
  'This site name already has public audit results. Deleting or disabling it leaves a permanent "audits stopped" entry in the transparency log that cannot be undone.'

function serve(
  put: () => unknown = () => ok(auditTarget()),
  suggested: TargetSuggestion = suggestion()
) {
  return mockApi({
    get: {
      [`${ADMIN}/target-suggestions`]: () => ok(suggested),
    },
    put: { [`${ADMIN}/audit-targets/7`]: put },
  })
}

function renderDialog(target: AuditTarget) {
  const onOpenChange = vi.fn()
  renderWithClient(
    <TargetDialog
      onOpenChange={onOpenChange}
      target={target}
      onConvert={vi.fn()}
    />
  )
  return { onOpenChange }
}

afterEach(() => {
  vi.restoreAllMocks()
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

  it('explains that the site name and model key cannot change', () => {
    serve()
    renderDialog(auditTarget())

    expect(screen.getByText(LOCKED_HINT)).toBeVisible()
    expect(
      screen.queryByRole('combobox', { name: 'Site name' })
    ).not.toBeInTheDocument()
  })

  it('sends quick_check when the regular quick-check switch is turned on', async () => {
    const api = serve()
    renderDialog(auditTarget({ quick_check: false }))

    await userEvent.click(
      screen.getByRole('switch', { name: 'Include in regular quick checks' })
    )
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/audit-targets/7`, {
        quick_check: true,
      })
    )
  })

  it('shows deep comparison on while it waits for its baseline', () => {
    serve()
    renderDialog(auditTarget({ enabled: false, pending_enable: true }))

    expect(
      screen.getByText(
        'Deep comparison of this name waits for its baseline. When the baseline is ready, start it from the overview.'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('switch', { name: 'Deep comparison' })
    ).toBeChecked()
  })

  it('turning deep comparison on waits for the baseline instead of being refused', async () => {
    const api = serve()
    renderDialog(auditTarget({ enabled: false, pending_enable: false }))

    await userEvent.click(
      screen.getByRole('switch', { name: 'Deep comparison' })
    )
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/audit-targets/7`, {
        enabled: true,
        enable_when_ready: true,
      })
    )
  })

  it('turning deep comparison off for a waiting name sends enabled false', async () => {
    const api = serve()
    renderDialog(auditTarget({ enabled: false, pending_enable: true }))

    await userEvent.click(
      screen.getByRole('switch', { name: 'Deep comparison' })
    )
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ADMIN}/audit-targets/7`, {
        enabled: false,
      })
    )
  })

  it('hides the deep comparison fields while deep comparison is off', () => {
    serve()
    renderDialog(auditTarget({ enabled: false, pending_enable: false }))

    expect(
      screen.queryByRole('textbox', { name: 'Baseline model key' })
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('switch', { name: 'Include in regular quick checks' })
    ).toBeInTheDocument()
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
    renderDialog(auditTarget({ baseline_model_key: '' }))

    const usePro = await screen.findByRole('button', {
      name: 'Use this key: gemini-3.8-pro',
    })
    const baseline = screen.getByRole('textbox', { name: 'Baseline model key' })
    expect(baseline).toHaveValue('')

    await userEvent.click(usePro)

    expect(baseline).toHaveValue('gemini-3.8-pro')
  })

  it('does not call the name being edited "already audited"', async () => {
    serve(
      undefined,
      suggestion({
        existing_target: {
          id: 7,
          model_key: '[Build]gemini-3.8-flash',
          baseline_model_key: 'gemini-3.8-flash',
          legacy: false,
        },
      })
    )
    renderDialog(auditTarget())

    await screen.findByRole('button', {
      name: 'Use this key: gemini-3.8-flash',
    })

    expect(
      screen.queryByText('This name is already audited.')
    ).not.toBeInTheDocument()
  })

  it('disables the gemini protocol for a bracketed name', () => {
    serve()
    renderDialog(auditTarget())

    expect(screen.getByRole('option', { name: 'gemini' })).toBeDisabled()
    expect(screen.getByRole('option', { name: 'openai_chat' })).toBeEnabled()
  })

  it('maps a server refusal of the baseline to the baseline field', async () => {
    serve(() =>
      refused('Model {{model}} has no baseline that can be audited', {
        model: 'gemini-3.9-flash',
      })
    )
    renderDialog(auditTarget())
    const baseline = screen.getByRole('textbox', { name: 'Baseline model key' })

    await userEvent.clear(baseline)
    await userEvent.type(baseline, 'gemini-3.9-flash')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))

    expect(
      await screen.findByText(
        'Model gemini-3.9-flash has no baseline that can be audited'
      )
    ).toBeVisible()
    expect(baseline).toHaveAttribute('aria-invalid', 'true')
  })
})

function renderAction(action: ConfirmedTargetAction) {
  renderWithClient(
    <TargetActionDialogs
      action={action}
      onClose={vi.fn()}
      onChannelsQueued={vi.fn()}
    />
  )
}

describe('deleting and disabling a site name', () => {
  it('warns about the permanent log entry when the name has a logged state', async () => {
    mockApi({})
    renderAction({
      kind: 'delete',
      target: auditTarget({ logged_state: true }),
    })

    expect(await screen.findByText(LOG_WARNING)).toBeVisible()
  })

  it('does not warn about the log for a name without a logged state', async () => {
    mockApi({})
    renderAction({ kind: 'delete', target: auditTarget() })

    await screen.findByRole('alertdialog', { name: 'Delete site name' })
    expect(screen.queryByText(LOG_WARNING)).not.toBeInTheDocument()
  })

  it('warns about the log before disabling a logged name', async () => {
    mockApi({})
    renderAction({
      kind: 'disable',
      target: auditTarget({ logged_state: true }),
    })

    const dialog = await screen.findByRole('alertdialog')
    expect(within(dialog).getByText(LOG_WARNING)).toBeVisible()
  })

  it('keeps a busy refusal in the dialog and offers to cancel the run', async () => {
    const api = mockApi({
      delete: {
        [`${ADMIN}/audit-targets/7`]: () =>
          refused(
            'Site name {{name}} cannot be deleted: run #{{run}} has not finished',
            { id: 7, name: '[Build]gemini-3.8-flash', run: 812 }
          ),
      },
      post: { [`${ADMIN}/runs/812/cancel`]: () => ok({ run_id: 812 }) },
    })
    renderAction({ kind: 'delete', target: auditTarget() })
    const dialog = await screen.findByRole('alertdialog')

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    )

    expect(
      await within(dialog).findByText(
        'Site name [Build]gemini-3.8-flash cannot be deleted: run #812 has not finished'
      )
    ).toBeVisible()
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel this run' })
    )
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(`${ADMIN}/runs/812/cancel`, {})
    )
    // The run is cancelled: the refusal goes, so Delete can be tried again.
    await waitFor(() =>
      expect(
        within(dialog).queryByRole('button', { name: 'Cancel this run' })
      ).not.toBeInTheDocument()
    )
    expect(
      within(dialog).queryByText(/cannot be deleted: run #812/)
    ).not.toBeInTheDocument()
  })
})
