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
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { act, render, screen, within } from '@testing-library/react'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import {
  afterAll,
  afterEach,
  beforeEach,
  describe,
  expect,
  test,
  vi,
} from 'vitest'

import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import type { UsageLog } from '../../data/schema'
import { renderAuditContent } from '../../lib/format'
import type { LogOtherData } from '../../types'
import { useCommonLogsColumns } from '../columns/common-logs-columns'
import { DetailsDialog } from '../dialogs/details-dialog'

// Provider icons are unused by quota logs; their browser-only dependencies
// cannot be loaded by Vitest's Node ESM resolver.
vi.mock('@lobehub/icons', () => ({}))

vi.hoisted(() => {
  vi.stubGlobal('localStorage', {
    getItem: () => null,
    setItem: () => undefined,
    removeItem: () => undefined,
  })
})

afterAll(() => vi.unstubAllGlobals())

function QuotaLogPreview(props: { log: UsageLog; columnId?: string }) {
  const table = useReactTable({
    data: [props.log],
    columns: useCommonLogsColumns(false, false),
    getCoreRowModel: getCoreRowModel(),
  })
  const cell = table
    .getRowModel()
    .rows[0].getAllCells()
    .find((item) => item.column.id === (props.columnId ?? 'content'))
  if (!cell) throw new Error('The quota log must have this column')

  return (
    <>
      {flexRender(cell.column.columnDef.cell, cell.getContext())}
      <DetailsDialog
        log={props.log}
        isAdmin={false}
        isRoot={false}
        open
        onOpenChange={() => undefined}
      />
    </>
  )
}

const cases = [
  {
    action: 'user.quota_add',
    params: {
      target_user_id: 42,
      target_username: 'quota-owner',
      mode: 'add',
      requested_quota: 500000,
      quota: 500000,
      from: 500000,
      to: 1000000,
    },
    english:
      'Increase quota for user “quota-owner” (ID: 42) · Requested quota: $1 · $1 → $2',
    chinese: '增加用户「quota-owner」的额度（ID: 42） · 请求数额：$1 · $1 → $2',
  },
  {
    action: 'user.quota_add',
    params: { quota: 500000 },
    english:
      'Increase user quota · Target not recorded · Requested quota: $1 · Not recorded → Not recorded',
    chinese: '增加用户额度 · 目标未记录 · 请求数额：$1 · 未记录 → 未记录',
  },
  {
    action: 'user.quota_subtract',
    params: { quota: 500000 },
    english:
      'Decrease user quota · Target not recorded · Requested quota: $1 · Not recorded → Not recorded',
    chinese: '减少用户额度 · 目标未记录 · 请求数额：$1 · 未记录 → 未记录',
  },
  {
    action: 'user.quota_override',
    params: { from: 500000, to: 0 },
    english:
      'Override user quota · Target not recorded · Requested quota: $0 · $1 → $0',
    chinese: '覆盖用户额度 · 目标未记录 · 请求数额：$0 · $1 → $0',
  },
]

const quotaLog: UsageLog = {
  id: 1,
  user_id: 1,
  created_at: 1,
  type: 1,
  content: 'English export fallback',
  username: 'quota-user',
  token_name: '',
  model_name: '',
  quota: 0,
  prompt_tokens: 0,
  completion_tokens: 0,
  use_time: 0,
  is_stream: false,
  channel: 0,
  channel_name: '',
  token_id: 0,
  group: '',
  ip: '',
  request_id: 'quota-request',
  upstream_request_id: '',
  other: '',
}

