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
import { render, screen, waitFor, within } from '@testing-library/react'
import i18next from 'i18next'
import { afterEach, beforeAll, describe, expect, test } from 'vitest'

import type { UsageLog } from '../../data/schema'
import type { LogOtherData } from '../../types'
import { DetailsDialog } from '../dialogs/details-dialog'

const i18nKeys = {
  'Log Details': 'Log Details',
  Consume: 'Consume',
  'Billing Details': 'Billing Details',
  'Billing Mode': 'Billing Mode',
  'Per-token': 'Per-token',
  'Dynamic Pricing': 'Dynamic Pricing',
  'Matched Tier': 'Matched Tier',
  'Group Ratio': 'Group Ratio',
  'Total Cost': 'Total Cost',
  'Usage parameters': 'Usage parameters',
  'Free group': 'Free group',
  'Not charged to the user (free group); the channel usage still counts.':
    'Not charged to the user (free group); the channel usage still counts.',
  'Tool call': 'Tool call',
  'Request {{step}} of the same question':
    'Request {{step}} of the same question',
  '{{value}} item(s)': '{{value}} item(s)',
}

function makeLog(other: LogOtherData): UsageLog {
  return {
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 2,
    content: '',
    username: 'user',
    token_name: 'token',
    model_name: 'wan2.5-i2v-preview',
    quota: 5000,
    prompt_tokens: 0,
    completion_tokens: 0,
    use_time: 0,
    is_stream: false,
    channel: 1,
    channel_name: '',
    token_id: 1,
    group: 'default',
    ip: '',
    other: JSON.stringify(other),
    request_id: 'req-1',
    upstream_request_id: '',
  }
}

function renderDetails(
  other: LogOtherData,
  promptTokens = 0,
  isRoot = false,
  type = 2
): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const freshAt = Date.now() + 60_000
  queryClient.setQueryData(['status'], {}, { updatedAt: freshAt })
  queryClient.setQueryData(
    ['pricing'],
    { data: [], vendors: [] },
    { updatedAt: freshAt }
  )

  render(
    <QueryClientProvider client={queryClient}>
      <DetailsDialog
        log={{ ...makeLog(other), type, prompt_tokens: promptTokens }}
        isAdmin={false}
        isRoot={isRoot}
        open
        onOpenChange={() => undefined}
      />
    </QueryClientProvider>
  )
  return queryClient
}

function rowValue(label: string): string | null {
  return screen.getByText(label).nextElementSibling?.textContent ?? null
}

test('shows the recorded request and response models in log details', () => {
  const queryClient = renderDetails({
    response_model: {
      requested_model: 'requested-model',
      upstream_model: 'mapped-model',
      returned_model: 'unexpected-model',
    },
  })
  expect(screen.getByText('Response model: unexpected-model')).toBeVisible()
  expect(rowValue('Request Model')).toBe('requested-model')
  expect(rowValue('Upstream Model')).toBe('mapped-model')
  expect(screen.getByText('unexpected-model')).toBeVisible()
  queryClient.clear()
})

test('labels the upstream diagnostics that operations viewers see without calling them root only', () => {
  const queryClient = renderDetails(
    { root_info: { node_name: 'node-a', upstream_task_id: 'upstream-1' } },
    0,
    true
  )
  expect(screen.getByText('Upstream diagnostics')).toBeVisible()
  expect(screen.queryByText('Root Diagnostics')).toBeNull()
  expect(rowValue('Node Name')).toBe('node-a')
  expect(rowValue('Upstream Task ID')).toBe('upstream-1')
  queryClient.clear()
})

