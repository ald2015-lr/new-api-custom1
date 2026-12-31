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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterAll, beforeAll, expect, test, vi } from 'vitest'

import { ParamOverrideEditorDialog } from '../dialogs/param-override-editor-dialog'

const ERROR_MESSAGE = 'e.g. This request does not meet access policy'

const getAnimationsDescriptor = Object.getOwnPropertyDescriptor(
  HTMLElement.prototype,
  'getAnimations'
)

beforeAll(() => {
  Object.defineProperty(HTMLElement.prototype, 'getAnimations', {
    configurable: true,
    value: () => [],
  })
})

afterAll(() => {
  if (getAnimationsDescriptor) {
    Object.defineProperty(
      HTMLElement.prototype,
      'getAnimations',
      getAnimationsDescriptor
    )
  } else {
    Reflect.deleteProperty(HTMLElement.prototype, 'getAnimations')
  }
})

async function renderPruneRules(
  conditions: { path: string; mode: string; value: string }[]
) {
  const onSave = vi.fn()
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({
        operations: [
          { mode: 'prune_objects', path: 'messages', value: { conditions } },
        ],
      })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  // Wait for the dialog's opening autofocus before testing user-driven focus.
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Visual' })).toHaveFocus()
  )
  return onSave
}

test('clearing and retyping a prune path keeps focus on that row and leaves the next rule unchanged', async () => {
  const user = userEvent.setup()
  const onSave = await renderPruneRules([
    { path: 'a', mode: 'full', value: 'x' },
    { path: 'b', mode: 'full', value: 'y' },
  ])
  const firstPath = screen.getByDisplayValue('a')
  await user.clear(firstPath)
  expect(firstPath).toHaveValue('')
  expect(firstPath).toHaveFocus()
  expect(screen.getByDisplayValue('b')).toBeVisible()
  await user.type(firstPath, 'z')
  expect(firstPath).toHaveFocus()
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        mode: 'prune_objects',
        path: 'messages',
        value: {
          conditions: [
            { path: 'z', mode: 'full', value: 'x' },
            { path: 'b', mode: 'full', value: 'y' },
          ],
        },
      },
    ],
  })
})

test('a newly added prune condition stays editable after deleting another row and survives duplication and JSON round-trip', async () => {
  const user = userEvent.setup()
  const onSave = await renderPruneRules([
    { path: 'type', mode: 'full', value: 'legacy' },
  ])
  await user.click(screen.getAllByRole('button', { name: 'Add Condition' })[0])
  const paths = screen.getAllByPlaceholderText('type')
  expect(paths).toHaveLength(2)
  await user.type(paths[1], 'role')
  await user.click(screen.getAllByRole('combobox', { name: 'Match Mode' })[1])
  await user.click(screen.getByRole('option', { name: 'Regex' }))
  await user.type(
    screen.getAllByRole('textbox', { name: 'Match Value (optional)' })[1],
    '(?i)^tool$'
  )
  // The first Delete button belongs to the whole operation.
  await user.click(screen.getAllByRole('button', { name: 'Delete' })[1])
  expect(paths[1]).toBeInTheDocument()
  expect(screen.getAllByPlaceholderText('type')).toHaveLength(1)
  await user.click(screen.getByRole('button', { name: 'Duplicate' }))
  await user.click(screen.getByRole('button', { name: 'JSON Text' }))
  await user.click(screen.getByRole('button', { name: 'Visual' }))
  await user.click(screen.getByRole('button', { name: 'Save' }))
  const expected = {
    mode: 'prune_objects',
    path: 'messages',
    value: {
      conditions: [{ path: 'role', mode: 'regex', value: '(?i)^tool$' }],
    },
  }
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [expected, expected],
  })
})

test('switching prune simple and advanced modes retains unfinished rows but saving omits empty paths', async () => {
  const user = userEvent.setup()
  const onSave = await renderPruneRules([
    { path: 'a', mode: 'regex', value: '^x$' },
    { path: 'b', mode: 'full', value: 'y' },
  ])
  await user.clear(screen.getByDisplayValue('a'))
  await user.click(screen.getByRole('button', { name: 'Simple' }))
  await user.click(screen.getByRole('button', { name: 'Advanced' }))
  const paths = screen.getAllByPlaceholderText('type')
  expect(paths).toHaveLength(2)
  expect(paths[0]).toHaveValue('')
  expect(paths[1]).toHaveValue('b')
  expect(
    screen.getAllByRole('combobox', { name: 'Match Mode' })[0]
  ).toHaveValue('Regex')
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        mode: 'prune_objects',
        path: 'messages',
        value: { conditions: [{ path: 'b', mode: 'full', value: 'y' }] },
      },
    ],
  })
  expect(paths[0]).toBeInTheDocument()
})

