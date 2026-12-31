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
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  render,
  screen,
  within,
  waitFor,
  cleanup,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import type { ReactElement } from 'react'
import { I18nextProvider } from 'react-i18next'
import { afterEach, describe, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import viLocale from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'
import type { PermissionResourceDef } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import dayjs from '@/lib/dayjs'

import type { AuditLog } from '../api'
import { AuditLogDetailsDialog } from '../components/audit-log-details-dialog'
import { buildAuditDetails } from '../lib/audit-details'

const userAgent =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/152.0.0.0 Safari/537.36'
const entry: AuditLog = {
  event_id: 'audit-event-1',
  user_id: 1,
  username: 'root',
  actor_role: 100,
  created_at: 1788600600,
  category: 'operation',
  action: 'channel.update',
  token_ref: '',
  ip: '::1',
  user_agent: userAgent,
  method: 'PUT',
  route: '/api/channel/',
  status: 200,
  success: true,
  request_id: '20260905092951096890008268d9d6b7oeNCj3',
  content: 'Updated channel batch (ID: 42)',
  other: {
    admin_info: {
      admin_id: 1,
      admin_username: 'root',
      admin_role: 100,
      auth_method: 'session',
    },
    op: {
      action: 'channel.update',
      params: { id: 42, name: 'batch', changed_fields: [] },
    },
  },
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it.each([
  [100, 'root'],
  [10, 'admin'],
  [1, 'user'],
] as const)('keeps role %i as %s in Chinese', async (role, label) => {
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  const log = {
    ...entry,
    actor_role: role,
    other: {
      admin_info: { admin_username: 'literal-name', admin_role: role },
      op: { action: 'channel.update', params: { id: 42, name: 'batch' } },
    },
  }
  renderWithQueryClient(
    <I18nextProvider i18n={i18n}>
      <AuditLogDetailsDialog entry={log} />
    </I18nextProvider>
  )
  await userEvent.click(screen.getByRole('button', { name: '详情' }))
  const dialog = await screen.findByRole('dialog', { name: '日志详情' })
  expect(within(dialog).getByText(label)).toBeVisible()
  expect(within(dialog).getByText('literal-name (ID: 1)')).toBeVisible()
})

it('uses the returned authentication method for personal access records', async () => {
  const { dialog } = await openDetails({
    ...entry,
    auth_method: 'access_token',
  })
  expect(within(dialog).getByText('Access Token')).toBeVisible()
  expect(within(dialog).queryByText('Session')).not.toBeInTheDocument()
})

it.each([
  ['token.create', '创建 API 令牌「1」（ID: 11）'],
  ['token.update', '更新 API 令牌「1」（ID: 11）'],
  ['token.status_update', '更新 API 令牌「1」（ID: 11）'],
  ['token.delete', '删除 API 令牌「1」（ID: 11）'],
  ['token.delete_batch', '批量删除 API 令牌'],
  ['token.key_view', '查看 API 令牌「1」的密钥（ID: 11）'],
  ['token.key_view_batch', '批量查看 API 令牌密钥'],
])('localizes the neutral event summary for %s', async (action, summary) => {
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  const detail = buildAuditDetails(
    {
      ...entry,
      category: 'security',
      action,
      content: '',
      other: { op: { action, params: { id: 11, name: '1' } } },
    },
    i18n.t
  )
  expect(detail.summary).toBe(summary)
})

// The backend records these actions with exactly these parameters and never
// a key, password or token value.
it.each([
  [
    'fingerprint.audit_account.create',
    { account_id: 7, user_id: 42, token_id: 91, group: 'vip' },
    '创建指纹审计账号 7（用户 42，分组 vip）',
  ],
  [
    'fingerprint.audit_account.rotate',
    { account_id: 8, user_id: 43, token_id: 92, group: 'vip' },
    '将分组 vip 的指纹审计账号轮换为账号 8（用户 43）',
  ],
  [
    'fingerprint.audit_account.retire',
    { account_id: 7, user_id: 42, token_id: 91, group: 'vip' },
    '停用指纹审计账号 7（用户 42，分组 vip）',
  ],
  [
    'fingerprint.log_keys',
    { action: 'add_log_key', key_id: '1a2b3c4d' },
    '更改透明日志密钥：add_log_key',
  ],
])(
  'localizes the fingerprint audit summary for %s',
  async (action, params, summary) => {
    const i18n = createInstance()
    await i18n.init({ lng: 'zh', resources: { zh } })
    const detail = buildAuditDetails(
      {
        ...entry,
        action,
        route: '/api/fingerprints/admin/audit-accounts',
        content: 'English export fallback',
        other: { op: { action, params } },
      },
      i18n.t
    )
    expect(detail.summary).toBe(summary)
  }
)

function fingerprintAuditEntry(
  action: string,
  params: Record<string, unknown>
): AuditLog {
  return {
    ...entry,
    action,
    route: '/api/fingerprints/admin/audit-accounts',
    content: '',
    other: { op: { action, params } },
  }
}

it('labels every parameter of the fingerprint audit account and log key actions', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })

  const account = buildAuditDetails(
    fingerprintAuditEntry('fingerprint.audit_account.rotate', {
      account_id: 8,
      user_id: 43,
      token_id: 92,
      group: 'vip',
    }),
    i18n.t
  )
  const keys = buildAuditDetails(
    fingerprintAuditEntry('fingerprint.log_keys', {
      action: 'set_anchor_key',
      key_id: '9f86d081',
    }),
    i18n.t
  )

  expect(account.fields).toEqual([
    { label: 'Audit account ID', value: 8 },
    { label: 'User ID', value: 43 },
    { label: 'Token ID', value: 92 },
    { label: 'Group', value: 'vip' },
  ])
  expect(keys.fields).toEqual([
    { label: 'Operation', value: 'set_anchor_key' },
    { label: 'Public key ID', value: '9f86d081' },
  ])
})

it('summarizes a vendor-key action by its source alone', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })

  const detail = buildAuditDetails(
    fingerprintAuditEntry('fingerprint.vendor_key.set', {
      source: 'openrouter',
    }),
    i18n.t
  )

  expect(detail.summary).toBe('Set the fingerprint vendor key of openrouter')
  expect(detail.fields).toEqual([{ label: 'Key source', value: 'openrouter' }])
})

it('does not give the fingerprint account and key labels to other actions', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })

  const detail = buildAuditDetails(
    {
      ...entry,
      other: {
        op: {
          action: 'channel.update',
          params: { id: 42, account_id: 'acct-1', key_id: 'k-1' },
        },
      },
    },
    i18n.t
  )

  expect(detail.fields).toEqual([
    { label: 'account_id', value: 'acct-1' },
    { label: 'key_id', value: 'k-1' },
  ])
})

