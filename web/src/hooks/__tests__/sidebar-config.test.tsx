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
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  act,
  cleanup,
  render,
  renderHook,
  screen,
  waitFor,
} from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { checkIsActive } from '@/components/layout/lib/url-utils'
import { invalidateModelPricing } from '@/features/model-pricing/api'
import {
  parseSidebarModulesAdmin,
  serializeSidebarModulesAdmin,
} from '@/features/system-settings/maintenance/config'
import {
  MODEL_PRICING_ISSUES_QUERY_KEY,
  type ModelPricingIssue,
} from '@/features/system-settings/models/pricing-issues'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import { useSidebarConfig } from '../use-sidebar-config'
import { useSidebarData } from '../use-sidebar-data'
import { useSidebarView } from '../use-sidebar-view'

beforeEach(() => {
  vi.stubGlobal('localStorage', {
    getItem: () => null,
    setItem: () => undefined,
    removeItem: () => undefined,
  })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  useAuthStore.getState().auth.reset()
})

function sidebarFor(
  admin?: object,
  user?: object,
  canConfigure = true,
  headerNav?: object,
  viewer: {
    role?: number
    modelStatusEnabled?: boolean
    emptyRefundEnabled?: boolean
  } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  client.setQueryData(['status'], {
    SidebarModulesAdmin: admin ? JSON.stringify(admin) : '',
    HeaderNavModules: headerNav ? JSON.stringify(headerNav) : '',
    fingerprint_public_status_enabled: viewer.modelStatusEnabled ?? false,
    empty_refund_enabled: viewer.emptyRefundEnabled,
  })
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'alice',
    role: viewer.role ?? ROLE.USER,
    permissions: { sidebar_settings: canConfigure },
    sidebar_modules: user ? JSON.stringify(user) : '',
  })
  function Wrapper(props: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    )
  }
  const result = renderHook(
    () => useSidebarConfig(useSidebarData().navGroups),
    { wrapper: Wrapper }
  )
  return result
}

describe('security sidebar visibility', () => {
  it('old configurations show Security & Access immediately after Profile and keep API Keys', () => {
    const { result } = sidebarFor(
      { personal: { enabled: true, personal: true, topup: true } },
      { personal: { enabled: true, personal: true } }
    )
    expect(
      result.current
        .find((group) => group.id === 'personal')
        ?.items.map((item) => item.title)
    ).toEqual(['Wallet', 'Profile', 'Security & Access'])
    expect(
      result.current
        .flatMap((group) => group.items)
        .some((item) => item.title === 'API Keys')
    ).toBe(true)
  })
  it.each([
    [{ personal: { enabled: true, security: false } }, undefined],
    [{ personal: { enabled: false } }, { personal: { security: true } }],
    [undefined, { personal: { enabled: true, security: false } }],
    [undefined, { personal: { enabled: false } }],
  ])(
    'admin or user disablement hides Security & Access (%j, %j)',
    (admin, user) => {
      const { result } = sidebarFor(admin, user)
      expect(
        result.current
          .flatMap((group) => group.items)
          .some((item) => item.title === 'Security & Access')
      ).toBe(false)
    }
  )
  it('users without sidebar configuration permission retain the admin view', () => {
    const { result } = sidebarFor(
      undefined,
      { personal: { security: false } },
      false
    )
    expect(
      result.current
        .flatMap((group) => group.items)
        .some((item) => item.title === 'Security & Access')
    ).toBe(true)
  })
})