test('saving an unfinished prune rule is blocked without discarding the draft', async () => {
  const user = userEvent.setup()
  const onSave = await renderPruneRules([])
  await user.click(screen.getAllByRole('button', { name: 'Add Condition' })[0])
  const path = screen.getByPlaceholderText('type')
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).not.toHaveBeenCalled()
  expect(path).toBeVisible()
  await user.type(path, 'role')
  await user.type(
    screen.getByRole('textbox', { name: 'Match Value (optional)' }),
    'tool'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).toHaveBeenCalledOnce()
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        mode: 'prune_objects',
        path: 'messages',
        value: { conditions: [{ path: 'role', mode: 'full', value: 'tool' }] },
      },
    ],
  })
})

test('an imported prune rule with an explicit empty type is preserved when saved unchanged', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn()
  const payload = {
    operations: [
      { mode: 'prune_objects', path: 'messages', value: { type: '' } },
    ],
  }
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify(payload)}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).toHaveBeenCalledOnce()
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual(payload)
})

test('selecting Regex saves a literal Go pattern with the condition flags', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn()
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({
        operations: [
          {
            mode: 'set',
            path: 'matched',
            value: true,
            conditions: [{ path: 'model', mode: 'full', value: 'gpt' }],
          },
        ],
      })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  await user.click(screen.getByRole('button', { name: 'Expand All' }))
  const mode = screen.getByRole('combobox', { name: 'Match Mode' })
  await user.click(mode)
  expect(mode).toHaveAttribute('aria-expanded', 'true')
  await user.click(screen.getByRole('option', { name: 'Regex' }))
  expect(mode).toHaveValue('Regex')
  const pattern = String.raw`(?i)^gpt-\d`
  fireEvent.change(screen.getByRole('textbox', { name: 'Match Value' }), {
    target: { value: pattern },
  })
  await user.click(screen.getByRole('switch', { name: 'Invert match' }))
  await user.click(
    screen.getByRole('switch', { name: 'Pass when key is missing' })
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).toHaveBeenCalledOnce()
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        mode: 'set',
        path: 'matched',
        value: true,
        logic: 'OR',
        conditions: [
          {
            path: 'model',
            mode: 'regex',
            value: pattern,
            invert: true,
            pass_missing_key: true,
          },
        ],
      },
    ],
  })
})

test('importing and duplicating regex rules preserves patterns through JSON and visual modes', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn()
  const conditions = [
    ...['1e3', 'null', '[0, 1]', '"quoted"', ' padded ', ''].map((value) => ({
      path: 'model',
      mode: 'regex',
      value,
    })),
    { path: 'seed', mode: 'full', value: 1000 },
  ]
  const operation = {
    mode: 'set',
    path: 'matched',
    value: true,
    logic: 'AND',
    conditions,
  }
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({ operations: [operation] })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  await user.click(screen.getByRole('button', { name: 'Duplicate' }))
  await user.click(screen.getByRole('button', { name: 'JSON Text' }))
  await user.click(screen.getByRole('button', { name: 'Visual' }))
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).toHaveBeenCalledOnce()
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [operation, operation],
  })
})

test('prune-object conditions offer Regex and preserve literal and empty patterns when edited', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn()
  const operation = {
    mode: 'prune_objects',
    path: 'messages',
    value: {
      conditions: [{ path: 'role', mode: 'full', value: 'system' }],
    },
  }
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({ operations: [operation] })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  await user.click(screen.getByRole('combobox', { name: 'Match Mode' }))
  await user.click(screen.getByRole('option', { name: 'Regex' }))
  const matchValue = screen.getByRole('textbox', {
    name: 'Match Value (optional)',
  })
  fireEvent.change(matchValue, { target: { value: ' 1e3 ' } })
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        ...operation,
        value: {
          conditions: [{ path: 'role', mode: 'regex', value: ' 1e3 ' }],
        },
      },
    ],
  })

  await user.clear(matchValue)
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(onSave).toHaveBeenCalledTimes(2)
  expect(JSON.parse(onSave.mock.calls[1][0])).toEqual({
    operations: [
      {
        ...operation,
        value: {
          conditions: [{ path: 'role', mode: 'regex', value: '' }],
        },
      },
    ],
  })
})

