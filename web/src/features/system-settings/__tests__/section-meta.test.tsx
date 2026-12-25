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
import { readFileSync, readdirSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { TFunction } from 'i18next'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { SYSTEM_SETTINGS_VIEW } from '@/components/layout/config/system-settings.config'
import { useSidebarView } from '@/hooks/use-sidebar-view'
import type { AdminPermissionMatrix } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as AuthSectionRoute } from '@/routes/_authenticated/system-settings/auth/$section'
import { Route as AuthIndexRoute } from '@/routes/_authenticated/system-settings/auth/index'
import { Route as BillingSectionRoute } from '@/routes/_authenticated/system-settings/billing/$section'
import { Route as BillingIndexRoute } from '@/routes/_authenticated/system-settings/billing/index'
import { Route as ContentSectionRoute } from '@/routes/_authenticated/system-settings/content/$section'
import { Route as ContentIndexRoute } from '@/routes/_authenticated/system-settings/content/index'
import { Route as SettingsIndexRoute } from '@/routes/_authenticated/system-settings/index'
import { Route as ModelsSectionRoute } from '@/routes/_authenticated/system-settings/models/$section'
import { Route as ModelsIndexRoute } from '@/routes/_authenticated/system-settings/models/index'
import { Route as OperationsSectionRoute } from '@/routes/_authenticated/system-settings/operations/$section'
import { Route as OperationsIndexRoute } from '@/routes/_authenticated/system-settings/operations/index'
import { Route as PolicySectionRoute } from '@/routes/_authenticated/system-settings/request-policies/$section'
import { Route as PolicyIndexRoute } from '@/routes/_authenticated/system-settings/request-policies/index'
import { Route as SettingsRoute } from '@/routes/_authenticated/system-settings/route'
import { Route as SecuritySectionRoute } from '@/routes/_authenticated/system-settings/security/$section'
import { Route as SecurityIndexRoute } from '@/routes/_authenticated/system-settings/security/index'
import { Route as SiteSectionRoute } from '@/routes/_authenticated/system-settings/site/$section'
import { Route as SiteIndexRoute } from '@/routes/_authenticated/system-settings/site/index'
import { type AuthUser, useAuthStore } from '@/stores/auth-store'

import * as authMeta from '../auth/section-meta'
import * as authRegistry from '../auth/section-registry'
import * as billingMeta from '../billing/section-meta'
import * as billingRegistry from '../billing/section-registry'
import * as contentMeta from '../content/section-meta'
import * as contentRegistry from '../content/section-registry'
import * as modelsMeta from '../models/section-meta'
import * as modelsRegistry from '../models/section-registry'
import * as operationsMeta from '../operations/section-meta'
import * as operationsRegistry from '../operations/section-registry'
import * as policyMeta from '../request-policies/section-meta'
import * as policyRegistry from '../request-policies/section-registry'
import * as securityMeta from '../security/section-meta'
import * as securityRegistry from '../security/section-registry'
import * as siteMeta from '../site/section-meta'
import * as siteRegistry from '../site/section-registry'

// The route guards and the settings sidebar read each page's section-meta.ts,
// which carries no components, so System Settings stays out of the entry and
// the layout chunk. The registries keep the components. These tests hold the
// two in step and check where root and each kind of admin lands: System
// Settings needs option:read, billing sections billing:read, the payment
// gateway payment_gateway:read and log maintenance and performance ops:read.

type NavItem = {
  title: string
  url: string
  badge?: string
  requiredPermission?: { resource: string; action: string }
}
type NavItems = (
  t: TFunction,
  badges?: Partial<Record<string, string>>
) => NavItem[]
type SectionGuard = (context: { params: { section: string } }) => void

type SettingsPage = {
  name: string
  meta: {
    ids: readonly string[]
    defaultSection: string
    navItems: NavItems
  }
  registry: {
    ids: readonly string[]
    /** Not exported by every registry; the index route is checked instead. */
    defaultSection?: string
    navItems: NavItems
    sectionOf: (id: string) => { id: string }
  }
  indexRoute: { options: { beforeLoad?: unknown } }
  sectionRoute: { options: { beforeLoad?: unknown } }
  badges?: Record<string, string>
}

