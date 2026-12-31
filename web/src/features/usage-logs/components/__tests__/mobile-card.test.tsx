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
  getCoreRowModel,
  useReactTable,
  type VisibilityState,
} from '@tanstack/react-table'
import { render, screen, within, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { useDataTable } from '@/components/data-table'

import { usageLogSchema, type UsageLog } from '../../data/schema'
import type { MidjourneyLog, RejectTexts } from '../../types'
import { useCommonLogsColumns } from '../columns/common-logs-columns'
import { useDrawingLogsColumns } from '../columns/drawing-logs-columns'
import { UsageLogsMobileList } from '../usage-logs-mobile-card'
import { UsageLogsProvider, useUsageLogsContext } from '../usage-logs-provider'

const longName = 'enterprise-production-failover-2026-without-any-short-alias'
const log = usageLogSchema.parse({
  id: 1,
  user_id: 2,
  created_at: 1788840000,
  type: 2,
  content: '',
  model_name: longName,
  username: 'production-admin',
  channel: 372,
  channel_name: longName,
  token_name: 'backend-production-token',
  group: 'enterprise-production',
  quota: 123456789,
  use_time: 1.5,
  prompt_tokens: 1200,
  completion_tokens: 800,
  other: JSON.stringify({
    cache_tokens: 300,
    cache_creation_tokens_5m: 200,
    model_ratio: 1,
  }),
})

function Fixture(props: {
  admin?: boolean
  visibility?: VisibilityState
  logs?: UsageLog[]
  loading?: boolean
  rejectTexts?: RejectTexts
}) {
  const columns = useCommonLogsColumns(
    props.admin ?? true,
    false,
    false,
    props.rejectTexts
  )
  const context = useUsageLogsContext()
  const table = useReactTable({
    data: props.logs ?? [log],
    columns,
    getCoreRowModel: getCoreRowModel(),
    state: { columnVisibility: props.visibility ?? {} },
  })
  return (
    <>
      <button type='button' onClick={() => context.setSensitiveVisible(false)}>
        Hide sensitive data
      </button>
      <UsageLogsMobileList
        table={table}
        logCategory='common'
        isLoading={props.loading}
      />
    </>
  )
}

function renderLogs(props: Parameters<typeof Fixture>[0] = {}) {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <UsageLogsProvider>
        <Fixture {...props} />
      </UsageLogsProvider>
    </QueryClientProvider>
  )
}

it('shows model mismatch evidence when tapping the mobile model badge', async () => {
  const user = userEvent.setup()
  renderLogs({
    logs: [
      {
        ...log,
        other: JSON.stringify({
          response_model: {
            requested_model: longName,
            upstream_model: 'mapped-model',
            returned_model: 'unexpected-model',
          },
        }),
      },
    ],
  })
  await user.click(
    screen.getByRole('button', {
      name: `Model: ${longName}, Response model: unexpected-model`,
    })
  )
  const dialog = await screen.findByRole('dialog', { name: 'Model' })
  expect(
    within(dialog).getByText('Response model: unexpected-model')
  ).toBeVisible()
  expect(within(dialog).getByText('mapped-model')).toBeVisible()
  expect(within(dialog).getByText('unexpected-model')).toBeVisible()
})

it.each([
  {
    text: 'the default text',
    rejectTexts: undefined,
    name: 'The model refused+1',
  },
  {
    text: 'the short title the administrator set',
    rejectTexts: { refusal: { label: '<i>官方</i> 限制' } },
    name: '<i>官方</i> 限制+1',
  },
])(
  'shows why an answer has no output on the card itself, with $text',
  ({ rejectTexts, name }) => {
    renderLogs({
      admin: false,
      rejectTexts,
      logs: [
        {
          ...log,
          completion_tokens: 0,
          other: JSON.stringify({ model_price: 0.3, reject_code: 'refusal' }),
        },
      ],
    })
    expect(screen.getByRole('button', { name })).toBeVisible()
  }
)

it('shows beside the log type which request of a tool chain a log is', () => {
  renderLogs({
    admin: false,
    logs: [
      {
        ...log,
        other: JSON.stringify({ tool_use: { results: 2, step: 3 } }),
      },
    ],
  })
  const tag = screen.getByTitle('Request 3 of the same question')
  expect(tag).toHaveTextContent('Tool call · #3')
  expect(tag.parentElement).toHaveTextContent('Consume')
  expect(tag.parentElement).toHaveClass('flex-wrap')
})

it('shows beside the log type what the client sent a request for', () => {
  renderLogs({
    admin: false,
    logs: [{ ...log, other: JSON.stringify({ client_task: 'follow_up' }) }],
  })
  const tag = screen.getByText('Suggest follow-ups')
  expect(tag).toHaveAttribute('title', expect.stringMatching(/ask next/))
  expect(tag.parentElement).toHaveTextContent('Consume')
  expect(tag.parentElement).toHaveClass('flex-wrap')
})

