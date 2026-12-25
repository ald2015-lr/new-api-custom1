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
import {
  Activity,
  BadgeCheck,
  Box,
  ClipboardList,
  CreditCard,
  FileText,
  Fingerprint,
  FlaskConical,
  Key,
  LayoutDashboard,
  ListTodo,
  MessageSquare,
  PlugZap,
  Radio,
  ServerCog,
  Settings,
  ShieldCheck,
  Store,
  Ticket,
  Undo2,
  User,
  Users,
  Wallet,
  Workflow,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'

import type {
  NavItem,
  SidebarBadges,
  SidebarData,
} from '@/components/layout/types'
import { prefetchDashboardSection } from '@/features/dashboard/lib/section-chunks'
import { canViewModelStatus } from '@/features/model-status/lib/access'
import { useStatus } from '@/hooks/use-status'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
} from '@/lib/admin-permissions'
import { getModuleAccessFromStatus } from '@/lib/nav-modules'
import { useAuthStore } from '@/stores/auth-store'

/**
 * Root navigation groups for the application sidebar.
 *
 * These are shown when the URL does not match any nested sidebar view
 * registered in `layout/lib/sidebar-view-registry.ts`.
 */
export function useSidebarData(badges: SidebarBadges = {}): SidebarData {
  const { t } = useTranslation()
  const { status } = useStatus()
  const user = useAuthStore((s) => s.auth.user)

  // The model square lives at /pricing, outside the console. Its header link
  // is hidden below the lg breakpoint, so phones reach it from here. The entry
  // follows the same Model Square switch as the header: /pricing redirects
  // home when that switch is off.
  const modelSquare: NavItem[] = getModuleAccessFromStatus(
    status as Record<string, unknown> | null,
    'pricing'
  ).enabled
    ? [{ title: t('Model Square'), url: '/pricing', icon: Store }]
    : []

  // Model audit readers always see the model status page; other users while
  // /api/status says it is on. `requiredPermission` cannot express "a
  // permission or a switch".
  const modelStatus: NavItem[] = canViewModelStatus(user, status)
    ? [{ title: t('Model status'), url: '/model-status', icon: BadgeCheck }]
    : []

  // The route guard reads the same flag: the page exists only while an
  // administrator lets users refund requests without output.
  const emptyRefund: NavItem[] =
    status?.empty_refund_enabled === true
      ? [
          {
            title: t('Empty Response Refund'),
            url: '/empty-refund',
            icon: Undo2,
          },
        ]
      : []

  return {
    navGroups: [
      {
        id: 'chat',
        title: t('Chat'),
        items: [
          {
            title: t('Playground'),
            url: '/playground',
            icon: FlaskConical,
          },
          {
            title: t('Chat'),
            icon: MessageSquare,
            type: 'chat-presets',
          },
        ],
      },
      {
        id: 'general',
        title: t('General'),
        items: [
          {
            title: t('Overview'),
            url: '/dashboard/overview',
            icon: Activity,
          },
          {
            title: t('Dashboard'),
            url: '/dashboard/models',
            icon: LayoutDashboard,
            // Its charts are lazy chunks of the dashboard route.
            prefetch: () => prefetchDashboardSection('models'),
          },
          ...modelSquare,
          {
            title: t('API Keys'),
            url: '/keys',
            icon: Key,
          },
          {
            title: t('Usage Logs'),
            url: '/usage-logs/common',
            icon: FileText,
          },
          {
            title: t('Audit Logs'),
            url: '/usage-logs/audit',
            icon: ClipboardList,
          },
          {
            title: t('Task Logs'),
            url: '/usage-logs/task',
            activeUrls: ['/usage-logs/drawing'],
            configUrls: ['/usage-logs/drawing', '/usage-logs/task'],
            icon: ListTodo,
          },
          ...modelStatus,
        ],
      },
      {
        id: 'personal',
        title: t('Personal'),
        items: [
          {
            title: t('Wallet'),
            url: '/wallet',
            icon: Wallet,
          },
          ...emptyRefund,
          {
            title: t('Profile'),
            url: '/profile',
            icon: User,
          },
          {
            title: t('Security & Access'),
            url: '/security',
            icon: ShieldCheck,
          },
        ],
      },
      {
        id: 'admin',
        title: t('Admin'),
        items: [
          {
            title: t('Channels'),
            url: '/channels',
            icon: Radio,
          },
          {
            title: t('Models'),
            url: '/models/metadata',
            icon: Box,
          },
          {
            title: t('Users'),
            url: '/users',
            icon: Users,
          },
          {
            title: t('Redemption Codes'),
            url: '/redemption-codes',
            icon: Ticket,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.REDEMPTION,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('Subscriptions'),
            url: '/subscriptions',
            icon: CreditCard,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.BILLING,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('System Info'),
            url: '/system-info',
            icon: ServerCog,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.OPS,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('Plugins'),
            url: '/task-plugins',
            icon: PlugZap,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.PLUGIN,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('Request processing'),
            url: '/request-processing',
            icon: Workflow,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.PLUGIN,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('Model audit'),
            url: '/model-audit/status',
            // activeUrls match exactly: list every section of the page.
            activeUrls: [
              '/model-audit',
              '/model-audit/runs',
              '/model-audit/references',
              '/model-audit/alarms',
            ],
            icon: Fingerprint,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.MODEL_AUDIT,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
          },
          {
            title: t('System Settings'),
            url: '/system-settings/site',
            activeUrls: ['/system-settings'],
            icon: Settings,
            requiredPermission: {
              resource: ADMIN_PERMISSION_RESOURCES.OPTION,
              action: ADMIN_PERMISSION_ACTIONS.READ,
            },
            // Model pricing lives in System Settings.
            badge: badges.modelPricing,
          },
        ],
      },
    ],
  }
}