test('splits OpenAI cache writes into 30-minute and 12-hour rows with their prices', () => {
  const queryClient = renderDetails(
    {
      model_ratio: 5,
      completion_ratio: 4,
      group_ratio: 1,
      cache_tokens: 2000,
      cache_ratio: 0.1,
      cache_creation_tokens: 1500,
      cache_creation_ratio: 1.25,
      cache_creation_tokens_12h: 1000,
      cache_creation_ratio_12h: 2.5,
    },
    4000
  )
  expect(screen.getByText('500').previousElementSibling).toHaveTextContent(
    'Cache Write (30m)'
  )
  expect(screen.getByText('1,000').previousElementSibling).toHaveTextContent(
    'Cache Write (12h)'
  )
  expect(screen.queryByText('Cache Write')).toBeNull()
  expect(screen.getByText('$12.5/M').previousElementSibling).toHaveTextContent(
    'Cache Write (30m)'
  )
  expect(screen.getByText('$25/M').previousElementSibling).toHaveTextContent(
    'Cache Write (12h)'
  )
  queryClient.clear()
})

test('keeps one cache write row and no cache prices for OpenAI logs without 12-hour writes', () => {
  const queryClient = renderDetails(
    {
      model_ratio: 5,
      completion_ratio: 4,
      group_ratio: 1,
      cache_tokens: 2000,
      cache_ratio: 0.1,
      cache_creation_tokens: 1500,
      cache_creation_ratio: 1.25,
    },
    4000
  )
  expect(rowValue('Cache Write')).toBe('1,500')
  expect(screen.queryByText('Cache Write (30m)')).toBeNull()
  expect(screen.queryByText('Cache Creation (30m)')).toBeNull()
  expect(screen.queryByText('Cache Creation')).toBeNull()
  queryClient.clear()
})

test('shows matching GPT cache duration labels in billing details and the tier table', () => {
  const queryClient = renderDetails(
    {
      billing_mode: 'tiered_expr',
      expr_b64: btoa(
        'tier("base", p * 4 + c * 20 + cr * 0.4 + cc * 5 + cc12h * 10)'
      ),
      matched_tier: 'base',
      cache_tokens: 1418,
      cache_creation_tokens: 2133,
      billing_tokens: { p: 3, c: 972, cr: 1418, cc: 2133, cc12h: 0 },
      group_ratio: 1,
    },
    3554
  )
  expect(
    screen.getByRole('columnheader', { name: 'Cache Write (30m)' })
  ).toBeVisible()
  expect(
    screen.getByRole('columnheader', { name: 'Cache Write (12h)' })
  ).toBeVisible()
  expect(screen.getByText('$5/M').previousElementSibling).toHaveTextContent(
    'Cache Write (30m)'
  )
  expect(screen.getByText('$10/M').previousElementSibling).toHaveTextContent(
    'Cache Write (12h)'
  )
  const billable = within(
    screen.getByRole('group', { name: 'Billable token breakdown' })
  )
  expect(
    billable.getByText('Cache Write (30m)').nextElementSibling
  ).toHaveTextContent('2,133')
  expect(billable.queryByText('Cache Write')).not.toBeInTheDocument()
  queryClient.clear()
})

test('shows explicitly free cache writes as zero in the tier table', () => {
  const queryClient = renderDetails(
    {
      billing_mode: 'tiered_expr',
      expr_b64: btoa('tier("base", p * 4 + c * 20 + cc * 0 + cc12h * 0)'),
      matched_tier: 'base',
      cache_creation_tokens: 100,
    },
    200
  )
  const table = within(screen.getByRole('table'))
  expect(
    table.getByRole('columnheader', { name: 'Cache Write (30m)' })
  ).toBeVisible()
  expect(
    table.getByRole('columnheader', { name: 'Cache Write (12h)' })
  ).toBeVisible()
  expect(table.getAllByRole('cell').slice(-2)).toEqual([
    expect.objectContaining({ textContent: '$0.0000' }),
    expect.objectContaining({ textContent: '$0.0000' }),
  ])
  queryClient.clear()
})