test('the Claude cache preset survives a JSON round trip without turning into a body field', async () => {
  const user = userEvent.setup()
  const onSave = vi.fn()
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({
        operations: [
          {
            mode: 'sync_fields',
            from: 'header:session_id',
            to: 'json:prompt_cache_key',
          },
        ],
      })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  await user.click(
    screen.getByRole('button', { name: 'Claude prompt cache key' })
  )
  await user.click(screen.getByRole('button', { name: 'JSON Text' }))
  await user.click(screen.getByRole('button', { name: 'Visual' }))
  expect(screen.getByDisplayValue('claude_prompt_cache_key')).toHaveAttribute(
    'readonly'
  )
  expect(screen.getByDisplayValue('prompt_cache_key')).toHaveAttribute(
    'readonly'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  expect(JSON.parse(onSave.mock.calls[0][0])).toEqual({
    operations: [
      {
        mode: 'sync_fields',
        from: 'context:claude_prompt_cache_key',
        to: 'json:prompt_cache_key',
      },
    ],
  })
})

test('reopening the editor discards an unsaved cache preset and allows editing the saved rule', async () => {
  const user = userEvent.setup()
  const props = {
    value: JSON.stringify({
      operations: [
        {
          mode: 'sync_fields',
          from: 'header:session_id',
          to: 'json:prompt_cache_key',
        },
      ],
    }),
    onOpenChange: vi.fn(),
    onSave: vi.fn(),
  }
  const { rerender } = render(<ParamOverrideEditorDialog {...props} open />)
  await user.click(
    screen.getByRole('button', { name: 'Claude prompt cache key' })
  )
  rerender(<ParamOverrideEditorDialog {...props} open={false} />)
  rerender(<ParamOverrideEditorDialog {...props} open />)
  expect(screen.getByDisplayValue('session_id')).not.toHaveAttribute('readonly')
  expect(screen.getByDisplayValue('prompt_cache_key')).not.toHaveAttribute(
    'readonly'
  )
  expect(props.onSave).not.toHaveBeenCalled()
})

test('a saved context source keeps its read-only fields with the prefix casing and spacing accepted by the relay', () => {
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({
        operations: [
          {
            mode: 'sync_fields',
            from: 'CONTEXT: claude_prompt_cache_key',
            to: 'json:prompt_cache_key',
          },
        ],
      })}
      onOpenChange={vi.fn()}
      onSave={vi.fn()}
    />
  )
  expect(screen.getByDisplayValue('claude_prompt_cache_key')).toHaveAttribute(
    'readonly'
  )
  expect(screen.getByDisplayValue('prompt_cache_key')).toHaveAttribute(
    'readonly'
  )
})

function renderEditor(value: unknown) {
  const onSave = vi.fn()
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify(value)}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  return {
    user: userEvent.setup(),
    save: async () => {
      await userEvent.click(screen.getByRole('button', { name: 'Save' }))
      return JSON.parse(onSave.mock.lastCall?.[0])
    },
  }
}

test('conditions written as an object stay on the rule when it is saved in the visual editor', async () => {
  const { save } = renderEditor({
    operations: [
      {
        mode: 'return_error',
        value: 'blocked',
        logic: 'AND',
        conditions: { model: 'gpt-4o', stream: true },
      },
    ],
  })
  expect(screen.getByText('model')).toBeVisible()

  expect(await save()).toEqual({
    operations: [
      {
        mode: 'return_error',
        value: 'blocked',
        logic: 'AND',
        conditions: [
          { path: 'model', mode: 'full', value: 'gpt-4o' },
          { path: 'stream', mode: 'full', value: true },
        ],
      },
    ],
  })
})

test.each([
  [
    'an unknown match mode',
    {
      operations: [
        {
          mode: 'delete',
          path: 'user',
          conditions: [{ path: 'model', mode: 'Prefix', value: 'gpt' }],
        },
      ],
    },
  ],
  [
    'conditions that are neither a list nor an object',
    { operations: [{ mode: 'delete', path: 'user', conditions: 'model' }] },
  ],
  [
    'fields next to the rules',
    { temperature: 0, operations: [{ mode: 'delete', path: 'user' }] },
  ],
])(
  'rules with %s are edited as JSON instead of losing them',
  async (_, value) => {
    const error = vi.spyOn(toast, 'error')
    const { user, save } = renderEditor(value)
    const json = screen.getByRole('textbox', { name: 'Advanced text editing' })

    await user.click(screen.getByRole('button', { name: 'Visual' }))

    expect(error).toHaveBeenCalledOnce()
    expect(json).toBeVisible()
    expect(await save()).toEqual(value)
  }
)

