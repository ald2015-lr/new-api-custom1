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
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { SiteNamePicker } from '../components/site-name-picker'
import type { SiteModelGroup, SiteModelList, SiteModelName } from '../types'
import { ADMIN, mockApi, ok, renderWithClient } from './fixtures'

function siteName(
  name: string,
  overrides: Partial<SiteModelName> = {}
): SiteModelName {
  return {
    name,
    auditable: true,
    not_auditable_reason: '',
    evidence: 'line_tag',
    channel_count: 1,
    channels: [
      { id: 7, upstream_model: 'gemini-3.8-flash', mapping_error: '' },
    ],
    restricted: false,
    target: null,
    ...overrides,
  }
}

function group(
  realModel: string,
  names: SiteModelName[],
  overrides: Partial<SiteModelGroup> = {}
): SiteModelGroup {
  return {
    real_model: realModel,
    vendor: realModel ? 'google' : '',
    baseline: null,
    reference_ids: [],
    names,
    ...overrides,
  }
}

function list(groups: SiteModelGroup[]): SiteModelList {
  return {
    audit_group: 'default',
    total: groups.reduce((sum, g) => sum + g.names.length, 0),
    built_at: 1765400000,
    groups,
    channel_names: { '7': 'kiro-a' },
    public_log_enabled: false,
  }
}

const FLASH = group(
  'gemini-3.8-flash',
  [
    siteName('[按次]gemini-3.8-flash'),
    siteName('[Build]gemini-3.8-flash'),
    siteName('gemini-3.8-flash', {
      target: {
        id: 5,
        enabled: true,
        pending_enable: false,
        quick_check: true,
      },
    }),
  ],
  { baseline: { id: 41, status: 'active', fresh: true } }
)
const OTHER = group('', [
  siteName('my model with spaces', {
    auditable: false,
    not_auditable_reason: 'name_invalid',
  }),
  siteName('dall-e-3'),
])

function serve(answer: SiteModelList) {
  return mockApi({ get: { [`${ADMIN}/site-models`]: () => ok(answer) } })
}

/** The picker with its selection held like the add dialog holds it. */
function renderPicker(onChange = vi.fn()) {
  function Harness() {
    const [selected, setSelected] = useState<string[]>([])
    return (
      <SiteNamePicker
        group=''
        selected={selected}
        onChange={(names) => {
          onChange(names)
          setSelected(names)
        }}
      />
    )
  }
  renderWithClient(<Harness />)
  return onChange
}

// jsdom has no layout: the virtualized list measures its scroll element
// through offsetHeight/offsetWidth, which this scoped mock provides.
const LIST_HEIGHT = 400
let restoreSize: () => void = () => undefined
beforeEach(() => {
  const height = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'offsetHeight'
  )
  const width = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'offsetWidth'
  )
  Object.defineProperty(HTMLElement.prototype, 'offsetHeight', {
    configurable: true,
    get: () => LIST_HEIGHT,
  })
  Object.defineProperty(HTMLElement.prototype, 'offsetWidth', {
    configurable: true,
    get: () => 600,
  })
  restoreSize = () => {
    if (height) {
      Object.defineProperty(HTMLElement.prototype, 'offsetHeight', height)
    }
    if (width) {
      Object.defineProperty(HTMLElement.prototype, 'offsetWidth', width)
    }
  }
})

afterEach(() => {
  restoreSize()
  vi.restoreAllMocks()
})