describe('usage facts billing details', () => {
  test('shows the settled image count and a per-image price', () => {
    const queryClient = renderDetails({
      billing_mode: 'tiered_expr',
      expr_b64: btoa('tier("image", fixed(0.04)) * image_count'),
      billing_unit: 'request',
      fixed_price: 0.04,
      image_count: 2,
      matched_tier: 'image',
    })
    expect(
      screen.getByText('Billable image count').parentElement
    ).toHaveTextContent('2')
    expect(screen.getAllByText(/\/image/).length).toBeGreaterThan(0)
    queryClient.clear()
  })
  const queryClients: QueryClient[] = []

  test('shows actual billable image and cache tokens while retaining the aggregate cache count', () => {
    queryClients.push(
      renderDetails(
        {
          billing_mode: 'tiered_expr',
          expr_b64: btoa(
            'tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)'
          ),
          matched_tier: 'standard',
          cache_tokens: 300,
          image_cache_tokens: 200,
          billing_tokens: { p: 300, cr: 100, img: 400, img_cr: 200, c: 100 },
        },
        1000
      )
    )
    const billable = within(
      screen.getByRole('group', { name: 'Billable token breakdown' })
    )
    expect(
      billable.getByText('Image Cache').nextElementSibling
    ).toHaveTextContent('200')
    expect(
      billable.getByText('Cache Read').nextElementSibling
    ).toHaveTextContent('100')
    expect(billable.getByText('Image In').nextElementSibling).toHaveTextContent(
      '400'
    )
    expect(
      screen.getByText('Input Tokens').nextElementSibling
    ).toHaveTextContent('1,000')
    expect(
      screen
        .getAllByText('Cache Read')
        .some((label) => label.nextElementSibling?.textContent === '300')
    ).toBe(true)
  })

  beforeAll(() => {
    i18next.addResourceBundle('en', 'translation', i18nKeys)
  })

  afterEach(() => {
    for (const queryClient of queryClients) {
      queryClient.clear()
    }
    queryClients.length = 0
  })

  test('renders one raw-key row per usage fact before total cost', () => {
    const expression = 'tier("720P", u("seconds") * 5)'
    queryClients.push(
      renderDetails({
        group_ratio: 1,
        billing_mode: 'tiered_expr',
        expr_b64: Buffer.from(expression, 'utf8').toString('base64'),
        matched_tier: '720P',
        usage_facts: {
          resolution: '720P',
          seconds: 5,
        },
      })
    )

    expect(screen.getByText('Usage parameters')).toBeInTheDocument()
    expect(rowValue('resolution')).toBe('720P')
    expect(rowValue('seconds')).toBe('5')
    expect(rowValue('Billing Mode')).toBe('Dynamic Pricing')
    expect(rowValue('Matched Tier')).toBe('720P')

    const usageHeader = screen.getByText('Usage parameters')
    const totalCost = screen.getByText('Total Cost')
    expect(
      usageHeader.compareDocumentPosition(totalCost) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy()
  })

  test('does not render usage parameter rows when usage_facts is absent', () => {
    queryClients.push(
      renderDetails({
        group_ratio: 1,
      })
    )

    expect(screen.queryByText('Usage parameters')).toBeNull()
    expect(screen.queryByText('resolution')).toBeNull()
    expect(screen.queryByText('seconds')).toBeNull()
    expect(screen.getByText('Total Cost')).toBeInTheDocument()
  })

  test('does not render usage parameter rows when usage_facts is empty', () => {
    queryClients.push(
      renderDetails({
        group_ratio: 1,
        usage_facts: {},
      })
    )

    expect(screen.queryByText('Usage parameters')).toBeNull()
    expect(screen.queryByText('resolution')).toBeNull()
    expect(screen.queryByText('seconds')).toBeNull()
    expect(screen.getByText('Total Cost')).toBeInTheDocument()
  })
})

describe('free group billing details', () => {
  const queryClients: QueryClient[] = []

  beforeAll(() => {
    i18next.addResourceBundle('en', 'translation', i18nKeys)
  })

  afterEach(() => {
    for (const queryClient of queryClients) {
      queryClient.clear()
    }
    queryClients.length = 0
  })

  test('explains that a free-group log was not charged while keeping the real total cost', () => {
    queryClients.push(
      renderDetails({ group_ratio: 1, billing_source: 'free_group' })
    )

    expect(
      screen.getByText(
        'Not charged to the user (free group); the channel usage still counts.'
      )
    ).toBeVisible()
    expect(rowValue('Total Cost')).toBe('$0.01')
  })

  test('does not show the free group note for a wallet-billed log', () => {
    queryClients.push(
      renderDetails({ group_ratio: 1, billing_source: 'wallet' })
    )

    expect(screen.queryByText('Free group')).toBeNull()
    expect(
      screen.queryByText(
        'Not charged to the user (free group); the channel usage still counts.'
      )
    ).toBeNull()
  })
})

describe('tool call details', () => {
  test('explains why one question has several logs and which one this is', () => {
    const queryClient = renderDetails({
      tool_use: { calls: 2, results: 1, step: 3 },
    })

    expect(screen.getByText('Tool call')).toBeVisible()
    expect(screen.getByText(/This is not a duplicate charge\.$/)).toBeVisible()
    expect(rowValue('This request')).toBe('Request 3 of the same question')
    // A sentence wraps between words, also where IDs break anywhere.
    expect(screen.getByText('Request 3 of the same question')).toHaveClass(
      'break-normal'
    )
    expect(rowValue('Tool results sent back')).toBe('1 item(s)')
    expect(rowValue('Tools the model asked for')).toBe('2 item(s)')
    queryClient.clear()
  })

  test('stays in view when the log has text to copy at its end', async () => {
    const queryClient = renderDetails({
      tool_use: { calls: 1, step: 1 },
      content_parts: [{ key: 'Web search called 1 time' }],
    })

    await waitFor(() => expect(document.body).not.toHaveFocus())
    expect(document.activeElement).toContainElement(
      screen.getByText('Tool call')
    )
    queryClient.clear()
  })

  test('shows only the rows it has a value for', () => {
    const queryClient = renderDetails({ tool_use: { results: 2 } })

    expect(rowValue('Tool results sent back')).toBe('2 item(s)')
    expect(screen.queryByText('This request')).toBeNull()
    expect(screen.queryByText('Tools the model asked for')).toBeNull()
    queryClient.clear()
  })

  test.each([
    ['a consume log without tool calls', {}, 2],
    ['an error log', { tool_use: { calls: 1, step: 1 } }, 5],
  ])('leaves the section out of %s', (_name, other, type) => {
    const queryClient = renderDetails(other, 0, false, type)

    expect(screen.queryByText('Tool call')).toBeNull()
    queryClient.clear()
  })
})

describe('details of a request the client sent by itself', () => {
  test.each([
    ['title', 'Generate title', /^Many chat apps name conversations/],
    ['tags', 'Generate tags', /^Some chat apps add tags/],
    ['follow_up', 'Suggest follow-ups', /^After an answer, some chat apps/],
    ['summary', 'Compress history', /^Many clients ask the model to condense/],
  ])('explain the request and its charge (%s)', (clientTask, label, text) => {
    const queryClient = renderDetails({ client_task: clientTask })

    expect(screen.getByText(label)).toBeVisible()
    expect(screen.getByText(text)).toHaveTextContent(
      /This is not a duplicate charge\..+cheaper model/
    )
    expect(rowValue('This request')).toBe('Sent by your client')
    expect(screen.getByText('Sent by your client')).toHaveClass('break-normal')
    queryClient.clear()
  })

  test('come after the reason why the answer stopped', () => {
    const queryClient = renderDetails({
      client_task: 'title',
      reject_code: 'refusal',
    })

    const reason = screen.getByText('Reject Reason')
    const task = screen.getByText('Generate title')
    expect(
      reason.compareDocumentPosition(task) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy()
    queryClient.clear()
  })

  test.each([
    ['a consume log of a question', {}, 2],
    ['an error log', { client_task: 'title' }, 5],
  ])('are left out of %s', (_name, other, type) => {
    const queryClient = renderDetails(other, 0, false, type)

    expect(screen.queryByText('Generate title')).toBeNull()
    expect(screen.queryByText('Sent by your client')).toBeNull()
    queryClient.clear()
  })
})