it.each([
  ['en', en, 'Audit account ID', 'User ID', 'Public key ID'],
  ['zh', zh, '审计账号 ID', '用户 ID', '公钥 ID'],
  ['zh-TW', zhTW, '審計帳號 ID', '用戶 ID', '公鑰 ID'],
  ['fr', fr, 'ID du compte d’audit', 'ID utilisateur', 'ID de la clé publique'],
  ['ja', ja, '監査アカウント ID', 'ユーザー ID', '公開鍵 ID'],
  ['ru', ru, 'ID аккаунта аудита', 'ID пользователя', 'ID открытого ключа'],
  [
    'vi',
    viLocale,
    'ID tài khoản kiểm định',
    'ID người dùng',
    'ID khóa công khai',
  ],
] as const)(
  'labels the fingerprint account and key ids in %s',
  async (locale, resources, accountLabel, userLabel, keyLabel) => {
    const i18n = createInstance()
    await i18n.init({
      lng: locale,
      fallbackLng: false,
      resources: { [locale]: resources },
    })

    const account = buildAuditDetails(
      fingerprintAuditEntry('fingerprint.audit_account.create', {
        account_id: 7,
        user_id: 42,
      }),
      i18n.t
    )
    const keys = buildAuditDetails(
      fingerprintAuditEntry('fingerprint.log_keys', { key_id: '1a2b3c4d' }),
      i18n.t
    )

    expect(account.fields).toEqual([
      { label: accountLabel, value: 7 },
      { label: userLabel, value: 42 },
    ])
    expect(keys.fields).toEqual([{ label: keyLabel, value: '1a2b3c4d' }])
  }
)

it.each([
  [[], 'No changes'],
  [
    ['remain_quota', 'auto_groups', 'cross_group_retry'],
    'Remaining quota, Auto Group Chain, Cross-group retry',
  ],
  [['allow_user_quota_query'], 'Allow querying user quota'],
  [['novelai_anlas'], 'NovelAI Anlas'],
  [['rate_limit'], 'Rate limit'],
])(
  'describes token configuration changes %j',
  async (changedFields, expected) => {
    const { dialog } = await openDetails({
      ...entry,
      category: 'security',
      action: 'token.update',
      other: {
        op: {
          action: 'token.update',
          params: { id: 42, name: 'client', changed_fields: changedFields },
        },
      },
    })
    expect(within(dialog).getAllByText(expected).length).toBeGreaterThan(0)
  }
)

it.each([
  [1, 2, 'Enabled', 'Disabled'],
  [3, 4, 'Expired', 'Exhausted'],
])(
  'formats token status transitions %i to %i',
  async (from, to, before, after) => {
    const { dialog } = await openDetails({
      ...entry,
      category: 'security',
      action: 'token.status_update',
      other: { op: { action: 'token.status_update', params: { from, to } } },
    })
    expect(
      within(dialog).getAllByText(`${before} → ${after}`).length
    ).toBeGreaterThan(0)
  }
)

it('shows a failed token batch attempt without implying completion', async () => {
  const { dialog } = await openDetails({
    ...entry,
    category: 'security',
    action: 'token.key_view_batch',
    content: '',
    success: false,
    other: {
      op: {
        action: 'token.key_view_batch',
        params: {
          total: 101,
          requested_ids: [42],
          requested_ids_truncated: true,
        },
      },
    },
  })
  expect(within(dialog).getByText('View API token keys in batch')).toBeVisible()
  expect(within(dialog).getByText('Failed')).toBeVisible()
  expect(within(dialog).getByText('Requested token IDs')).toBeVisible()
  expect(
    within(dialog).getByText(
      'Only the first 1 IDs were recorded (101 requested)'
    )
  ).toBeVisible()
  expect(within(dialog).queryByText('Count')).not.toBeInTheDocument()
})

it('shows explicit token identity before the operator and request sections', async () => {
  const { dialog } = await openDetails({
    ...entry,
    action: 'token.create',
    other: { op: { action: 'token.create', params: { id: 11, name: '1' } } },
  })
  expect(
    within(dialog).getByText('Create API token “1” (ID: 11)')
  ).toBeVisible()
  const name = within(dialog).getByText('Token Name')
  const id = within(dialog).getByText('Token ID')
  expect(name.parentElement).toHaveTextContent('1')
  expect(id.parentElement).toHaveTextContent('11')
  expect(
    name.compareDocumentPosition(within(dialog).getByText('Request')) &
      Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  expect(within(dialog).queryByText('Target')).not.toBeInTheDocument()
})

it.each([
  [{ id: 11 }, 'Create API token (ID: 11)'],
  [{ name: '1' }, 'Create API token “1”'],
  [{}, 'Create API token · Target not recorded'],
])(
  'describes incomplete token targets without inventing values (%j)',
  async (params, summary) => {
    const { dialog } = await openDetails({
      ...entry,
      action: 'token.create',
      other: { op: { action: 'token.create', params } },
    })
    expect(within(dialog).getByText(summary)).toBeVisible()
  }
)

it('distinguishes unchanged state from missing change metadata', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en' })
  const unchanged = buildAuditDetails(
    {
      ...entry,
      action: 'token.status_update',
      other: {
        op: { action: 'token.status_update', params: { from: 1, to: 1 } },
      },
    },
    i18n.t
  )
  const missing = buildAuditDetails(
    {
      ...entry,
      action: 'token.update',
      other: { op: { action: 'token.update', params: {} } },
    },
    i18n.t
  )
  expect(unchanged.tokenOperation?.description).toBe('State unchanged: Enabled')
  expect(missing.tokenOperation?.description).toBe(
    'Field change details were not recorded'
  )
})

it('does not present recorded changes as completed when the operation failed', async () => {
  const { dialog } = await openDetails({
    ...entry,
    success: false,
    action: 'token.update',
    other: {
      op: {
        action: 'token.update',
        params: {
          id: 11,
          name: 'production',
          changed_fields: ['remain_quota'],
        },
      },
    },
  })
  expect(within(dialog).getByText('Failed')).toBeVisible()
  expect(within(dialog).queryByText('Changed Fields')).not.toBeInTheDocument()
  expect(within(dialog).queryByText(/Changed fields:/)).not.toBeInTheDocument()
})

it('renders batch IDs compactly, copies the full list and preserves an empty result', async () => {
  const user = userEvent.setup()
  const copy = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue()
  const { dialog } = await openDetails({
    ...entry,
    action: 'token.key_view_batch',
    other: {
      op: {
        action: 'token.key_view_batch',
        params: {
          total: 3,
          count: 0,
          requested_ids: [11, 11, 12],
          returned_ids: [],
        },
      },
    },
  })
  expect(within(dialog).getByText('11, 11, 12')).toBeVisible()
  expect(
    within(dialog).getByText('Returned token IDs').parentElement
  ).toHaveTextContent('None')
  expect(
    within(dialog).getByText('Returned keys').parentElement
  ).toHaveTextContent('0')
  await user.click(
    within(dialog).getByRole('button', { name: 'Copy Requested token IDs' })
  )
  expect(copy).toHaveBeenCalledWith('11, 11, 12')
})

function renderWithQueryClient(ui: ReactElement) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

async function openDetails(log: AuditLog = entry) {
  renderWithQueryClient(<AuditLogDetailsDialog entry={log} />)
  const trigger = screen.getByRole('button', { name: 'Details' })
  trigger.focus()
  await userEvent.keyboard('{Enter}')
  return {
    trigger,
    dialog: await screen.findByRole('dialog', { name: 'Log Details' }),
  }
}