const PAGES: SettingsPage[] = [
  {
    name: 'site',
    meta: {
      ids: siteMeta.SITE_SECTION_IDS,
      defaultSection: siteMeta.SITE_DEFAULT_SECTION,
      navItems: siteMeta.getSiteSectionNavItems as NavItems,
    },
    registry: {
      ids: siteRegistry.SITE_SECTION_IDS,
      defaultSection: siteRegistry.SITE_DEFAULT_SECTION,
      navItems: siteRegistry.getSiteSectionNavItems as NavItems,
      sectionOf: siteRegistry.getSiteSectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: SiteIndexRoute,
    sectionRoute: SiteSectionRoute,
  },
  {
    name: 'auth',
    meta: {
      ids: authMeta.AUTH_SECTION_IDS,
      defaultSection: authMeta.AUTH_DEFAULT_SECTION,
      navItems: authMeta.getAuthSectionNavItems as NavItems,
    },
    registry: {
      ids: authRegistry.AUTH_SECTION_IDS,
      defaultSection: authRegistry.AUTH_DEFAULT_SECTION,
      navItems: authRegistry.getAuthSectionNavItems as NavItems,
      sectionOf: authRegistry.getAuthSectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: AuthIndexRoute,
    sectionRoute: AuthSectionRoute,
  },
  {
    name: 'billing',
    meta: {
      ids: billingMeta.BILLING_SECTION_IDS,
      defaultSection: billingMeta.BILLING_DEFAULT_SECTION,
      navItems: billingMeta.getBillingSectionNavItems as NavItems,
    },
    registry: {
      ids: billingRegistry.BILLING_SECTION_IDS,
      defaultSection: billingRegistry.BILLING_DEFAULT_SECTION,
      navItems: billingRegistry.getBillingSectionNavItems as NavItems,
      sectionOf: billingRegistry.getBillingSectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: BillingIndexRoute,
    sectionRoute: BillingSectionRoute,
    badges: { 'model-pricing': '3' },
  },
  {
    name: 'models',
    meta: {
      ids: modelsMeta.MODELS_SECTION_IDS,
      defaultSection: modelsMeta.MODELS_DEFAULT_SECTION,
      navItems: modelsMeta.getModelsSectionNavItems as NavItems,
    },
    registry: {
      ids: modelsRegistry.MODELS_SECTION_IDS,
      defaultSection: modelsRegistry.MODELS_DEFAULT_SECTION,
      navItems: modelsRegistry.getModelsSectionNavItems as NavItems,
      sectionOf: modelsRegistry.getModelsSectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: ModelsIndexRoute,
    sectionRoute: ModelsSectionRoute,
  },
  {
    name: 'request-policies',
    meta: {
      ids: policyMeta.POLICY_SECTION_IDS,
      defaultSection: policyMeta.POLICY_DEFAULT_SECTION,
      navItems: policyMeta.getPolicySectionNavItems as NavItems,
    },
    registry: {
      ids: policyRegistry.POLICY_SECTION_IDS,
      navItems: policyRegistry.getPolicySectionNavItems as NavItems,
      sectionOf: policyRegistry.getPolicySectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: PolicyIndexRoute,
    sectionRoute: PolicySectionRoute,
  },
  {
    name: 'security',
    meta: {
      ids: securityMeta.SECURITY_SECTION_IDS,
      defaultSection: securityMeta.SECURITY_DEFAULT_SECTION,
      navItems: securityMeta.getSecuritySectionNavItems as NavItems,
    },
    registry: {
      ids: securityRegistry.SECURITY_SECTION_IDS,
      defaultSection: securityRegistry.SECURITY_DEFAULT_SECTION,
      navItems: securityRegistry.getSecuritySectionNavItems as NavItems,
      sectionOf: securityRegistry.getSecuritySectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: SecurityIndexRoute,
    sectionRoute: SecuritySectionRoute,
  },
  {
    name: 'content',
    meta: {
      ids: contentMeta.CONTENT_SECTION_IDS,
      defaultSection: contentMeta.CONTENT_DEFAULT_SECTION,
      navItems: contentMeta.getContentSectionNavItems as NavItems,
    },
    registry: {
      ids: contentRegistry.CONTENT_SECTION_IDS,
      defaultSection: contentRegistry.CONTENT_DEFAULT_SECTION,
      navItems: contentRegistry.getContentSectionNavItems as NavItems,
      sectionOf: contentRegistry.getContentSectionMeta as (id: string) => {
        id: string
      },
    },
    indexRoute: ContentIndexRoute,
    sectionRoute: ContentSectionRoute,
  },
  {
    name: 'operations',
    meta: {
      ids: operationsMeta.OPERATIONS_SECTION_IDS,
      defaultSection: operationsMeta.OPERATIONS_DEFAULT_SECTION,
      navItems: operationsMeta.getOperationsSectionNavItems as NavItems,
    },
    registry: {
      ids: operationsRegistry.OPERATIONS_SECTION_IDS,
      defaultSection: operationsRegistry.OPERATIONS_DEFAULT_SECTION,
      navItems: operationsRegistry.getOperationsSectionNavItems as NavItems,
      sectionOf: operationsRegistry.getOperationsSectionMeta as (
        id: string
      ) => { id: string },
    },
    indexRoute: OperationsIndexRoute,
    sectionRoute: OperationsSectionRoute,
  },
]

const t = ((key: string) => key) as unknown as TFunction

/** The sidebar fields the registry and the metadata must agree on. */
function titlesUrlsAndBadges(items: NavItem[]) {
  return items.map((item) => ({
    title: item.title,
    url: item.url,
    badge: item.badge,
  }))
}

const READ_WRITE = { read: true, write: true }
const NONE = { read: false, write: false }

/** Capabilities the server reports for an admin with the default baseline. */
const ADMIN_BASELINE: AdminPermissionMatrix = {
  option: READ_WRITE,
  plugin: READ_WRITE,
  ops: READ_WRITE,
  model_audit: READ_WRITE,
  billing: READ_WRITE,
  redemption: NONE,
  payment_gateway: NONE,
}

function adminWith(
  overrides: AdminPermissionMatrix,
  adminRole: 'admin' | 'deputy' = 'admin'
): AuthUser {
  return {
    id: adminRole === 'admin' ? 2 : 3,
    username: adminRole,
    role: ROLE.ADMIN,
    admin_role: adminRole,
    permissions: { admin_permissions: { ...ADMIN_BASELINE, ...overrides } },
  }
}

const VIEWERS = {
  root: { id: 1, username: 'root', role: ROLE.SUPER_ADMIN },
  admin: adminWith({}),
  // A deputy holds the admin baseline without any recharge resource.
  deputy: adminWith({ billing: NONE }, 'deputy'),
  adminWithoutOption: adminWith({ option: NONE }),
  deputyWithoutOption: adminWith({ billing: NONE, option: NONE }, 'deputy'),
  adminWithoutOps: adminWith({ ops: NONE }),
  paymentAdmin: adminWith({ payment_gateway: { read: true, write: false } }),
} satisfies Record<string, AuthUser>

/** Every page and section URL, plus an unknown section per page. */
const SECTION_PATHS = PAGES.flatMap((page) =>
  page.registry.ids.map((id) => `/system-settings/${page.name}/${id}`)
)

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

/** Where a hard load of `path` ends up, through the real System Settings guards. */
async function landingPath(path: string) {
  const root = createRootRoute()
  const settings = createRoute({
    getParentRoute: () => root,
    path: '/system-settings',
    beforeLoad: SettingsRoute.options.beforeLoad as () => void,
  })
  const children = [
    createRoute({
      getParentRoute: () => settings,
      path: '/',
      beforeLoad: SettingsIndexRoute.options.beforeLoad as () => void,
    }),
    ...PAGES.flatMap((page) => [
      createRoute({
        getParentRoute: () => settings,
        path: `/${page.name}/`,
        beforeLoad: page.indexRoute.options.beforeLoad as () => void,
      }),
      createRoute({
        getParentRoute: () => settings,
        path: `/${page.name}/$section`,
        beforeLoad: page.sectionRoute.options.beforeLoad as SectionGuard,
      }),
    ]),
  ]
  const router = createRouter({
    routeTree: root.addChildren([
      settings.addChildren(children),
      createRoute({ getParentRoute: () => root, path: '/403' }),
      createRoute({ getParentRoute: () => root, path: '/request-processing' }),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  await router.load()
  return router.state.location.pathname
}

describe('section metadata matches the section registry', () => {
  it.each(PAGES.map((page) => [page.name, page]))(
    '%s: same section ids in the same order',
    (_name, page) => {
      expect([...page.meta.ids]).toEqual([...page.registry.ids])
    }
  )

  it.each(PAGES.map((page) => [page.name, page]))(
    '%s: same default section',
    (_name, page) => {
      if (page.registry.defaultSection !== undefined) {
        expect(page.meta.defaultSection).toBe(page.registry.defaultSection)
      }
      expect(page.registry.ids).toContain(page.meta.defaultSection)
    }
  )

  it.each(PAGES.map((page) => [page.name, page]))(
    '%s: same sidebar titles, URLs and badges',
    (_name, page) => {
      expect(titlesUrlsAndBadges(page.meta.navItems(t, page.badges))).toEqual(
        titlesUrlsAndBadges(page.registry.navItems(t, page.badges))
      )
    }
  )

  it.each(PAGES.map((page) => [page.name, page]))(
    '%s: every listed section has its own content in the registry',
    (_name, page) => {
      for (const id of page.meta.ids) {
        expect(page.registry.sectionOf(id).id).toBe(id)
      }
    }
  )
})

describe('System Settings routes', () => {
  it('root reaches every section of every page', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.root)
    for (const path of SECTION_PATHS) {
      expect(await landingPath(path)).toBe(path)
    }
  })

  it.each(PAGES.map((page) => [page.name, page]))(
    'root opening the %s page lands on its default section',
    async (_name, page) => {
      useAuthStore.getState().auth.setUser(VIEWERS.root)
      const expected = `/system-settings/${page.name}/${page.meta.defaultSection}`
      expect(await landingPath(`/system-settings/${page.name}`)).toBe(expected)
      expect(
        await landingPath(`/system-settings/${page.name}/no-such-section`)
      ).toBe(expected)
    }
  )

  it('root opening System Settings lands on the first site section', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.root)
    expect(await landingPath('/system-settings')).toBe(
      '/system-settings/site/system-info'
    )
  })

  it.each(['adminWithoutOption', 'deputyWithoutOption'] as const)(
    'an %s is sent to 403 from every System Settings URL',
    async (kind) => {
      useAuthStore.getState().auth.setUser(VIEWERS[kind])
      const paths = [
        '/system-settings',
        ...PAGES.map((page) => `/system-settings/${page.name}`),
        ...SECTION_PATHS,
      ]
      expect(paths).toContain('/system-settings/billing/payment')
      for (const path of paths) {
        expect(await landingPath(path)).toBe('/403')
      }
    }
  )

  it('an admin without option read is redirected to 403', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.adminWithoutOption)
    expect(await landingPath('/system-settings/site/system-info')).toBe('/403')
  })

  it('a common user is redirected to 403', async () => {
    useAuthStore.getState().auth.setUser({
      id: 4,
      username: 'user',
      role: ROLE.USER,
      permissions: { admin_permissions: ADMIN_BASELINE },
    })
    expect(await landingPath('/system-settings/site/system-info')).toBe('/403')
  })

  it('an admin with option read reaches /system-settings/site', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.admin)
    expect(await landingPath('/system-settings/site')).toBe(
      '/system-settings/site/system-info'
    )
  })

  // The top-up promotions are payment_setting.* options: the same gate as
  // the payment gateway.
  const PAYMENT_GATEWAY_PATHS = [
    '/system-settings/billing/payment',
    '/system-settings/billing/topup-promotions',
  ]

  it('an admin reaches every section except the payment gateway and the top-up promotions', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.admin)
    for (const path of SECTION_PATHS) {
      if (PAYMENT_GATEWAY_PATHS.includes(path)) continue
      expect(await landingPath(path)).toBe(path)
    }
  })

  it.each(PAYMENT_GATEWAY_PATHS)(
    'an admin opening %s lands on /system-settings/billing/quota',
    async (path) => {
      useAuthStore.getState().auth.setUser(VIEWERS.admin)
      expect(await landingPath(path)).toBe('/system-settings/billing/quota')
    }
  )

  it.each(PAYMENT_GATEWAY_PATHS)('root opens %s', async (path) => {
    useAuthStore.getState().auth.setUser(VIEWERS.root)
    expect(await landingPath(path)).toBe(path)
  })

  it.each(PAYMENT_GATEWAY_PATHS)(
    'an admin root granted payment gateway read opens %s',
    async (path) => {
      useAuthStore.getState().auth.setUser(VIEWERS.paymentAdmin)
      expect(await landingPath(path)).toBe(path)
    }
  )

  it('the top-up promotions are saved with payment_gateway:write, like the payment gateway', () => {
    expect(
      billingMeta.billingSectionWritePermission('topup-promotions')
    ).toEqual(billingMeta.billingSectionWritePermission('payment'))
    expect(
      billingMeta.billingSectionWritePermission('topup-promotions').resource
    ).toBe('payment_gateway')
  })

  it('the empty response refund is a billing section: closed to a deputy and saved with billing:write', async () => {
    const path = '/system-settings/billing/empty-refund'
    useAuthStore.getState().auth.setUser(VIEWERS.admin)
    expect(await landingPath(path)).toBe(path)
    useAuthStore.getState().auth.setUser(VIEWERS.deputy)
    expect(await landingPath(path)).toBe('/system-settings/site/system-info')
    expect(billingMeta.billingSectionWritePermission('empty-refund')).toEqual({
      resource: 'billing',
      action: 'write',
    })
  })

  it.each(['/system-settings/billing/quota', '/system-settings/billing'])(
    'a deputy opening %s lands on /system-settings/site/system-info',
    async (path) => {
      useAuthStore.getState().auth.setUser(VIEWERS.deputy)
      expect(await landingPath(path)).toBe('/system-settings/site/system-info')
    }
  )

  it('a deputy reaches the sections outside Billing & Payment', async () => {
    useAuthStore.getState().auth.setUser(VIEWERS.deputy)
    for (const path of SECTION_PATHS) {
      if (path.startsWith('/system-settings/billing/')) continue
      expect(await landingPath(path)).toBe(path)
    }
  })

  it.each([
    '/system-settings/operations/performance',
    '/system-settings/operations/logs',
  ])(
    'an admin without ops read opening %s lands on /system-settings/operations/behavior',
    async (path) => {
      useAuthStore.getState().auth.setUser(VIEWERS.adminWithoutOps)
      expect(await landingPath(path)).toBe(
        '/system-settings/operations/behavior'
      )
    }
  )
})