describe('audit log sidebar entry', () => {
  it('admin settings default Audit Logs to visible and preserve its independent toggle when saved', () => {
    const config = parseSidebarModulesAdmin(
      '{"console":{"enabled":true,"log":true}}'
    )
    expect(config.console.audit).toBe(true)
    config.console.audit = false
    const saved = parseSidebarModulesAdmin(serializeSidebarModulesAdmin(config))
    const { result } = sidebarFor(saved)
    const titles = result.current
      .flatMap((group) => group.items)
      .map((item) => item.title)
    expect(titles).not.toContain('Audit Logs')
    expect(titles).toContain('Usage Logs')
  })

  it('legacy configurations show a separate Audit Logs link immediately after Usage Logs', () => {
    const { result } = sidebarFor(
      { console: { enabled: true, log: true } },
      { console: { enabled: true, log: true } }
    )
    const items =
      result.current.find((group) => group.id === 'general')?.items ?? []
    const usageIndex = items.findIndex((item) => item.title === 'Usage Logs')
    expect(items[usageIndex + 1]).toMatchObject({
      title: 'Audit Logs',
      url: '/usage-logs/audit',
    })
    const selected = items.filter((item) =>
      checkIsActive('/usage-logs/audit', item)
    )
    expect(selected.map((item) => item.title)).toEqual(['Audit Logs'])
  })

  it.each([
    [{ console: { enabled: true, audit: false } }, undefined],
    [{ console: { enabled: false } }, { console: { audit: true } }],
    [undefined, { console: { enabled: true, audit: false } }],
    [undefined, { console: { enabled: false } }],
  ])(
    'admin and personal visibility rules can hide Audit Logs (%j, %j)',
    (admin, user) => {
      const { result } = sidebarFor(admin, user)
      expect(
        result.current
          .flatMap((group) => group.items)
          .some((item) => item.title === 'Audit Logs')
      ).toBe(false)
    }
  )

  it('hiding Usage Logs does not hide the independently configured Audit Logs entry', () => {
    const { result } = sidebarFor({ console: { enabled: true, log: false } })
    const titles = result.current
      .flatMap((group) => group.items)
      .map((item) => item.title)
    expect(titles).not.toContain('Usage Logs')
    expect(titles).toContain('Audit Logs')
  })
})

describe('model square sidebar entry', () => {
  it('default header navigation shows Model Square after Dashboard, linking to /pricing', () => {
    const { result } = sidebarFor()
    const items =
      result.current.find((group) => group.id === 'general')?.items ?? []
    const dashboardIndex = items.findIndex((item) => item.title === 'Dashboard')
    expect(items[dashboardIndex + 1]).toMatchObject({
      title: 'Model Square',
      url: '/pricing',
    })
  })

  it('a login-only Model Square stays in the sidebar of signed-in users', () => {
    const { result } = sidebarFor(undefined, undefined, true, {
      pricing: { enabled: true, requireAuth: true },
    })
    expect(
      result.current
        .flatMap((group) => group.items)
        .some((item) => item.title === 'Model Square')
    ).toBe(true)
  })

  it.each([
    { pricing: { enabled: false, requireAuth: false } },
    { pricing: false },
  ])(
    'disabling Model Square in header navigation hides the sidebar entry (%j)',
    (headerNav) => {
      const { result } = sidebarFor(undefined, undefined, true, headerNav)
      expect(
        result.current
          .flatMap((group) => group.items)
          .some((item) => item.title === 'Model Square')
      ).toBe(false)
    }
  )
})