it('renders the channel update as a readable summary and compact operation rows without JSON or empty token fields', async () => {
  const { dialog } = await openDetails()
  expect(
    within(dialog).getByText('Updated channel batch (ID: 42)')
  ).toBeVisible()
  expect(
    within(dialog).getByText('Field change details were not recorded')
  ).toBeVisible()
  expect(within(dialog).getByText('root')).toBeVisible()
  expect(within(dialog).getByText('Session')).toBeVisible()
  expect(within(dialog).getByText(userAgent)).toBeVisible()
  expect(within(dialog).queryByText('Token identifier')).not.toBeInTheDocument()
  expect(
    within(dialog).queryByRole('button', { name: /Expand|Collapse/ })
  ).not.toBeInTheDocument()
  expect(dialog.querySelector('pre')).not.toBeInTheDocument()
  expect(dialog).not.toHaveTextContent('changed_fields')
})

it('aligns every request field in the same label and value columns', async () => {
  const { dialog } = await openDetails({
    ...entry,
    token_ref: 'token-fingerprint',
  })
  for (const label of [
    'Method',
    'HTTP',
    'IP',
    'Client',
    'Route',
    'Request ID',
    'Token identifier',
  ]) {
    const row = within(dialog).getByText(label, { exact: true }).parentElement
    expect(row).toHaveClass(
      'grid',
      'grid-cols-[5.25rem_minmax(0,1fr)]',
      'sm:grid-cols-[7rem_minmax(0,1fr)]'
    )
  }
})

it('shows long values in full, copies the complete identifier, and restores focus when dismissed', async () => {
  const user = userEvent.setup()
  const writeText = vi
    .spyOn(navigator.clipboard, 'writeText')
    .mockResolvedValue()
  const requestId = `request-${'x'.repeat(100)}`
  const { trigger, dialog } = await openDetails({
    ...entry,
    request_id: requestId,
  })
  expect(within(dialog).getByText(requestId)).toBeVisible()
  expect(within(dialog).getByText(requestId)).not.toHaveClass('truncate')
  expect(
    within(dialog).queryByRole('button', { name: /Expand|Collapse/ })
  ).not.toBeInTheDocument()
  await user.click(
    within(dialog).getByRole('button', { name: 'Copy Request ID' })
  )
  expect(writeText).toHaveBeenCalledWith(requestId)
  expect(within(dialog).getByText(userAgent)).toBeVisible()
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  await waitFor(() => expect(trigger).toHaveFocus())
})

it.each([
  [
    'channel.status_update',
    { id: 42, status: 2, changed: false },
    ['Disabled', 'No'],
  ],
  [
    'channel.status_update_batch',
    { count: 0, total: 3, status: 1 },
    ['Enabled', '0 / 3'],
  ],
  ['user.create', { username: 'alice', role: 10 }, ['admin', 'alice']],
  [
    'user.invite_abuse_ban',
    { kind: 'invitee', inviter_id: 88996, invite_count: 57 },
    ['Invitee', 'Inviter ID', '88996', 'Invited Users', '57'],
  ],
  [
    'user.register',
    { method: 'oauth:github', inviter_id: 0 },
    ['OAuth · GitHub', 'Inviter ID', '0'],
  ],
])(
  'formats known parameters for %s without losing zero or false',
  async (action, params, values) => {
    const { dialog } = await openDetails({
      ...entry,
      action,
      other: { op: { action, params } },
    })
    for (const value of values) {
      expect(
        within(dialog)
          .getAllByText(value)
          .some((node) => node.textContent === value)
      ).toBe(true)
    }
  }
)

it('translates changed field names and shows unknown nested metadata as readable fields', async () => {
  const { dialog } = await openDetails({
    ...entry,
    other: {
      op: {
        action: 'channel.update',
        params: {
          id: 42,
          name: 'batch',
          changed_fields: ['models', 'group'],
          custom: { attempts: 0, permitted: false },
        },
      },
    },
  })
  expect(within(dialog).getByText('Models, Group')).toBeVisible()
  expect(within(dialog).getByText('custom')).toBeVisible()
  expect(
    within(dialog).queryByRole('button', { name: 'custom' })
  ).not.toBeInTheDocument()
  expect(within(dialog).getByText('attempts')).toBeVisible()
  expect(within(dialog).getByText('0')).toBeVisible()
  expect(within(dialog).getByText('No')).toBeVisible()
  expect(dialog).not.toHaveTextContent('[object Object]')
  expect(dialog.querySelector('pre')).not.toBeInTheDocument()
})

it('names a change of the content moderation settings with the token the server records', async () => {
  const controller = readFileSync(
    resolve(import.meta.dirname, '../../../../../..', 'controller/channel.go'),
    'utf8'
  )
  expect(controller).toContain(
    'changedFields = append(changedFields, "content_moderation")'
  )
  const { dialog } = await openDetails({
    ...entry,
    other: {
      op: {
        action: 'channel.update',
        params: {
          id: 42,
          name: 'batch',
          changed_fields: ['models', 'content_moderation'],
        },
      },
    },
  })
  expect(within(dialog).getByText('Models, Content moderation')).toBeVisible()
})

it.each([null, undefined, '', '{broken', [], 42])(
  'preserves request details when metadata is missing or invalid (%s)',
  async (other) => {
    const { dialog } = await openDetails({
      ...entry,
      other: other as unknown as AuditLog['other'],
    })
    expect(within(dialog).getByText(entry.request_id)).toBeVisible()
    expect(within(dialog).getByText(entry.ip)).toBeVisible()
    expect(dialog).not.toHaveTextContent('{broken')
    expect(dialog.querySelector('pre')).not.toBeInTheDocument()
  }
)

it.each([
  [
    'login',
    'login',
    { method: 'password' },
    'Logged in successfully via Password',
  ],
  ['security', 'user.2fa_enable', {}, 'Enabled two-factor authentication'],
  ['access_token', 'access_token.request', {}, 'Access Token'],
])(
  'shows summary and result for %s records',
  async (category, action, params, summary) => {
    const { dialog } = await openDetails({
      ...entry,
      category,
      action,
      actor_role: 1,
      content: '',
      success: false,
      status: 403,
      other: { op: { action, params } },
    })
    expect(within(dialog).getAllByText(summary).length).toBeGreaterThan(0)
    expect(within(dialog).getByText('Failed')).toBeVisible()
    expect(within(dialog).getByText('403')).toBeVisible()
    expect(within(dialog).queryByText('root')).not.toBeInTheDocument()
    expect(within(dialog).getByText('user')).toBeVisible()
  }
)

