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
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, describe, expect, test } from 'vitest'

import zh from '@/i18n/locales/zh.json'

import type { UsageLog } from '../../data/schema'
import type { LogOtherData, RejectTexts } from '../../types'
import { DetailsDialog } from '../dialogs/details-dialog'

const queryClients: QueryClient[] = []
const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { zh },
  interpolation: { escapeValue: false },
})

function makeLog(other: LogOtherData): UsageLog {
  return {
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 5,
    content: 'request rejected',
    username: 'user',
    token_name: 'token',
    model_name: 'gpt-test',
    quota: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    use_time: 0,
    is_stream: false,
    channel: 1,
    channel_name: 'channel',
    token_id: 1,
    group: 'default',
    ip: '',
    other: JSON.stringify(other),
    request_id: 'req-1',
    upstream_request_id: '',
  }
}

function renderDetails(
  isAdmin: boolean,
  other: LogOtherData = {
    admin_info: {
      reject_reason: 'blocked by channel policy',
    },
  },
  rejectTexts?: RejectTexts
): void {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const freshAt = Date.now() + 60_000
  queryClient.setQueryData(['status'], {}, { updatedAt: freshAt })
  queryClients.push(queryClient)

  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={queryClient}>
        <DetailsDialog
          log={makeLog(other)}
          isAdmin={isAdmin}
          isRoot={false}
          rejectTexts={rejectTexts}
          open
          onOpenChange={() => undefined}
        />
      </QueryClientProvider>
    </I18nextProvider>
  )
}

afterEach(async () => {
  await i18n.changeLanguage('en')
  for (const queryClient of queryClients) {
    queryClient.clear()
  }
  queryClients.length = 0
})

// The backend sends every viewer the public code and keeps the raw reason in
// admin_info. The fixture keeps admin_info for users too, so the dialog's own
// check is what hides it.
const REFUSED: LogOtherData = {
  reject_code: 'refusal',
  admin_info: {
    reject_reason: 'claude_stop_reason=refusal',
    use_channel: [9041],
  },
}

describe('usage log reject reason', () => {
  // Only the likely cause: there are several remedies, and the reason itself
  // may be wrong.
  test.each([
    [
      'refusal',
      '拒绝原因',
      '可能触发了模型官方的安全限制，模型没有正常回答，所以没有输出或中途停止。',
    ],
    [
      'content_filter',
      '拒绝原因',
      '回答可能被模型官方的内容过滤拦截了，所以没有输出或中途停止。',
    ],
    [
      'prompt_blocked',
      '拒绝原因',
      '提示词可能触发了模型官方的安全限制，模型没有开始回答。',
    ],
    // Nothing was refused, so the heading does not say so.
    ['empty_answer', '原因', '模型没有返回任何内容。'],
  ])(
    'explains %s to the log owner under "%s"',
    async (code, heading, explanation) => {
      await i18n.changeLanguage('zh')
      renderDetails(false, { reject_code: code })

      // red-500 on the dialog's background is below the 4.5:1 contrast minimum
      expect(screen.getByText(heading)).toHaveClass(
        'text-red-600',
        'dark:text-red-400'
      )
      expect(screen.getByText(explanation)).toBeInTheDocument()
    }
  )

  test('keeps the raw reason and the channel from the log owner', () => {
    renderDetails(false, REFUSED)

    expect(screen.getByText('Reject Reason')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).not.toHaveTextContent(
      /claude|refusal|9041|Channel|Original value/
    )
  })

  test.each([
    {
      name: 'default',
      rejectTexts: undefined,
      shown: /may have been triggered/,
    },
    {
      name: 'custom',
      rejectTexts: { refusal: { explanation: 'Set by the administrator' } },
      shown: 'Set by the administrator',
    },
  ])(
    'shows administrators the raw reason under the $name explanation',
    ({ rejectTexts, shown }) => {
      renderDetails(true, REFUSED, rejectTexts)

      expect(screen.getByText(shown)).toBeInTheDocument()
      expect(screen.getByText('Original value')).toBeInTheDocument()
      expect(screen.getByText('claude_stop_reason=refusal')).toBeInTheDocument()
    }
  )

  test('shows a custom explanation as written, with its line breaks and markup as text', () => {
    const explanation =
      'First line {{reason}}\n<b>second</b> & [link](https://example.com)'
    renderDetails(false, REFUSED, { refusal: { explanation } })

    const text = screen.getByText(/First line/)
    expect(text.textContent).toBe(explanation)
    expect(text).toHaveClass('whitespace-pre-wrap')
    expect(text.children).toHaveLength(0)
    expect(screen.queryByText(/may have been triggered/)).toBeNull()
    expect(screen.getByRole('dialog')).not.toHaveTextContent(/claude|9041/)
  })

  test.each([
    {
      name: 'another reason',
      texts: { empty_answer: { explanation: 'Other' } },
    },
    { name: 'the short title only', texts: { refusal: { label: 'Other' } } },
  ])('keeps the default explanation with a text for $name', ({ texts }) => {
    renderDetails(false, REFUSED, texts)

    expect(screen.getByText(/may have been triggered/)).toBeInTheDocument()
    expect(screen.queryByText('Other')).toBeNull()
  })

  test('shows no reason to the log owner for a code it does not know', () => {
    renderDetails(false, { reject_code: 'new_vendor_code' })

    expect(screen.queryByText('Reject Reason')).toBeNull()
    expect(screen.queryByText(/new_vendor_code/)).toBeNull()
  })

  test('shows the nested admin reject reason to admins', () => {
    renderDetails(true)

    expect(screen.getByText('Reject Reason')).toBeInTheDocument()
    expect(screen.getByText('blocked by channel policy')).toBeInTheDocument()
  })

  test('hides the nested admin reject reason from non-admin users', () => {
    renderDetails(false)

    expect(screen.queryByText('Reject Reason')).toBeNull()
    expect(screen.queryByText('blocked by channel policy')).toBeNull()
  })
})

// A channel that hides upstream balance errors stores the upstream's own
// answer under admin_info of the error log; the user sees only the channel's
// message in the log content.
describe('usage log upstream original error', () => {
  const hidden: LogOtherData = {
    admin_info: {
      upstream_error:
        'status_code=403, 预扣费额度失败, 用户剩余额度: ＄0.120000 (request id: upstream-req-1)',
      upstream_status_code: 403,
      upstream_error_code: 'pre_consume_token_quota_failed',
      upstream_request_id: 'upstream-req-1',
    },
  }

  test('shows the upstream original error, code and request id to admins', () => {
    renderDetails(true, hidden)

    expect(screen.getByText('Upstream original error')).toBeInTheDocument()
    expect(
      screen.getByText(
        'status_code=403, 预扣费额度失败, 用户剩余额度: ＄0.120000 (request id: upstream-req-1)'
      )
    ).toBeInTheDocument()
    expect(
      screen.getByText('pre_consume_token_quota_failed')
    ).toBeInTheDocument()
    expect(screen.getByText('upstream-req-1')).toBeInTheDocument()
  })

  test('hides the upstream original error from non-admin users', () => {
    renderDetails(false, hidden)

    expect(screen.queryByText('Upstream original error')).toBeNull()
    expect(screen.queryByText(/预扣费额度失败/)).toBeNull()
    expect(screen.queryByText('upstream-req-1')).toBeNull()
  })
})