describe('site name picker', () => {
  it('selects every pickable name of a group with its box and clears them again', async () => {
    serve(list([FLASH, OTHER]))
    const onChange = renderPicker()
    const groupBox = await screen.findByRole('checkbox', {
      name: 'Select all names of gemini-3.8-flash',
    })

    await userEvent.click(groupBox)

    expect(onChange).toHaveBeenLastCalledWith([
      '[按次]gemini-3.8-flash',
      '[Build]gemini-3.8-flash',
    ])
    expect(groupBox).toHaveAttribute('aria-checked', 'true')

    await userEvent.click(groupBox)

    expect(onChange).toHaveBeenLastCalledWith([])
    expect(groupBox).toHaveAttribute('aria-checked', 'false')
  })

  it('shows a group as mixed when only some of its names are selected', async () => {
    serve(list([FLASH, OTHER]))
    renderPicker()

    await userEvent.click(
      await screen.findByRole('checkbox', { name: '[按次]gemini-3.8-flash' })
    )

    expect(
      screen.getByRole('checkbox', {
        name: 'Select all names of gemini-3.8-flash',
      })
    ).toHaveAttribute('aria-checked', 'mixed')
  })

  it('selects exactly the auditable names without a target in one click', async () => {
    serve(list([FLASH, OTHER]))
    const onChange = renderPicker()

    await userEvent.click(
      await screen.findByRole('button', {
        name: 'Select all not yet added (3)',
      })
    )

    expect(onChange).toHaveBeenLastCalledWith([
      '[按次]gemini-3.8-flash',
      '[Build]gemini-3.8-flash',
      'dall-e-3',
    ])
  })

  it('narrows the rows to names matching the search', async () => {
    serve(list([FLASH, OTHER]))
    renderPicker()
    await screen.findByRole('checkbox', { name: 'dall-e-3' })

    await userEvent.type(
      screen.getByRole('textbox', { name: 'Search names or models' }),
      'dall'
    )

    expect(screen.getByRole('checkbox', { name: 'dall-e-3' })).toBeVisible()
    expect(
      screen.queryByRole('checkbox', { name: '[按次]gemini-3.8-flash' })
    ).not.toBeInTheDocument()
  })

  it('disables an invalid name and says why', async () => {
    serve(list([FLASH, OTHER]))
    renderPicker()

    const box = await screen.findByRole('checkbox', {
      name: 'my model with spaces',
    })

    expect(box).toHaveAttribute('aria-disabled', 'true')
    expect(
      screen.getByText(
        'The name is too long or has spaces, so it cannot be audited'
      )
    ).toBeVisible()
  })

  it('marks a name that is already added and does not offer it', async () => {
    serve(list([FLASH, OTHER]))
    renderPicker()

    const box = await screen.findByRole('checkbox', {
      name: 'gemini-3.8-flash',
    })
    const row = box.closest('[data-row-index]') as HTMLElement

    expect(within(row).getByText('Already added')).toBeVisible()
    expect(box).toHaveAttribute('aria-disabled', 'true')
  })

  it("describes each name's box with the channels and upstream models behind it, for keyboard and screen-reader users", async () => {
    serve(list([FLASH, OTHER]))
    renderPicker()

    expect(
      await screen.findByRole('checkbox', { name: '[按次]gemini-3.8-flash' })
    ).toHaveAccessibleDescription('1 channels; kiro-a → gemini-3.8-flash')
  })

  it('moves between rows with the arrow keys and toggles with Space', async () => {
    serve(list([FLASH, OTHER]))
    const onChange = renderPicker()
    const groupBox = await screen.findByRole('checkbox', {
      name: 'Select all names of gemini-3.8-flash',
    })
    groupBox.focus()

    await userEvent.keyboard('{ArrowDown}')
    const first = screen.getByRole('checkbox', {
      name: '[按次]gemini-3.8-flash',
    })
    await waitFor(() => expect(first).toHaveFocus())
    await userEvent.keyboard(' ')

    expect(onChange).toHaveBeenLastCalledWith(['[按次]gemini-3.8-flash'])
    expect(first).toHaveAttribute('aria-checked', 'true')
  })

  it('puts the tab stop on the first box that can be ticked', async () => {
    const added = group('gemini-3.5-flash', [
      siteName('gemini-3.5-flash', {
        target: {
          id: 4,
          enabled: true,
          pending_enable: false,
          quick_check: false,
        },
      }),
    ])
    serve(list([added, FLASH]))
    renderPicker()

    const pickable = await screen.findByRole('checkbox', {
      name: 'Select all names of gemini-3.8-flash',
    })

    expect(pickable).toHaveAttribute('tabindex', '0')
    expect(
      screen.getByRole('checkbox', {
        name: 'Select all names of gemini-3.5-flash',
      })
    ).not.toHaveAttribute('tabindex', '0')
  })

  it('renders only the visible rows of a list of 2000 names', async () => {
    const names = Array.from({ length: 2000 }, (_, i) =>
      siteName(`[按次]model-${i}`)
    )
    serve(list([group('gemini-3.8-flash', names)]))
    renderPicker()

    await screen.findByRole('checkbox', { name: '[按次]model-0' })

    const rows = screen
      .getByRole('group', { name: 'Site model names' })
      .querySelectorAll('[data-row-index]')
    expect(rows.length).toBeGreaterThan(0)
    expect(rows.length).toBeLessThanOrEqual(40)
    expect(
      screen.queryByRole('checkbox', { name: '[按次]model-1999' })
    ).not.toBeInTheDocument()
  })
})