it.each([
  [
    'a password sign-up',
    'user.register',
    { method: 'password', inviter_id: 0 },
    'Registered via Password',
  ],
  [
    'an invited OAuth sign-up',
    'user.register',
    { method: 'oauth:github', inviter_id: 42 },
    'Registered via OAuth · GitHub, invited by user ID 42',
  ],
  [
    'an inviter banned for invite abuse',
    'user.invite_abuse_ban',
    { kind: 'inviter', inviter_id: 88996, invite_count: 57 },
    'Disabled automatically for invite abuse: 57 invited users and none of them has recharged',
  ],
  [
    'an invitee banned for invite abuse',
    'user.invite_abuse_ban',
    { kind: 'invitee', inviter_id: 88996, invite_count: 57 },
    'Disabled automatically for invite abuse: the 57 users invited by user ID 88996 have not recharged',
  ],
])('summarizes %s', async (_case, action, params, summary) => {
  const { dialog } = await openDetails({
    ...entry,
    category: 'security',
    action,
    actor_role: 1,
    content: '',
    other: { op: { action, params } },
  })
  expect(within(dialog).getAllByText(summary).length).toBeGreaterThan(0)
})

it('shows the invite abuse rule as the operator instead of the disabled account', async () => {
  const { dialog } = await openDetails({
    ...entry,
    user_id: 4242,
    username: 'farmer',
    actor_role: 10,
    category: 'operation',
    action: 'user.invite_abuse_ban',
    content: '',
    other: {
      admin_info: { admin_username: 'system', auth_method: 'system' },
      op: {
        action: 'user.invite_abuse_ban',
        params: {
          id: 4242,
          username: 'farmer',
          kind: 'inviter',
          inviter_id: 4242,
          invite_count: 57,
        },
      },
    },
  })

  expect(within(dialog).getByText('farmer (ID: 4242)')).toBeVisible()
  expect(within(dialog).getAllByText('System').length).toBeGreaterThan(0)
  expect(dialog).not.toHaveTextContent('system (ID: 4242)')
  expect(within(dialog).queryByText('admin')).not.toBeInTheDocument()
  expect(within(dialog).getByText('Inviter')).toBeVisible()
})

it('shows the shared registration audit summaries in Chinese', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  renderWithQueryClient(
    <I18nextProvider i18n={i18n}>
      <AuditLogDetailsDialog
        entry={{
          ...entry,
          category: 'security',
          action: 'user.register',
          actor_role: 1,
          content: '',
          other: {
            op: {
              action: 'user.register',
              params: { method: 'password', inviter_id: 42 },
            },
          },
        }}
      />
    </I18nextProvider>
  )
  await userEvent.click(screen.getByRole('button', { name: '详情' }))
  const dialog = await screen.findByRole('dialog', { name: '日志详情' })
  expect(
    within(dialog).getAllByText(
      i18n.t('Registered via {{method}}, invited by user ID {{inviter_id}}', {
        method: i18n.t('Password'),
        inviter_id: 42,
      })
    ).length
  ).toBeGreaterThan(0)
  expect(dialog).not.toHaveTextContent('Registered via')
})

it('shows the quota target and committed balances before operator information', async () => {
  const user = userEvent.setup()
  const copy = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue()
  const { dialog } = await openDetails({
    ...entry,
    action: 'user.quota_override',
    other: {
      op: {
        action: 'user.quota_override',
        params: {
          target_user_id: 42,
          target_username: '1',
          mode: 'override',
          requested_quota: -500000,
          from: 500000,
          to: -500000,
        },
      },
    },
  })
  expect(
    within(dialog).getByText('Override quota for user “1” (ID: 42)')
  ).toBeVisible()
  const target = within(dialog).getByText('Target username')
  const operator = within(dialog).getByText('Operator')
  expect(
    target.compareDocumentPosition(operator) & Node.DOCUMENT_POSITION_FOLLOWING
  ).toBeTruthy()
  expect(within(dialog).getByText('Quota before adjustment')).toBeVisible()
  expect(within(dialog).getByText('Quota after adjustment')).toBeVisible()
  expect(within(dialog).getByText('$1')).toBeVisible()
  expect(within(dialog).getAllByText('-$1')).toHaveLength(2)
  await user.click(within(dialog).getByRole('button', { name: 'Copy User ID' }))
  expect(copy).toHaveBeenCalledWith('42')
})

it('shows failed quota attempts without claiming a balance change', async () => {
  const { dialog } = await openDetails({
    ...entry,
    success: false,
    action: 'user.quota_subtract',
    other: {
      op: {
        action: 'user.quota_subtract',
        params: {
          target_user_id: 42,
          mode: 'subtract',
          requested_quota: 500000,
          from: 1000000,
          to: 500000,
          failure_reason: 'permission_denied',
        },
      },
    },
  })
  expect(within(dialog).getByText('Failed')).toBeVisible()
  expect(within(dialog).getByText('Decrease user quota (ID: 42)')).toBeVisible()
  expect(
    within(dialog).getByText('Insufficient permission to adjust this user')
  ).toBeVisible()
  expect(within(dialog).getByText('$1')).toBeVisible()
  expect(within(dialog).queryByText('Quota before adjustment')).toBeNull()
  expect(within(dialog).queryByText('Quota after adjustment')).toBeNull()
  expect(dialog).not.toHaveTextContent('→')
})

it('distinguishes unchanged zero quota from missing or legacy balance metadata', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en' })
  const unchanged = buildAuditDetails(
    {
      ...entry,
      action: 'user.quota_override',
      other: {
        op: {
          action: 'user.quota_override',
          params: { target_user_id: 42, requested_quota: 0, from: 0, to: 0 },
        },
      },
    },
    i18n.t
  )
  expect(unchanged.summary).toBe('Override user quota (ID: 42)')
  expect(unchanged.operation?.description).toBe(
    'Requested quota: $0 · Quota unchanged · $0 → $0'
  )
  const missing = buildAuditDetails(
    {
      ...entry,
      action: 'user.quota_add',
      other: {
        op: { action: 'user.quota_add', params: { quota: '¥1.000000额度' } },
      },
    },
    i18n.t
  )
  expect(missing.summary).toContain('Target not recorded')
  expect(missing.operation?.description).toBe(
    'Requested quota: ¥1.000000额度 · Not recorded → Not recorded'
  )
  expect(missing.operation?.description).not.toContain('Quota unchanged')
  const legacy = buildAuditDetails(
    {
      ...entry,
      action: 'user.quota_override',
      other: {
        op: {
          action: 'user.quota_override',
          params: { from: 'legacy before', to: 'legacy after' },
        },
      },
    },
    i18n.t
  )
  expect(legacy.operation?.description).toContain(
    'legacy before → legacy after'
  )
})

it.each([
  [
    'redemption.delete_batch',
    '/api/redemption/batch',
    { count: 15 },
    true,
    '批量删除了 15 个兑换码',
  ],
  [
    'redemption.delete_batch',
    '/api/redemption/batch',
    { count: 0 },
    true,
    '批量删除了 0 个兑换码',
  ],
  [
    'redemption.delete',
    '/api/redemption/batch',
    {},
    true,
    '批量删除兑换码（数量未记录）',
  ],
  [
    'redemption.delete_batch',
    '/api/redemption/batch',
    {},
    false,
    '批量删除兑换码失败',
  ],
  ['redemption.delete', '/api/redemption/:id', {}, true, '删除了一个兑换码'],
])(
  'renders redemption audit %s at %s with recorded result %j',
  async (action, route, params, success, summary) => {
    const i18n = createInstance()
    await i18n.init({ lng: 'zh', resources: { zh } })
    const detail = buildAuditDetails(
      {
        ...entry,
        action,
        route,
        method: route.endsWith('/batch') ? 'POST' : 'DELETE',
        success,
        other: { op: { action, params } },
      },
      i18n.t
    )
    expect(detail.summary).toBe(summary)
  }
)