describe('quota adjustment log localization', () => {
  const previousConfig = useSystemConfigStore.getState().config
  let queryClient: QueryClient

  beforeEach(() => {
    useSystemConfigStore.getState().setConfig({
      currency: { ...DEFAULT_CURRENCY_CONFIG },
    })
    queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    queryClient.setQueryData(['status'], {}, { updatedAt: Date.now() + 60_000 })
  })

  afterEach(() => {
    queryClient.clear()
    useSystemConfigStore.getState().setConfig(previousConfig)
  })

  test.each(cases)(
    '$action switches language in the preview and details',
    async (scenario) => {
      const i18n = createInstance()
      await i18n.init({
        lng: 'en',
        fallbackLng: 'en',
        resources: { en, zh },
        interpolation: { escapeValue: false },
      })
      const log: UsageLog = {
        ...quotaLog,
        other: JSON.stringify({
          op: { action: scenario.action, params: scenario.params },
        }),
      }
      render(
        <I18nextProvider i18n={i18n}>
          <QueryClientProvider client={queryClient}>
            <QuotaLogPreview log={log} />
          </QueryClientProvider>
        </I18nextProvider>
      )

      // The modal makes the table preview inert, but both remain rendered.
      expect(screen.getAllByText(scenario.english)).toHaveLength(2)
      expect(
        within(screen.getByRole('dialog')).getByText(scenario.english)
      ).toBeInTheDocument()
      await act(() => i18n.changeLanguage('zh'))
      expect(screen.getAllByText(scenario.chinese)).toHaveLength(2)
      expect(
        within(screen.getByRole('dialog')).getByText(scenario.chinese)
      ).toBeInTheDocument()
      expect(screen.queryByText('English export fallback')).toBeNull()
      if ('target_user_id' in scenario.params) {
        const dialog = within(screen.getByRole('dialog'))
        expect(dialog.getByText('quota-owner')).toBeVisible()
        expect(dialog.getByText('调整前额度')).toBeVisible()
        expect(dialog.getByText('调整后额度')).toBeVisible()
      }
    }
  )

  test.each([
    {
      name: 'a commission without audit info is not called a historical record',
      other: {
        content_parts: [
          {
            key: 'Commission from a top-up of an invited user: {{quota}}',
            params: { quota: '$0.50' },
          },
        ],
      },
      historical: false,
    },
    {
      name: 'an old top-up without audit info is called a historical record',
      other: {},
      historical: true,
    },
  ])('$name', ({ other, historical }) => {
    render(
      <QueryClientProvider client={queryClient}>
        <DetailsDialog
          log={{ ...quotaLog, other: JSON.stringify(other) }}
          isAdmin
          isRoot
          open
          onOpenChange={() => undefined}
        />
      </QueryClientProvider>
    )
    expect(
      screen.queryAllByText(/^This historical record predates audit-info/)
    ).toHaveLength(historical ? 1 : 0)
  })

  test.each([
    {
      name: 'a refund for requests without output says so',
      other: {
        content_parts: [
          {
            key: 'Refund for {{count}} requests without output',
            params: { count: 3 },
          },
        ],
      },
      text: 'Refund for 3 requests without output',
    },
    {
      name: 'a refund of a task stays an async task refund',
      other: {
        task_id: 'task-1',
        content_parts: [{ key: 'The task failed', params: {} }],
      },
      text: 'Async task refund',
    },
    {
      name: 'an old refund without content parts stays an async task refund',
      other: {},
      text: 'Async task refund',
    },
  ])('$name in the list', ({ other, text }) => {
    render(
      <QueryClientProvider client={queryClient}>
        <QuotaLogPreview
          log={{ ...quotaLog, type: 6, other: JSON.stringify(other) }}
        />
      </QueryClientProvider>
    )

    expect(screen.getByTitle('Click to view full details')).toHaveTextContent(
      text
    )
  })

  test.each([
    { name: 'a refund without a model has no model badge', model: '' },
    { name: 'a refund of a task shows its model', model: 'video-model' },
  ])('$name in the list', ({ model }) => {
    render(
      <QueryClientProvider client={queryClient}>
        <QuotaLogPreview
          log={{ ...quotaLog, type: 6, model_name: model }}
          columnId='model_name'
        />
      </QueryClientProvider>
    )

    expect(
      screen.queryAllByTitle(/^Click to copy:/).map((badge) => badge.title)
    ).toEqual(model ? ['Click to copy: video-model'] : [])
  })

  test('preserves legacy formatted quota parameters and unknown-action fallback', async () => {
    const i18n = createInstance()
    await i18n.init({ lng: 'en', resources: { en } })
    const other: LogOtherData = {
      op: {
        action: 'user.quota_add',
        params: { quota: 'legacy formatted quota' },
      },
    }
    expect(renderAuditContent(other, i18n.t)).toBe(
      'Increase user quota · Target not recorded · Requested quota: legacy formatted quota · Not recorded → Not recorded'
    )
    expect(
      renderAuditContent({ op: { action: 'unknown', params: {} } }, i18n.t)
    ).toBeNull()
    expect(renderAuditContent({}, i18n.t)).toBeNull()
  })
})