test('strings that look like JSON or have outer spaces are saved as the same strings', async () => {
  const override = {
    operations: [
      ...['12345678901234567890', '8', 'true', 'null', '"quoted"', '\nend'].map(
        (value) => ({ mode: 'set', path: 'user', value })
      ),
      { mode: 'set', path: 'seed', value: 8 },
      { mode: 'return_error', value: '404' },
      { mode: 'prune_objects', path: 'messages', value: '1' },
      {
        mode: 'delete',
        path: 'user',
        logic: 'OR',
        conditions: [
          { path: 'user', mode: 'full', value: '12345' },
          { path: 'seed', mode: 'full', value: 12345 },
        ],
      },
    ],
  }
  const { user, save } = renderEditor(override)
  expect(await save()).toEqual(override)

  await user.click(screen.getByRole('button', { name: 'JSON Text' }))
  await user.click(screen.getByRole('button', { name: 'Visual' }))
  expect(await save()).toEqual(override)
})

test('a number typed as the custom error message or the pruned type is saved as text', async () => {
  const { user, save } = renderEditor({
    operations: [
      { mode: 'return_error', value: 'x' },
      { mode: 'prune_objects', path: 'messages', value: 'y' },
    ],
  })
  const message = screen.getByPlaceholderText(ERROR_MESSAGE)
  await user.clear(message)
  await user.type(message, '404')
  expect(message).toHaveValue('404')
  await user.click(screen.getAllByText('#2')[0])
  const type = screen.getByPlaceholderText('redacted_thinking')
  await user.clear(type)
  await user.type(type, '1')

  expect(await save()).toEqual({
    operations: [
      { mode: 'return_error', value: '404' },
      { mode: 'prune_objects', path: 'messages', value: '1' },
    ],
  })
})

test('spaces and line breaks typed into the custom error stay where they were typed', async () => {
  const { user, save } = renderEditor({
    operations: [
      { mode: 'return_error', value: 'x' },
      { mode: 'return_error', value: { message: 'y', status_code: 403 } },
    ],
  })
  for (const rule of ['#1', '#2']) {
    await user.click(screen.getAllByText(rule)[0])
    const message = screen.getByPlaceholderText(ERROR_MESSAGE)
    await user.clear(message)
    await user.type(message, 'Not allowed.{Enter}Ask an admin')
    expect(message).toHaveValue('Not allowed.\nAsk an admin')
  }

  const text = 'Not allowed.\nAsk an admin'
  expect(await save()).toEqual({
    operations: [
      { mode: 'return_error', value: text },
      { mode: 'return_error', value: { message: text, status_code: 403 } },
    ],
  })
})

test('a custom error message of nothing but spaces cannot be saved', async () => {
  const onSave = vi.fn()
  render(
    <ParamOverrideEditorDialog
      open
      value={JSON.stringify({
        operations: [{ mode: 'return_error', value: 'x' }],
      })}
      onOpenChange={vi.fn()}
      onSave={onSave}
    />
  )
  const user = userEvent.setup()
  const message = screen.getByPlaceholderText(ERROR_MESSAGE)
  await user.clear(message)
  await user.type(message, '  ')
  await user.click(screen.getByRole('button', { name: 'Save' }))

  expect(onSave).not.toHaveBeenCalled()
})

const saved = { mode: 'delete', path: 'user' }
const edited = { mode: 'delete', path: 'metadata' }
const template = {
  description: 'Set default temperature for openai/* models.',
  path: 'temperature',
  mode: 'set',
  value: 0.7,
  conditions: [{ path: 'model', mode: 'prefix', value: 'openai/' }],
  logic: 'AND',
}

test.each([
  ['rules', { operations: [edited] }, { operations: [edited, template] }],
  ['fields', { top_p: 1 }, { top_p: 1, operations: [template] }],
])(
  'appending a template in JSON mode adds it to the %s written there',
  async (_, written, expected) => {
    const { user, save } = renderEditor({ operations: [saved] })
    await user.click(screen.getByRole('button', { name: 'JSON Text' }))
    fireEvent.input(
      screen.getByRole('textbox', { name: 'Advanced text editing' }),
      { target: { value: JSON.stringify(written) } }
    )

    await user.click(screen.getByRole('button', { name: 'Append Template' }))

    expect(await save()).toEqual(expected)
  }
)

test('appending a template to unfinished JSON leaves the text and says why', async () => {
  const error = vi.spyOn(toast, 'error')
  const { user } = renderEditor({ operations: [saved] })
  await user.click(screen.getByRole('button', { name: 'JSON Text' }))
  const json = screen.getByRole('textbox', { name: 'Advanced text editing' })
  fireEvent.input(json, { target: { value: '{"operations": [' } })

  await user.click(screen.getByRole('button', { name: 'Append Template' }))

  expect(error).toHaveBeenCalledExactlyOnceWith(
    'Parameter override must be valid JSON format'
  )
  expect(json).toHaveValue('{"operations": [')
})