it('shows the affected count separately from requested redemption IDs', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const detail = buildAuditDetails(
    {
      ...entry,
      action: 'redemption.delete_batch',
      route: '/api/redemption/batch',
      method: 'POST',
      other: {
        op: {
          action: 'redemption.delete_batch',
          params: {
            count: 2,
            total: 4,
            requested_redemption_ids: [11, 12, 11, 999],
          },
        },
      },
    },
    i18n.t
  )
  expect(detail.summary).toBe('Batch deleted 2 redemption codes')
  expect(detail.fields).toEqual(
    expect.arrayContaining([
      { label: 'Count', value: 2 },
      { label: 'Total', value: 4 },
      { label: 'Requested redemption code IDs', value: [11, 12, 11, 999] },
    ])
  )
})

const scopeResources: PermissionResourceDef[] = [
  {
    resource: 'profile',
    label_key: 'Profile',
    actions: [
      { action: 'read', label_key: 'View', description_key: '' },
      { action: 'write', label_key: 'Edit', description_key: '' },
    ],
  },
  {
    resource: 'user',
    label_key: 'Users',
    actions: [
      { action: 'read', label_key: 'View', description_key: '' },
      { action: 'write', label_key: 'Edit', description_key: '' },
    ],
  },
]

function generatedToken(params: Record<string, unknown>): AuditLog {
  return {
    ...entry,
    category: 'security',
    action: 'access_token.generate',
    route: '/api/user/access_tokens',
    method: 'POST',
    content: '',
    other: { op: { action: 'access_token.generate', params } },
  }
}

it('describes granted scopes by label and only counts unknown ones', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const log = generatedToken({
    token_id: 3,
    name: 'deploy',
    scopes: ['profile:read', 'profile:write', 'retired:read', 'user:read'],
    expires_at: 1788600600,
    token_ref: 'd'.repeat(64),
  })
  const detail = buildAuditDetails(log, i18n.t, { scopeResources })
  expect(detail.summary).toBe('Created an access token')
  expect(detail.fields).toEqual(
    expect.arrayContaining([
      {
        label: 'Permissions',
        value: {
          Profile: 'View, Edit',
          Users: 'View',
          Other: '1 permissions are no longer available',
        },
      },
      {
        label: 'Expiration',
        value: dayjs.unix(1788600600).format('YYYY-MM-DD HH:mm:ss'),
      },
    ])
  )
  expect(JSON.stringify(detail)).not.toMatch(/profile:|user:|retired/)

  const unknown = buildAuditDetails(
    generatedToken({ scopes: ['retired:read', 'retired:write'] }),
    i18n.t,
    { scopeResources }
  )
  expect(unknown.fields).toEqual([
    { label: 'Permissions', value: '2 permissions are no longer available' },
  ])

  const unloaded = buildAuditDetails(log, i18n.t)
  expect(unloaded.summary).toBe('Created an access token')
  expect(unloaded.fields).toContainEqual({
    label: 'Permissions',
    value: '4 permissions',
  })
  expect(JSON.stringify(unloaded)).not.toMatch(/profile:|user:|retired/)
})

it('shows a token without expiry as never expiring', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const detail = buildAuditDetails(
    generatedToken({ scopes: ['profile:read'], expires_at: 0 }),
    i18n.t,
    { scopeResources }
  )
  expect(detail.fields).toContainEqual({
    label: 'Expiration',
    value: 'Never expires',
  })
})

it('shows the previous grant next to the new one after a permission change', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const detail = buildAuditDetails(
    {
      ...generatedToken({}),
      action: 'access_token.update',
      route: '/api/user/access_tokens/3',
      method: 'PATCH',
      other: {
        op: {
          action: 'access_token.update',
          params: {
            token_id: 3,
            name: 'deploy',
            scopes: ['profile:read', 'user:read'],
            previous_scopes: ['profile:read', 'retired:read'],
            token_ref: 'd'.repeat(64),
          },
        },
      },
    },
    i18n.t,
    { scopeResources }
  )
  expect(detail.summary).toBe('Changed access token permissions')
  expect(detail.fields).toEqual(
    expect.arrayContaining([
      { label: 'Permissions', value: { Profile: 'View', Users: 'View' } },
      {
        label: 'Previous permissions',
        value: {
          Profile: 'View',
          Other: '1 permissions are no longer available',
        },
      },
    ])
  )
  expect(JSON.stringify(detail)).not.toMatch(/profile:|user:|retired/)
})

it.each([
  ['user.request_detail_on', {}, 'Turned on detailed logs of user bob (ID: 7)'],
  [
    'user.request_detail_off',
    {},
    'Turned off detailed logs of user bob (ID: 7)',
  ],
  [
    'user.request_detail_delete',
    { count: 35 },
    'Deleted 35 detailed logs of user bob (ID: 7)',
  ],
])('summarizes %s', async (action, params, summary) => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const detail = buildAuditDetails(
    {
      ...entry,
      action,
      other: { op: { action, params: { username: 'bob', id: 7, ...params } } },
    },
    i18n.t
  )
  expect(detail.summary).toBe(summary)
})

it('labels account operation parameters', async () => {
  const i18n = createInstance()
  await i18n.init({ lng: 'en', resources: {} })
  const detail = buildAuditDetails(
    {
      ...entry,
      category: 'security',
      action: 'user.update',
      other: {
        op: {
          action: 'user.update',
          params: {
            legacy: true,
            revoked_access_tokens: 2,
            verification_method: 'passkey',
            password_reset: true,
            admin_permissions_updated: false,
            access_restrictions_updated: true,
            denied_group_count: 1,
            denied_model_count: 3,
            provider_id: 5,
          },
        },
      },
    },
    i18n.t
  )
  expect(detail.fields).toEqual([
    { label: 'Legacy token', value: true },
    { label: 'Revoked access tokens', value: 2 },
    { label: 'Verification method', value: 'Passkey' },
    { label: 'Reset password', value: true },
    { label: 'Admin permissions updated', value: false },
    { label: 'Usage restrictions updated', value: true },
    { label: 'Denied groups', value: 1 },
    { label: 'Denied model rules', value: 3 },
    { label: 'Provider ID', value: 5 },
  ])
})

