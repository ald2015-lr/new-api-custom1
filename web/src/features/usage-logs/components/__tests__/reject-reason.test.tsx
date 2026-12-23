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
import { afterEach, describe, expect, test } from 'vitest'

import type { UsageLog } from '../../data/schema'
import type { LogOtherData } from '../../types'
import { DetailsDialog } from '../dialogs/details-dialog'

const queryClients: QueryClient[] = []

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
  }
): void {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const freshAt = Date.now() + 60_000
  queryClient.setQueryData(['status'], {}, { updatedAt: freshAt })
  queryClients.push(queryClient)

  render(
    <QueryClientProvider client={queryClient}>
      <DetailsDialog
        log={makeLog(other)}
        isAdmin={isAdmin}
        isRoot={false}
        open
        onOpenChange={() => undefined}
      />
    </QueryClientProvider>
  )
}

afterEach(() => {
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
  test.each([
    ['refusal', 'Reject Reason', /the model refused to answer/],
    ['content_filter', 'Reject Reason', /content filter blocked this answer/],
    ['prompt_blocked', 'Reject Reason', /the model did not start to answer/],
    // Nothing was refused, so the heading does not say so.
    ['empty_answer', 'Reason', /^The model returned no content\./],
  ])(
    'explains %s to the log owner under "%s"',
    (code, heading, explanation) => {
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

  test('shows administrators the raw reason under the explanation', () => {
    renderDetails(true, REFUSED)

    expect(screen.getByText(/the model refused to answer/)).toBeInTheDocument()
    expect(screen.getByText('Original value')).toBeInTheDocument()
    expect(screen.getByText('claude_stop_reason=refusal')).toBeInTheDocument()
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