describe('System Settings sidebar', () => {
  it('lists every section of every page with the registry titles and URLs', () => {
    const groups = SYSTEM_SETTINGS_VIEW.getNavGroups(t, { modelPricing: '3' })
    const pages = groups.flatMap((group) => group.items)
    expect(
      pages.map((page) => titlesUrlsAndBadges((page.items ?? []) as NavItem[]))
    ).toEqual(
      PAGES.map((page) =>
        titlesUrlsAndBadges(
          page.registry.navItems(
            t,
            page.name === 'billing' ? { 'model-pricing': '3' } : undefined
          )
        )
      )
    )
  })

  function MainSidebarUrls() {
    const { navGroups } = useSidebarView()
    const urls = navGroups
      .flatMap((group) => group.items)
      .flatMap((item) => [
        item.url,
        ...(item.items ?? []).map((sub) => sub.url),
      ])
    return (
      <ul aria-label='Sidebar URLs'>
        {urls.map((url) => (
          <li key={String(url)}>{String(url)}</li>
        ))}
      </ul>
    )
  }

  async function mainSidebarUrls(user: AuthUser) {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: [] },
    })
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    client.setQueryData(['status'], { SidebarModulesAdmin: '' })
    useAuthStore.getState().auth.setUser(user)
    const router = createRouter({
      routeTree: createRootRoute({ component: MainSidebarUrls }),
      history: createMemoryHistory({ initialEntries: ['/dashboard/overview'] }),
    })
    await router.load()
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    )
    const list = await screen.findByRole('list', { name: 'Sidebar URLs' })
    return Array.from(list.querySelectorAll('li'), (item) => item.textContent)
  }

  it.each(['root', 'admin', 'deputy'] as const)(
    'shows the System Settings entry to a %s with option read',
    async (kind) => {
      expect(await mainSidebarUrls(VIEWERS[kind])).toContain(
        '/system-settings/site'
      )
    }
  )

  it.each(['adminWithoutOption', 'deputyWithoutOption'] as const)(
    'shows no System Settings entry to an %s',
    async (kind) => {
      const urls = await mainSidebarUrls(VIEWERS[kind])
      expect(urls.length).toBeGreaterThan(0)
      expect(urls.some((url) => url?.startsWith('/system-settings'))).toBe(
        false
      )
    }
  )
})