it('loads scope labels for a generated token when its details open', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { resources: scopeResources } },
  })
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  renderWithQueryClient(
    <I18nextProvider i18n={i18n}>
      <AuditLogDetailsDialog
        entry={generatedToken({
          token_id: 3,
          name: 'deploy',
          scopes: ['profile:read', 'profile:write', 'retired:read'],
          expires_at: 0,
        })}
      />
    </I18nextProvider>
  )
  expect(get).not.toHaveBeenCalled()
  await userEvent.click(screen.getByRole('button', { name: '详情' }))
  const dialog = await screen.findByRole('dialog', { name: '日志详情' })
  expect(await within(dialog).findByText('查看, 编辑')).toBeVisible()
  expect(get).toHaveBeenCalledWith(
    '/api/user/access_tokens/scopes',
    expect.anything()
  )
  expect(within(dialog).getByText('个人资料')).toBeVisible()
  expect(within(dialog).getByText('1 项权限不在当前权限目录中')).toBeVisible()
  expect(within(dialog).getByText('永不过期')).toBeVisible()
  expect(dialog).not.toHaveTextContent(/profile:|retired/)
})

it('loads scope labels for a permission change when its details open', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { resources: scopeResources } },
  })
  const i18n = createInstance()
  await i18n.init({ lng: 'zh', resources: { zh } })
  renderWithQueryClient(
    <I18nextProvider i18n={i18n}>
      <AuditLogDetailsDialog
        entry={{
          ...generatedToken({}),
          action: 'access_token.update',
          route: '/api/user/access_tokens/3',
          method: 'PATCH',
          other: {
            op: {
              action: 'access_token.update',
              params: {
                token_id: 3,
                name: 'deploy',
                scopes: ['user:read'],
                previous_scopes: ['profile:read', 'profile:write'],
              },
            },
          },
        }}
      />
    </I18nextProvider>
  )
  await userEvent.click(screen.getByRole('button', { name: '详情' }))
  const dialog = await screen.findByRole('dialog', { name: '日志详情' })
  expect(await within(dialog).findByText('查看, 编辑')).toBeVisible()
  expect(get).toHaveBeenCalledWith(
    '/api/user/access_tokens/scopes',
    expect.anything()
  )
  expect(within(dialog).getByText('原权限')).toBeVisible()
  expect(within(dialog).getByText('用户')).toBeVisible()
  expect(dialog).not.toHaveTextContent(/profile:|user:/)
})

it('does not load scope labels for other records', async () => {
  const get = vi.spyOn(api, 'get')
  await openDetails()
  expect(get).not.toHaveBeenCalled()
})