it('opens long channel text on tap and copies the complete value', async () => {
  const user = userEvent.setup()
  const copy = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue()
  renderLogs()
  await user.click(
    screen.getByRole('button', { name: `Channel: ${longName} #372` })
  )
  const dialog = await screen.findByRole('dialog', { name: 'Channel' })
  expect(within(dialog).getByText(`${longName} #372`)).toHaveClass(
    '[overflow-wrap:anywhere]'
  )
  await user.click(
    within(dialog).getByRole('button', { name: 'Copy to clipboard' })
  )
  expect(copy).toHaveBeenCalledWith(`${longName} #372`)
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(
    screen.getByRole('button', { name: `Channel: ${longName} #372` })
  ).toHaveFocus()
})

it.each([false, true])(
  'copies the full mobile model name with the keyboard without opening details when there is no mapping or difference (response observed: %s)',
  async (observed) => {
    const user = userEvent.setup()
    const copy = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue()
    renderLogs({
      logs: [
        {
          ...log,
          other: observed
            ? JSON.stringify({
                response_model: {
                  requested_model: longName,
                  upstream_model: longName,
                  returned_model: longName,
                },
              })
            : log.other,
        },
      ],
    })
    const button = screen.getByRole('button', { name: `Model: ${longName}` })
    const modelText = within(button).getByText(longName)
    expect(modelText).toHaveClass(
      'line-clamp-2',
      'leading-5',
      '[overflow-wrap:anywhere]'
    )
    expect(modelText.closest('[data-slot="status-badge"]')).toHaveClass(
      'max-w-full',
      'min-h-6',
      'py-px'
    )
    button.focus()
    await user.keyboard('{Enter}')
    expect(copy).toHaveBeenCalledWith(longName)
    expect(
      screen.queryByRole('dialog', { name: 'Model' })
    ).not.toBeInTheDocument()
  }
)

it('hides sensitive names and disables full-text inspection when privacy is enabled', async () => {
  const user = userEvent.setup()
  renderLogs()
  await user.click(screen.getByRole('button', { name: 'Hide sensitive data' }))
  expect(screen.queryByText('production-admin')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: /Channel:/ })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: /Token:/ })
  ).not.toBeInTheDocument()
})

it('respects hidden columns and omits admin fields in the self view', () => {
  renderLogs({
    admin: false,
    visibility: { token_name: false, model_name: false },
  })
  expect(
    screen.queryByRole('button', {
      name: /Channel:|User:|Token:|Group:|Model:/,
    })
  ).not.toBeInTheDocument()
  expect(screen.queryByText('enterprise-production')).not.toBeInTheDocument()
})

it('keeps input, output and cache quantities readable without empty metric cells', () => {
  renderLogs()
  expect(screen.getByText('Input')).toBeVisible()
  expect(screen.getByText('Output')).toBeVisible()
  expect(screen.getByText(/300/)).toBeVisible()
  expect(screen.getByText('Cache ↑ 200')).toBeVisible()
})

it('shows the established empty state when no logs exist', () => {
  renderLogs({ logs: [] })
  expect(screen.getByText('No Logs Found')).toBeVisible()
})

it.each([false, true])(
  'keeps timing in the right column for streaming=%s',
  (streaming) => {
    renderLogs({
      logs: [
        {
          ...log,
          is_stream: streaming,
          use_time: 58,
          other: JSON.stringify({ frt: 58000 }),
        },
      ],
    })
    const row = screen
      .getByRole('button', { name: /^Time:/ })
      .closest('[data-slot="log-time-and-timing"]')
    expect(row).toHaveClass('grid', 'grid-cols-2')
    expect(
      screen.getByRole('button', { name: /^Time:/ }).parentElement
    ).toHaveClass('flex-col', 'justify-between')
    expect(
      within(row as HTMLElement)
        .getByText('Duration')
        .closest('.col-start-2')
    ).not.toBeNull()
    if (streaming) {
      expect(within(row as HTMLElement).getByText('First token')).toBeVisible()
    }
  }
)

it('retains the user avatar and model badge in the mobile summary', () => {
  renderLogs()
  expect(screen.getByText('P')).toBeVisible()
  const modelButton = screen.getByRole('button', { name: `Model: ${longName}` })
  expect(modelButton.querySelector('[data-slot="status-badge"]')).not.toBeNull()
})

it('omits unused token and throughput placeholders for async jobs', () => {
  renderLogs({
    logs: [
      {
        ...log,
        prompt_tokens: 0,
        completion_tokens: 0,
        other: JSON.stringify({ is_task: true }),
      },
    ],
  })
  expect(screen.getByText('Async')).toBeVisible()
  expect(screen.queryByText('Input')).not.toBeInTheDocument()
  const timing = screen
    .getByRole('button', { name: /^Time:/ })
    .closest('[data-slot="log-time-and-timing"]')
  expect(within(timing as HTMLElement).queryByText('—')).not.toBeInTheDocument()
})