describe('model pricing badge', () => {
  function issue(modelName: string, pluginKey: string): ModelPricingIssue {
    return {
      model_name: modelName,
      plugin_key: pluginKey,
      plugin_name: pluginKey,
      reason: 'unconfigured',
    }
  }

  /** Lists the sidebar entries of the current view that carry a badge. */
  function BadgedEntries() {
    const { navGroups } = useSidebarView()
    const entries = navGroups
      .flatMap((group) => group.items)
      .flatMap((item) => [item, ...(item.items ?? [])])
      .filter((item) => item.badge)
    return (
      <ul aria-label='Badged entries'>
        {entries.map((item) => (
          <li key={item.title}>{`${item.title}: ${item.badge}`}</li>
        ))}
      </ul>
    )
  }

  async function renderSidebar(
    path: string,
    role: number,
    issues: () => ModelPricingIssue[]
  ) {
    const get = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
      data: {
        success: true,
        data: url === '/api/option/model_pricing/issues' ? issues() : {},
      },
    }))
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    client.setQueryData(['status'], { SidebarModulesAdmin: '' })
    useAuthStore.getState().auth.setUser({ id: 1, username: 'root', role })
    const router = createRouter({
      routeTree: createRootRoute({ component: BadgedEntries }),
      history: createMemoryHistory({ initialEntries: [path] }),
    })
    await router.load()
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    )
    return { client, get }
  }

  function badgedEntries() {
    return screen
      .getByRole('list', { name: 'Badged entries' })
      .querySelectorAll('li')
  }

  it('counts each task model once on the System Settings entry of the main sidebar', async () => {
    await renderSidebar('/dashboard/overview', ROLE.SUPER_ADMIN, () => [
      issue('kling-v3', 'kling'),
      issue('shared-video', 'alpha'),
      issue('shared-video', 'beta'),
    ])

    expect(await screen.findByText('System Settings: 2')).toBeInTheDocument()
    expect(badgedEntries()).toHaveLength(1)
  })

  it('inside System Settings shows the count on Billing & Payment and Model Pricing', async () => {
    await renderSidebar('/system-settings/site', ROLE.SUPER_ADMIN, () => [
      issue('kling-v3', 'kling'),
    ])

    expect(await screen.findByText('Model Pricing: 1')).toBeInTheDocument()
    expect(screen.getByText('Billing & Payment: 1')).toBeInTheDocument()
    expect(badgedEntries()).toHaveLength(2)
  })

  it('follows plugin changes and saved prices without a page reload', async () => {
    let issues = [issue('kling-v3', 'kling')]
    const { client } = await renderSidebar(
      '/dashboard/overview',
      ROLE.SUPER_ADMIN,
      () => issues
    )
    await screen.findByText('System Settings: 1')

    // A plugin action refreshes the count it may have changed.
    issues = [issue('kling-v3', 'kling'), issue('vidu-q3', 'vidu')]
    await act(() =>
      client.invalidateQueries({ queryKey: MODEL_PRICING_ISSUES_QUERY_KEY })
    )
    expect(await screen.findByText('System Settings: 2')).toBeInTheDocument()

    // Every pricing save runs this invalidation.
    issues = []
    await act(() => invalidateModelPricing(client))
    await waitFor(() => expect(badgedEntries()).toHaveLength(0))
  })

  it('never asks for the count without option read', async () => {
    const { get } = await renderSidebar(
      '/dashboard/overview',
      ROLE.ADMIN,
      () => [issue('kling-v3', 'kling')]
    )

    expect(
      await screen.findByRole('list', { name: 'Badged entries' })
    ).toBeInTheDocument()
    expect(get).not.toHaveBeenCalledWith('/api/option/model_pricing/issues')
    expect(badgedEntries()).toHaveLength(0)
  })
})

/** Lists the admin entries of the main sidebar as the user sees them. */
function AdminEntries() {
  const { navGroups } = useSidebarView()
  const items = navGroups.find((group) => group.id === 'admin')?.items ?? []
  return (
    <ul aria-label='Admin entries'>
      {items.map((item) => (
        <li key={item.title}>{item.title}</li>
      ))}
    </ul>
  )
}