describe('password reset and sign-in protection events', () => {
  async function englishT() {
    const i18n = createInstance()
    await i18n.init({ lng: 'en', resources: {}, nsSeparator: false })
    return i18n.t
  }

  function authEntry(
    action: string,
    params: Record<string, unknown>,
    other: Record<string, unknown> = {}
  ): AuditLog {
    return {
      ...entry,
      user_id: 0,
      username: '',
      actor_role: 1,
      category: 'login',
      action,
      content: '',
      success: false,
      other: { op: { action, params }, ...other },
    }
  }

  const reset = 'user.password_reset_request'
  const address = { email: 'user@example.com' }

  it.each([
    [
      reset,
      { ...address, outcome: 'sent' },
      'Password reset request for user@example.com: email sent',
    ],
    [
      reset,
      { ...address, outcome: 'not_registered' },
      'Password reset request for user@example.com: no account uses this address',
    ],
    [
      reset,
      { ...address, outcome: 'privileged_review_required' },
      'Password reset request for user@example.com: paused for administrator accounts until root reviews the sign-in settings',
    ],
    [
      reset,
      { ...address, outcome: 'send_failed', detail: 'smtp_error' },
      'Password reset request for user@example.com: email could not be sent',
    ],
    [
      reset,
      { ...address, outcome: 'cooldown', wait_seconds: 95 },
      'Password reset request for user@example.com: requested again too soon',
    ],
    [
      reset,
      { ...address, outcome: 'daily_limit', wait_seconds: 51234 },
      'Password reset request for user@example.com: daily limit reached',
    ],
    [
      reset,
      { ...address, outcome: 'captcha_failed', code: 'CAPTCHA_INVALID' },
      'Password reset request for user@example.com: captcha missing or incorrect',
    ],
    [
      reset,
      {
        email: '…',
        outcome: 'invalid_email',
        identifier_length: 9,
        identifier_fingerprint: '5be0c2d1',
      },
      'Password reset request for … (9 characters): invalid email address',
    ],
    [
      reset,
      { email: '', outcome: 'captcha_failed', code: 'CAPTCHA_REQUIRED' },
      'Password reset request: captcha missing or incorrect',
    ],
    ['user.password_reset', address, 'Password reset through the email link'],
    [
      'user.password_reset_failed',
      { ...address, reason: 'invalid_link' },
      'Password reset through the email link failed: invalid or expired link',
    ],
    [
      'user.password_reset_failed',
      { email: '', reason: 'invalid_request' },
      'Password reset through the email link failed: invalid request',
    ],
    [
      'user.password_reset_failed',
      { ...address, reason: 'server_error' },
      'Password reset through the email link failed: server error',
    ],
    [
      'user.login_failed',
      {
        method: 'password',
        identifier: 'alice',
        reason: 'invalid_credentials',
      },
      'Failed login as alice: wrong username or password',
    ],
    [
      'user.login_failed',
      {
        method: 'password',
        identifier: 'alice',
        reason: 'invalid_credentials',
        wait_seconds: 900,
        lock_started: true,
      },
      'Failed login as alice: wrong username or password, sign-in now locked',
    ],
    [
      'user.login_failed',
      { method: 'password', identifier: 'alice', reason: 'disabled' },
      'Failed login as alice: account disabled',
    ],
    [
      'user.login_failed',
      {
        method: 'password',
        identifier: 'alice',
        reason: 'locked',
        wait_seconds: 840,
      },
      'Failed login as alice: too many failed attempts, sign-in locked',
    ],
    [
      'user.login_failed',
      {
        method: 'password',
        identifier: 'alice',
        reason: 'captcha_failed',
        code: 'CAPTCHA_INVALID',
      },
      'Failed login as alice: captcha missing or incorrect',
    ],
    [
      'user.login_failed',
      {
        method: 'password',
        identifier: '…',
        identifier_length: 11,
        identifier_fingerprint: '3f9a0c1e',
        reason: 'invalid_credentials',
      },
      'Failed login as … (11 characters): wrong username or password',
    ],
    [
      'user.login_failed',
      { method: 'password', identifier: '', reason: 'invalid_request' },
      'Failed login: invalid request',
    ],
    [
      'user.login_failed',
      {
        method: 'oauth:oidc',
        identifier: 'root',
        reason: 'privileged_review_required',
      },
      'Failed login as root: sign-in paused for administrator accounts until root reviews the sign-in settings',
    ],
    [
      'user.login_2fa_failed',
      { method: 'password', reason: 'invalid_code' },
      'Failed two-factor verification at login: wrong code',
    ],
    [
      'user.login_2fa_failed',
      { method: 'oauth:github', reason: 'twofa_locked' },
      'Failed two-factor verification at login: two-factor authentication temporarily locked',
    ],
    [
      'user.login_2fa_failed',
      { method: 'password', reason: 'locked', wait_seconds: 600 },
      'Failed two-factor verification at login: too many failed attempts, sign-in locked',
    ],
    [
      'user.login_email_code',
      { method: 'password', email: 'alice@example.com', outcome: 'sent' },
      'Sign-in code to alice@example.com via Password: email sent',
    ],
    [
      'user.login_email_code',
      {
        method: 'password',
        email: 'alice@example.com',
        outcome: 'unconfirmed',
      },
      'Sign-in code to alice@example.com via Password: email sent, but not confirmed by the mail service',
    ],
    [
      'user.login_email_code',
      {
        method: 'oauth:github',
        email: 'alice@example.com',
        outcome: 'limit_reached',
        wait_seconds: 900,
      },
      'Sign-in code to alice@example.com via OAuth · GitHub: too many codes requested',
    ],
    [
      'user.login_email_failed',
      { method: 'password', reason: 'invalid_code', attempts_left: 4 },
      'Failed email code at login via Password: wrong code',
    ],
    [
      'user.login_email_failed',
      { method: 'password', reason: 'expired_code', attempts_left: 4 },
      'Failed email code at login via Password: code expired',
    ],
    [
      'user.login_email_bound',
      { method: 'password', email: 'alice@example.com' },
      'Added the email address alice@example.com at sign-in via Password',
    ],
    [
      'user.login_email_changed',
      { method: 'password', from: 'l***s@qq.com', to: '12***89@qq.com' },
      'Changed the email address from l***s@qq.com to 12***89@qq.com at sign-in via Password',
    ],
    [
      'user.login_unlock',
      { username: 'alice', id: 7, was_locked: true },
      'Cleared the login lock of user alice (ID: 7)',
    ],
    [
      'user.email_change',
      { username: 'alice', id: 7, from: '12***89@example.com', to: '-' },
      'Changed the email address of user alice (ID: 7): 12***89@example.com → -',
    ],
  ])('summarizes %s with %j', async (action, params, summary) => {
    const detail = buildAuditDetails(
      authEntry(action, params),
      await englishT()
    )

    expect(detail.summary).toBe(summary)
  })

  it.each([
    ['email', 'Email code'],
    ['trusted_browser', 'Trusted browser'],
  ])('names the verification method %s of a sign-in', async (method, label) => {
    const detail = buildAuditDetails(
      authEntry('login', { method: 'password', verification_method: method }),
      await englishT()
    )

    expect(detail.fields).toContainEqual({
      label: 'Verification method',
      value: label,
    })
  })

  it('labels the params of a failed sign-in and translates its reason', async () => {
    const detail = buildAuditDetails(
      authEntry('user.login_failed', {
        method: 'password',
        identifier: '…',
        identifier_length: 11,
        identifier_fingerprint: '3f9a0c1e',
        reason: 'invalid_credentials',
        wait_seconds: 900,
        lock_started: true,
      }),
      await englishT()
    )

    expect(detail.fields).toEqual([
      { label: 'Authentication Method', value: 'Password' },
      { label: 'Username or Email', value: '…' },
      { label: 'Identifier length', value: 11 },
      { label: 'Identifier fingerprint', value: '3f9a0c1e' },
      {
        label: 'Reason',
        value: 'wrong username or password, sign-in now locked',
      },
      { label: 'Wait (seconds)', value: 900 },
      { label: 'Lock started', value: true },
    ])
    expect(JSON.stringify(detail)).not.toContain('invalid_credentials')
  })

  it('labels the params of a failed reset email and translates its outcome and detail', async () => {
    const detail = buildAuditDetails(
      authEntry(reset, {
        ...address,
        outcome: 'send_failed',
        detail: 'email_ambiguous',
      }),
      await englishT()
    )

    expect(detail.fields).toEqual([
      { label: 'Email', value: 'user@example.com' },
      { label: 'Outcome', value: 'email could not be sent' },
      { label: 'Detail', value: 'email matches several accounts' },
    ])
  })

  it('labels the refusal code, the unlock result and the lookup failure', async () => {
    const t = await englishT()
    expect(
      buildAuditDetails(
        authEntry(reset, {
          ...address,
          outcome: 'captcha_failed',
          code: 'CAPTCHA_REQUIRED',
        }),
        t
      ).fields
    ).toContainEqual({ label: 'Error code', value: 'CAPTCHA_REQUIRED' })
    expect(
      buildAuditDetails(
        authEntry(reset, {
          ...address,
          outcome: 'send_failed',
          detail: 'lookup_error',
        }),
        t
      ).fields
    ).toContainEqual({ label: 'Detail', value: 'account lookup failed' })
    const unlock = buildAuditDetails(
      authEntry('user.login_unlock', {
        username: 'alice',
        id: 7,
        was_locked: false,
      }),
      t
    )
    expect(unlock.target).toBe('alice (ID: 7)')
    expect(unlock.fields).toContainEqual({ label: 'Was locked', value: false })
  })

  it('names the user, both addresses and the verification of an email change', async () => {
    const detail = buildAuditDetails(
      authEntry('user.email_change', {
        username: 'alice',
        id: 7,
        target_user_id: 7,
        from: '12***89@example.com',
        to: '98***21@example.com',
        verification_method: 'session',
      }),
      await englishT()
    )

    expect(detail.target).toBe('alice (ID: 7)')
    expect(detail.fields).toEqual([
      { label: 'User ID', value: 7 },
      { label: 'Previous value', value: '12***89@example.com' },
      { label: 'New value', value: '98***21@example.com' },
      { label: 'Verification method', value: 'Recent verification' },
    ])
  })

  it.each([
    ['unknown', 'unknown link'],
    ['malformed', 'malformed link'],
    ['expired', 'link expired'],
    ['used', 'link already used'],
    ['revoked', 'link no longer works'],
    ['mismatch', 'link does not match the account'],
    ['server_error', 'server error'],
    ['invalid_link', 'invalid or expired link'],
  ])(
    'when a reset through the email link failed as %s, names the reason',
    async (reason, label) => {
      const detail = buildAuditDetails(
        authEntry('user.password_reset_failed', { ...address, reason }),
        await englishT()
      )

      expect(detail.summary).toBe(
        `Password reset through the email link failed: ${label}`
      )
      expect(detail.fields).toContainEqual({ label: 'Reason', value: label })
    }
  )

  it('when a reset link stopped working, names why and labels its diagnosis fields', async () => {
    const t = await englishT()
    const revoked = buildAuditDetails(
      authEntry('user.password_reset_failed', {
        ...address,
        reason: 'revoked',
        revoke_reason: 'reset_by_other_link',
        link_id: 42,
      }),
      t
    )
    expect(revoked.fields).toEqual([
      { label: 'Email', value: 'user@example.com' },
      { label: 'Reason', value: 'link no longer works' },
      {
        label: 'Why the link stopped working',
        value: 'reset with another link',
      },
      { label: 'Reset link ID', value: 42 },
    ])
    for (const [revokeReason, label] of [
      ['password_changed', 'password changed'],
      ['superseded', 'replaced by newer links'],
      ['undelivered', 'email not confirmed as sent'],
    ]) {
      expect(
        buildAuditDetails(
          authEntry('user.password_reset_failed', {
            reason: 'revoked',
            revoke_reason: revokeReason,
          }),
          t
        ).fields
      ).toContainEqual({ label: 'Why the link stopped working', value: label })
    }
    for (const [detail, label] of [
      ['email_changed', 'account email changed'],
      ['request_email_differs', 'email in the request differs'],
      ['account_missing', 'account not found'],
      ['legacy_link', 'link sent before the upgrade'],
    ]) {
      expect(
        buildAuditDetails(
          authEntry('user.password_reset_failed', {
            reason: 'mismatch',
            detail,
          }),
          t
        ).fields
      ).toContainEqual({ label: 'Detail', value: label })
    }
    const expired = buildAuditDetails(
      authEntry('user.password_reset_failed', {
        ...address,
        reason: 'expired',
        age_seconds: 2400,
        valid_minutes: 30,
        used_seconds_ago: 5,
        token_length: 12,
        cleaned: true,
      }),
      t
    )
    expect(expired.fields.map((field) => field.label)).toEqual([
      'Email',
      'Reason',
      'Link age (seconds)',
      'Link validity (minutes)',
      'Used (seconds ago)',
      'Token length',
      'Extra characters removed from the link',
    ])
    const request = buildAuditDetails(
      authEntry(reset, {
        ...address,
        outcome: 'sent',
        link_host: 'gongyi.example',
        request_host: 'dazhouzi.example',
      }),
      t
    )
    expect(request.fields).toContainEqual({
      label: 'Link host',
      value: 'gongyi.example',
    })
    expect(request.fields).toContainEqual({
      label: 'Request host',
      value: 'dazhouzi.example',
    })
    expect(
      buildAuditDetails(
        authEntry('user.password_reset', {
          ...address,
          post_commit_error: 'sessions',
        }),
        t
      ).fields
    ).toContainEqual({
      label: 'Error after the password was changed',
      value: 'sessions',
    })
    expect(
      buildAuditDetails(
        authEntry(reset, {
          ...address,
          outcome: 'send_failed',
          detail: 'store_error',
        }),
        t
      ).fields
    ).toContainEqual({
      label: 'Detail',
      value: 'reset link could not be saved',
    })
  })

  it.each([
    ['zh', zh, '链接已过期', '已用其他链接重置'],
    ['en', en, 'link expired', 'reset with another link'],
  ] as const)(
    'when the console is in %s, the new reset reasons are translated',
    async (locale, resources, reason, revokeReason) => {
      const i18n = createInstance()
      await i18n.init({
        lng: locale,
        fallbackLng: false,
        nsSeparator: false,
        resources: { [locale]: resources },
      })
      const fields = buildAuditDetails(
        authEntry('user.password_reset_failed', {
          reason: 'expired',
          revoke_reason: 'reset_by_other_link',
        }),
        i18n.t
      ).fields
      expect(fields.map((field) => field.value)).toEqual([reason, revokeReason])
    }
  )

  it('labels the fingerprint of a reset input that is not an address', async () => {
    const detail = buildAuditDetails(
      authEntry('user.password_reset_failed', {
        email: '…',
        identifier_length: 9,
        identifier_fingerprint: '5be0c2d1',
        reason: 'invalid_link',
      }),
      await englishT()
    )

    expect(detail.fields).toEqual([
      { label: 'Email', value: '…' },
      { label: 'Identifier length', value: 9 },
      { label: 'Identifier fingerprint', value: '5be0c2d1' },
      { label: 'Reason', value: 'invalid or expired link' },
    ])
  })

  it.each([
    ['en', en, 'Identifier fingerprint'],
    ['zh', zh, '输入内容指纹'],
    ['zh-TW', zhTW, '輸入內容指紋'],
    ['fr', fr, 'Empreinte de la saisie'],
    ['ja', ja, '入力内容のフィンガープリント'],
    ['ru', ru, 'Отпечаток введённого значения'],
    ['vi', viLocale, 'Dấu vân tay nội dung đã nhập'],
  ] as const)(
    'labels the fingerprint in %s',
    async (locale, resources, label) => {
      const i18n = createInstance()
      await i18n.init({
        lng: locale,
        fallbackLng: false,
        resources: { [locale]: resources },
      })
      const detail = buildAuditDetails(
        authEntry('user.login_failed', {
          method: 'password',
          identifier: '…',
          identifier_length: 11,
          identifier_fingerprint: '3f9a0c1e',
          reason: 'invalid_credentials',
        }),
        i18n.t
      )

      expect(detail.fields).toContainEqual({ label, value: '3f9a0c1e' })
    }
  )

  it('does not show a typed value that an older row kept for root, and keeps other root info', async () => {
    const t = await englishT()
    const signIn = buildAuditDetails(
      authEntry(
        'user.login_failed',
        {
          method: 'password',
          identifier: '…',
          identifier_length: 11,
          reason: 'invalid_credentials',
        },
        { root_info: { identifier: 'S3cretPass1', node_name: 'node-a' } }
      ),
      t
    )
    const resetRow = buildAuditDetails(
      authEntry(
        reset,
        { email: '…', identifier_length: 9, outcome: 'invalid_email' },
        { root_info: { email: 'not-an-at' } }
      ),
      t
    )
    const other = buildAuditDetails(
      {
        ...entry,
        other: { ...entry.other, root_info: { node_name: 'node-b' } },
      },
      t
    )

    expect(JSON.stringify(signIn)).not.toContain('S3cretPass1')
    expect(signIn.extra.root_info).toEqual({ node_name: 'node-a' })
    expect(JSON.stringify(resetRow)).not.toContain('not-an-at')
    expect(resetRow.extra).not.toHaveProperty('root_info')
    expect(other.extra.root_info).toEqual({ node_name: 'node-b' })
  })

  it('shows the length and fingerprint of a typed value, never the value', async () => {
    const { dialog } = await openDetails(
      authEntry(
        'user.login_failed',
        {
          method: 'password',
          identifier: '…',
          identifier_length: 11,
          identifier_fingerprint: '3f9a0c1e',
          reason: 'invalid_credentials',
        },
        { root_info: { identifier: 'S3cretPass1' } }
      )
    )

    expect(
      within(dialog).getByText('Identifier fingerprint')
    ).toBeInTheDocument()
    expect(within(dialog).getByText('3f9a0c1e')).toBeInTheDocument()
    expect(dialog).not.toHaveTextContent('S3cretPass1')
    expect(dialog).not.toHaveTextContent('invalid_credentials')
    expect(
      within(dialog).getAllByText(
        'Failed login as … (11 characters): wrong username or password'
      ).length
    ).toBeGreaterThan(0)
  })

  it('shows a failed sign-in that started a lock in Chinese', async () => {
    const i18n = createInstance()
    await i18n.init({ lng: 'zh', resources: { zh } })
    const detail = buildAuditDetails(
      authEntry('user.login_failed', {
        method: 'password',
        identifier: 'alice',
        reason: 'invalid_credentials',
        lock_started: true,
      }),
      i18n.t
    )

    expect(detail.summary).toBe(
      '以 alice 登录失败：用户名或密码错误，已锁定密码登录'
    )
  })
})