it('labels a task whose result was returned in the response as synchronous', () => {
  renderLogs({
    logs: [
      {
        ...log,
        prompt_tokens: 0,
        completion_tokens: 0,
        other: JSON.stringify({ is_task: true, task_sync: true }),
      },
    ],
  })
  expect(screen.getByText('Sync')).toBeVisible()
  expect(screen.queryByText('Async')).not.toBeInTheDocument()
})

it('shows mapped model names in full when inspecting a mobile model badge', async () => {
  const user = userEvent.setup()
  renderLogs({
    logs: [
      {
        ...log,
        other: JSON.stringify({
          is_model_mapped: true,
          upstream_model_name:
            'provider-production-mapped-model-with-a-long-name',
        }),
      },
    ],
  })
  await user.click(screen.getByRole('button', { name: `Model: ${longName}` }))
  const dialog = await screen.findByRole('dialog', { name: 'Model' })
  expect(within(dialog).getByText('Actual Model')).toBeVisible()
  expect(
    within(dialog).getByText(
      'provider-production-mapped-model-with-a-long-name'
    )
  ).toBeVisible()
})

it('shows loading placeholders without displaying stale log fields', () => {
  renderLogs({ loading: true })
  expect(screen.getByRole('status', { name: 'Loading' })).toHaveAttribute(
    'aria-busy',
    'true'
  )
  expect(
    screen.queryByRole('button', { name: /^Model:/ })
  ).not.toBeInTheDocument()
})

const moderationLog = usageLogSchema.parse({
  id: 9,
  user_id: 2,
  created_at: 1788840000,
  type: 100,
  content: 'Rejected by content moderation',
  model_name: 'gpt-moderated',
  username: 'production-admin',
  channel: 372,
  channel_name: 'openai-main',
  token_name: 'backend-production-token',
  group: 'default',
  quota: 0,
  use_time: 2,
  prompt_tokens: 0,
  completion_tokens: 0,
  other: JSON.stringify({
    content_parts: [{ key: 'Rejected by content moderation' }],
    error_code: 'content_moderation_flagged',
    status_code: 400,
  }),
})

it.each([true, false])(
  'a content moderation row reads as one, admin=%s',
  (admin) => {
    const { container } = renderLogs({ admin, logs: [moderationLog] })
    expect(screen.getByText('Moderation')).toBeVisible()
    expect(screen.getByText('Rejected by content moderation')).toHaveClass(
      'text-red-600'
    )
    expect(
      screen.getByRole('button', { name: 'Model: gpt-moderated' })
    ).toBeVisible()
    expect(screen.getByText('Duration')).toBeVisible()
    expect(screen.queryByText('Input')).not.toBeInTheDocument()
    const channel = screen.queryByRole('button', { name: /^Channel:/ })
    if (admin) expect(channel).toBeVisible()
    else expect(channel).not.toBeInTheDocument()
    expect(
      container.querySelector('[data-slot="log-time-and-timing"]')
        ?.parentElement?.parentElement
    ).toHaveClass('bg-amber-50/40')
  }
)

it('labels a no-output upstream failure apart from other errors', () => {
  const errorLog = { ...log, type: 5, quota: 0, content: 'status_code=500' }
  renderLogs({
    logs: [
      { ...errorLog, id: 11 },
      {
        ...errorLog,
        id: 12,
        content: 'status_code=400, Invalid signature',
        other: JSON.stringify({ empty_failure: true }),
      },
    ],
  })
  expect(screen.getAllByText('Error')).toHaveLength(1)
  expect(screen.getAllByText('No-output failure')).toHaveLength(1)
})

const drawingLogs = [
  { id: 1, mj_id: 'task-1', action: 'IMAGINE', channel_id: 372 },
] as MidjourneyLog[]

it.each([
  { viewer: 'an administrator the channel', admin: true, shown: 1 },
  { viewer: 'a user no channel', admin: false, shown: 0 },
])('shows $viewer on a drawing log card', ({ admin, shown }) => {
  function DrawingFixture() {
    const { table } = useDataTable({
      data: drawingLogs,
      columns: useDrawingLogsColumns(admin),
    })
    return <UsageLogsMobileList table={table} logCategory='drawing' />
  }
  render(
    <QueryClientProvider client={new QueryClient()}>
      <UsageLogsProvider>
        <DrawingFixture />
      </UsageLogsProvider>
    </QueryClientProvider>
  )

  expect(screen.getByText('task-1')).toBeVisible()
  expect(screen.queryAllByText('#372')).toHaveLength(shown)
  expect(screen.queryAllByText('Channel')).toHaveLength(shown)
})