async function renderAdminEntries(user: AuthUser) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: [] },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  client.setQueryData(['status'], { SidebarModulesAdmin: '' })
  useAuthStore.getState().auth.setUser(user)
  const router = createRouter({
    routeTree: createRootRoute({ component: AdminEntries }),
    history: createMemoryHistory({ initialEntries: ['/dashboard/overview'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const list = await screen.findByRole('list', { name: 'Admin entries' })
  return Array.from(list.querySelectorAll('li'), (item) => item.textContent)
}

describe('recharge admin entries', () => {
  function recharge(granted: boolean) {
    return {
      admin_permissions: {
        billing: { read: granted, write: granted },
        redemption: { read: granted, write: granted },
      },
    }
  }

  // The entries follow the capabilities, not the admin kind: root can untick
  // recharge permissions on a full admin too.
  it.each([
    ['a deputy admin', 'deputy' as const],
    ['an admin whose recharge permissions root removed', 'admin' as const],
  ])(
    '%s without billing or redemption read sees neither Redemption Codes nor Subscriptions',
    async (_kind, adminRole) => {
      const titles = await renderAdminEntries({
        id: 3,
        username: adminRole,
        role: ROLE.ADMIN,
        admin_role: adminRole,
        permissions: recharge(false),
      })
      expect(titles).toContain('Users')
      expect(titles).not.toContain('Redemption Codes')
      expect(titles).not.toContain('Subscriptions')
    }
  )

  it('an admin with redemption read but no billing read sees Redemption Codes without Subscriptions', async () => {
    const titles = await renderAdminEntries({
      id: 4,
      username: 'codes-admin',
      role: ROLE.ADMIN,
      admin_role: 'admin',
      permissions: {
        admin_permissions: {
          billing: { read: false, write: false },
          redemption: { read: true, write: false },
        },
      },
    })
    expect(titles).toContain('Redemption Codes')
    expect(titles).not.toContain('Subscriptions')
  })

  it.each([
    [
      'an admin',
      {
        id: 2,
        username: 'admin',
        role: ROLE.ADMIN,
        admin_role: 'admin' as const,
        permissions: recharge(true),
      },
    ],
    ['root', { id: 1, username: 'root', role: ROLE.SUPER_ADMIN }],
  ])('%s sees Redemption Codes and Subscriptions', async (_kind, user) => {
    const titles = await renderAdminEntries(user)
    expect(titles).toContain('Redemption Codes')
    expect(titles).toContain('Subscriptions')
  })
})

describe('model status sidebar entry', () => {
  function generalItems(viewer: { role: number; modelStatusEnabled: boolean }) {
    const { result } = sidebarFor(undefined, undefined, true, undefined, viewer)
    return result.current.find((group) => group.id === 'general')?.items ?? []
  }

  it('root sees Model status after Task Logs while the user page is off', () => {
    const items = generalItems({
      role: ROLE.SUPER_ADMIN,
      modelStatusEnabled: false,
    })
    const taskLogsIndex = items.findIndex((item) => item.title === 'Task Logs')
    expect(items[taskLogsIndex + 1]).toMatchObject({
      title: 'Model status',
      url: '/model-status',
    })
  })

  it('a user does not see Model status while the user page is off', () => {
    const items = generalItems({ role: ROLE.USER, modelStatusEnabled: false })
    expect(items.map((item) => item.title)).not.toContain('Model status')
  })

  it('a user sees Model status while the user page is on', () => {
    const items = generalItems({ role: ROLE.USER, modelStatusEnabled: true })
    expect(items.map((item) => item.title)).toContain('Model status')
  })

  it('Model Square stays right after Dashboard when Model status is listed', () => {
    const items = generalItems({ role: ROLE.USER, modelStatusEnabled: true })
    const dashboardIndex = items.findIndex((item) => item.title === 'Dashboard')
    expect(items[dashboardIndex + 1]).toMatchObject({ title: 'Model Square' })
  })
})

describe('empty response refund sidebar entry', () => {
  function personalItems(viewer: {
    role: number
    emptyRefundEnabled?: boolean
  }) {
    const { result } = sidebarFor(undefined, undefined, true, undefined, viewer)
    return result.current.find((group) => group.id === 'personal')?.items ?? []
  }

  it('follows Wallet while users can refund empty responses', () => {
    const items = personalItems({ role: ROLE.USER, emptyRefundEnabled: true })
    expect(items.map((item) => item.title)).toEqual([
      'Wallet',
      'Empty Response Refund',
      'Profile',
      'Security & Access',
    ])
    expect(items[1]).toMatchObject({ url: '/empty-refund' })
  })

  it.each([false, undefined])(
    'is hidden, from root too, while the status says %s',
    (emptyRefundEnabled) => {
      const items = personalItems({
        role: ROLE.SUPER_ADMIN,
        emptyRefundEnabled,
      })
      expect(items.map((item) => item.title)).not.toContain(
        'Empty Response Refund'
      )
    }
  )
})

describe('model audit sidebar entry', () => {
  it('links to the status section and stays selected on every section', () => {
    const { result } = sidebarFor(undefined, undefined, true, undefined, {
      role: ROLE.SUPER_ADMIN,
    })
    const items =
      result.current.find((group) => group.id === 'admin')?.items ?? []
    const requestProcessingIndex = items.findIndex(
      (item) => item.title === 'Request processing'
    )
    const entry = items[requestProcessingIndex + 1]
    expect(entry).toMatchObject({
      title: 'Model audit',
      url: '/model-audit/status',
    })
    for (const section of ['status', 'runs', 'references', 'alarms']) {
      expect(checkIsActive(`/model-audit/${section}`, entry)).toBe(true)
    }
    expect(checkIsActive('/models/metadata', entry)).toBe(false)
  })

  it('root sees Model audit', async () => {
    const titles = await renderAdminEntries({
      id: 1,
      username: 'root',
      role: ROLE.SUPER_ADMIN,
    })
    expect(titles).toContain('Model audit')
  })

  it('an admin without model audit read does not see Model audit', async () => {
    const titles = await renderAdminEntries({
      id: 2,
      username: 'admin',
      role: ROLE.ADMIN,
      admin_role: 'admin',
    })
    expect(titles).toContain('Users')
    expect(titles).not.toContain('Model audit')
  })
})

const READ_WRITE = { read: true, write: true }
const NONE = { read: false, write: false }

/** An admin as the server reports the default admin baseline, with overrides. */
function delegatedAdmin(
  overrides: Record<string, Record<string, boolean>> = {},
  adminRole: 'admin' | 'deputy' = 'admin'
): AuthUser {
  return {
    id: 2,
    username: adminRole,
    role: ROLE.ADMIN,
    admin_role: adminRole,
    permissions: {
      sidebar_settings: true,
      admin_permissions: {
        option: READ_WRITE,
        plugin: READ_WRITE,
        ops: READ_WRITE,
        model_audit: READ_WRITE,
        billing: READ_WRITE,
        redemption: NONE,
        payment_gateway: NONE,
        ...overrides,
      },
    },
  }
}

describe('delegated admin entries', () => {
  it('an admin with option, plugin, ops and model audit read sees System Settings, System Info, Plugins, Request processing and Model audit', async () => {
    const titles = await renderAdminEntries(delegatedAdmin())
    for (const title of [
      'System Settings',
      'System Info',
      'Plugins',
      'Request processing',
      'Model audit',
    ]) {
      expect(titles).toContain(title)
    }
  })

  it('an admin whose option read root removed does not see System Settings', async () => {
    const titles = await renderAdminEntries(delegatedAdmin({ option: NONE }))
    expect(titles).toContain('Plugins')
    expect(titles).not.toContain('System Settings')
  })

  it.each([
    ['ops', 'System Info'],
    ['model_audit', 'Model audit'],
  ])(
    'an admin whose %s read root removed does not see %s',
    async (resource, title) => {
      const titles = await renderAdminEntries(
        delegatedAdmin({ [resource]: NONE })
      )
      expect(titles).toContain('System Settings')
      expect(titles).not.toContain(title)
    }
  )

  it('an admin whose plugin read root removed sees neither Plugins nor Request processing', async () => {
    const titles = await renderAdminEntries(delegatedAdmin({ plugin: NONE }))
    expect(titles).not.toContain('Plugins')
    expect(titles).not.toContain('Request processing')
  })

  it('an admin without redemption read does not see Redemption Codes', async () => {
    const titles = await renderAdminEntries(delegatedAdmin())
    expect(titles).toContain('Subscriptions')
    expect(titles).not.toContain('Redemption Codes')
  })

  // Accounts made before the delegation stored the admin role default
  // `admin.setting: false` in their sidebar_modules; no screen can change it.
  it('a stored admin.setting=false in sidebar_modules does not hide System Settings from an admin with option read', async () => {
    const titles = await renderAdminEntries({
      ...delegatedAdmin(),
      sidebar_modules: JSON.stringify({
        admin: {
          enabled: true,
          channel: true,
          models: true,
          redemption: true,
          user: true,
          setting: false,
        },
      }),
    })
    expect(titles).toContain('System Settings')
  })

  it('the site-wide sidebar setting still hides System Settings from everyone', async () => {
    const { result } = sidebarFor(
      { admin: { enabled: true, setting: false, channel: true } },
      undefined,
      true,
      undefined,
      { role: ROLE.SUPER_ADMIN }
    )
    const titles = result.current
      .flatMap((group) => group.items)
      .map((item) => item.title)
    expect(titles).toContain('Channels')
    expect(titles).not.toContain('System Settings')
  })

  it('a personal sidebar setting still hides a console entry', async () => {
    const { result } = sidebarFor(undefined, {
      console: { enabled: true, token: false },
    })
    const titles = result.current
      .flatMap((group) => group.items)
      .map((item) => item.title)
    expect(titles).not.toContain('API Keys')
  })
})

/** Lists the entries and sub-entries of the System Settings sidebar. */
function SettingsEntries() {
  const { navGroups } = useSidebarView()
  const titles = navGroups
    .flatMap((group) => group.items)
    .flatMap((item) => [
      item.title,
      ...(item.items ?? []).map((sub) => `${item.title} › ${sub.title}`),
    ])
  return (
    <ul aria-label='Settings entries'>
      {titles.map((title) => (
        <li key={title}>{title}</li>
      ))}
    </ul>
  )
}

async function renderSettingsEntries(user: AuthUser) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: [] },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  client.setQueryData(['status'], { SidebarModulesAdmin: '' })
  useAuthStore.getState().auth.setUser(user)
  const router = createRouter({
    routeTree: createRootRoute({ component: SettingsEntries }),
    history: createMemoryHistory({ initialEntries: ['/system-settings/site'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const list = await screen.findByRole('list', { name: 'Settings entries' })
  return Array.from(list.querySelectorAll('li'), (item) => item.textContent)
}

describe('System Settings sidebar entries', () => {
  it('inside System Settings an admin without payment_gateway read sees no Payment Gateway item', async () => {
    const titles = await renderSettingsEntries(delegatedAdmin())
    expect(titles).toContain('Billing & Payment › Quota Settings')
    expect(titles).not.toContain('Billing & Payment › Payment Gateway')
  })

  it('inside System Settings root sees the Payment Gateway item', async () => {
    const titles = await renderSettingsEntries({
      id: 1,
      username: 'root',
      role: ROLE.SUPER_ADMIN,
    })
    expect(titles).toContain('Billing & Payment › Payment Gateway')
  })

  it('a deputy (no billing read) sees no Billing & Payment items inside System Settings', async () => {
    const titles = await renderSettingsEntries(
      delegatedAdmin({ billing: NONE }, 'deputy')
    )
    expect(titles).toContain('Site & Branding')
    expect(titles).toContain('Authentication')
    expect(titles.some((title) => title?.startsWith('Billing & Payment'))).toBe(
      false
    )
  })

  it('an admin without ops read sees no Log Maintenance and Performance items', async () => {
    const titles = await renderSettingsEntries(delegatedAdmin({ ops: NONE }))
    expect(titles).toContain('Operations › Email & Notifications')
    expect(titles).not.toContain('Operations › Log Maintenance')
    expect(titles).not.toContain('Operations › Performance')
  })
})