// Importing a registry (it imports every section component) from a route file
// or from the sidebar config would pull all of System Settings back into the
// entry chunk or the layout chunk that every page loads.
// While an administrator's change to sign-in or email delivery settings is
// unreviewed, the server pauses OIDC, custom OAuth and WeChat sign-ins into
// administrator and root accounts and password reset emails to them.
describe('privileged sign-in review notice', () => {
  const NOTICE_TITLE = 'Sign-in settings need root review'
  const pages = [
    { name: 'Authentication', path: '/system-settings/auth/basic-auth' },
    {
      name: 'Email & Notifications',
      path: '/system-settings/operations/email',
    },
  ]

  /** Renders the real settings page at `path` with the given options. */
  async function renderSettingsPage(
    path: string,
    viewer: AuthUser,
    reviewRequired: boolean
  ) {
    vi.spyOn(api, 'get').mockImplementation(async (url) => {
      if (url === '/api/option/') {
        return {
          data: {
            success: true,
            data: [
              {
                key: 'PrivilegedSignInReviewRequired',
                value: String(reviewRequired),
              },
            ],
          },
        }
      }
      return { data: { success: true, data: {} } }
    })
    useAuthStore.getState().auth.setUser(viewer)
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    })
    client.setQueryData(['status'], {})
    const root = createRootRoute()
    const authenticated = createRoute({
      getParentRoute: () => root,
      id: '_authenticated',
    })
    const settings = createRoute({
      getParentRoute: () => authenticated,
      path: 'system-settings',
    })
    const router = createRouter({
      routeTree: root.addChildren([
        authenticated.addChildren([
          settings.addChildren([
            createRoute({
              getParentRoute: () => settings,
              path: 'auth/$section',
              component: AuthSectionRoute.options.component,
            }),
            createRoute({
              getParentRoute: () => settings,
              path: 'operations/$section',
              component: OperationsSectionRoute.options.component,
            }),
          ]),
        ]),
      ]),
      history: createMemoryHistory({ initialEntries: [path] }),
    })
    await router.load()
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    )
    return client
  }

  it.each(pages)(
    'root sees the sign-in review notice with Mark as reviewed on $name when PrivilegedSignInReviewRequired is true',
    async ({ path }) => {
      await renderSettingsPage(path, VIEWERS.root, true)

      expect(await screen.findByText(NOTICE_TITLE)).toBeInTheDocument()
      expect(
        screen.getByRole('button', { name: 'Mark as reviewed' })
      ).toBeEnabled()
    }
  )

  it.each(pages)(
    'an admin sees the notice on $name without the button',
    async ({ path }) => {
      await renderSettingsPage(path, VIEWERS.admin, true)

      expect(await screen.findByText(NOTICE_TITLE)).toBeInTheDocument()
      expect(
        screen.queryByRole('button', { name: 'Mark as reviewed' })
      ).not.toBeInTheDocument()
    }
  )

  it.each(pages)(
    'nobody sees it on $name when PrivilegedSignInReviewRequired is false',
    async ({ path }) => {
      const client = await renderSettingsPage(path, VIEWERS.root, false)

      await waitFor(() =>
        expect(client.getQueryData(['system-options'])).toBeDefined()
      )
      expect(screen.queryByText(NOTICE_TITLE)).not.toBeInTheDocument()
    }
  )

  it('Mark as reviewed asks for confirmation and saves PrivilegedSignInReviewRequired=false', async () => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    await renderSettingsPage(pages[0].path, VIEWERS.root, true)

    await userEvent.click(
      await screen.findByRole('button', { name: 'Mark as reviewed' })
    )
    // Opening the confirmation saves nothing yet.
    const dialog = await screen.findByRole('alertdialog', {
      name: 'Mark sign-in settings as reviewed?',
    })
    expect(put).not.toHaveBeenCalled()

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Mark as reviewed' })
    )

    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/option/', {
        key: 'PrivilegedSignInReviewRequired',
        value: false,
      })
    )
    expect(put).toHaveBeenCalledTimes(1)
  })
})

describe('imports that keep System Settings out of the first load', () => {
  const SRC = path.resolve(
    path.dirname(fileURLToPath(import.meta.url)),
    '../../..'
  )

  function sourceFiles(dir: string): string[] {
    return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
      const full = path.join(dir, entry.name)
      if (entry.isDirectory()) return sourceFiles(full)
      return /\.(ts|tsx)$/.test(entry.name) ? [full] : []
    })
  }

  it('route files and the sidebar import section metadata, not registries', () => {
    const files = [
      ...sourceFiles(path.join(SRC, 'routes/_authenticated/system-settings')),
      path.join(SRC, 'components/layout/config/system-settings.config.ts'),
    ]
    expect(files.length).toBeGreaterThan(16)
    for (const file of files) {
      expect(readFileSync(file, 'utf8'), file).not.toMatch(
        /from '[^']*section-registry/
      )
    }
  })
})
