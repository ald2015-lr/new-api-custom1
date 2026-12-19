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
import { useQueryClient, type QueryClient } from '@tanstack/react-query'
import { ReactQueryDevtools } from '@tanstack/react-query-devtools'
import {
  createRootRouteWithContext,
  Outlet,
  redirect,
  useNavigate,
} from '@tanstack/react-router'
import { TanStackRouterDevtools } from '@tanstack/react-router-devtools'
import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { NavigationProgress } from '@/components/navigation-progress'
import { Toaster } from '@/components/ui/sonner'
import { ThemeCustomizationProvider } from '@/context/theme-customization-provider'
import { AccountChangeDialog } from '@/features/auth/components/account-change-dialog'
import { saveAffiliateCode } from '@/features/auth/lib/storage'
import { GeneralError } from '@/features/errors/general-error'
import { NotFoundError } from '@/features/errors/not-found-error'
import { NoticePopupGate } from '@/features/notice-popup/components/notice-popup-gate'
import { getSetupStatus } from '@/features/setup/api'
import { useSystemConfig } from '@/hooks/use-system-config'
import {
  announceAccountChange,
  bootstrapAuthentication,
  checkSessionAfterResume,
  clearAuthenticatedClientState,
  clearAuthentication,
  consumeAccountChangeNotice,
  subscribeUserScopedCacheReset,
} from '@/lib/auth-session'
import {
  subscribeAuthResume,
  subscribeAuthSessionEvents,
} from '@/lib/auth-session-sync'
import { resolveLegacyRoute } from '@/lib/legacy-route'
import {
  AUTH_RESPONSE_USER_MISMATCH,
  RESPONSE_USER_MISMATCH_MESSAGE,
  subscribeResponseUserMismatch,
} from '@/lib/response-identity'
import { flushPendingStaleBundleNotice } from '@/lib/stale-bundle'
import { readStatusForGuard } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

const RESPONSE_MISMATCH_CLEAR_INTERVAL_MS = 60_000

function RootComponent() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const user = useAuthStore((s) => s.auth.user)
  const bootstrapState = useAuthStore((s) => s.auth.bootstrapState)

  // Load system configuration (logo, system name, etc.) from backend
  useSystemConfig({ autoLoad: true })

  // <Toaster> below is mounted now; show a stale-bundle notice that a
  // response raised before the app rendered.
  useEffect(() => {
    flushPendingStaleBundleNotice()
  }, [])

  useEffect(() => {
    const aff = new URLSearchParams(window.location.search).get('aff')?.trim()
    if (aff) {
      saveAffiliateCode(aff)
    }
  }, [])

  // Cached queries belong to one session and one user.
  useEffect(() => subscribeUserScopedCacheReset(queryClient), [queryClient])

  useEffect(
    () =>
      subscribeAuthSessionEvents((event) => {
        const currentSID = useAuthStore.getState().auth.session?.sid

        if (event.kind === 'authenticated') {
          if (event.sid === currentSID) return
          if (currentSID) {
            // Another tab signed this browser in: this tab never carries on
            // as its old account, and after the reload it names the new one.
            const previousUserId = useAuthStore.getState().auth.user?.id
            clearAuthentication(false)
            announceAccountChange(previousUserId)
            return
          }
          window.location.reload()
          return
        }

        if (currentSID && event.sid === currentSID) {
          clearAuthenticatedClientState(queryClient, false)
          void navigate({ to: '/sign-in', replace: true })
        }
      }),
    [navigate, queryClient]
  )

  // A tab that was hidden or restored from the back/forward cache may have
  // missed a cross-tab event: check the session when the browser changed user.
  useEffect(
    () =>
      subscribeAuthResume(() => {
        void (async () => {
          const outcome = await checkSessionAfterResume()
          if (outcome?.kind === 'anonymous') {
            await navigate({ to: '/sign-in', replace: true })
          }
        })()
      }),
    [navigate]
  )

  // A response answered for another user was blocked: drop everything cached
  // and say so once, however many requests were affected. Clearing makes the
  // mounted queries fetch again, so it happens at most once a minute; a query
  // blocked again just fails (it is never retried) instead of looping.
  useEffect(() => {
    let clearedAt = Number.NEGATIVE_INFINITY
    return subscribeResponseUserMismatch(() => {
      if (Date.now() - clearedAt >= RESPONSE_MISMATCH_CLEAR_INTERVAL_MS) {
        clearedAt = Date.now()
        queryClient.clear()
      }
      toast.error(t(RESPONSE_USER_MISMATCH_MESSAGE), {
        id: AUTH_RESPONSE_USER_MISMATCH,
      })
    })
  }, [queryClient, t])

  useEffect(() => {
    if (bootstrapState !== 'complete') return
    const name = consumeAccountChangeNotice(user)
    if (name) {
      toast.warning(
        t(
          'This browser is now signed in as {{name}}. The previous account was signed out in this tab.',
          { name }
        )
      )
    }
  }, [bootstrapState, user, t])

  return (
    <ThemeCustomizationProvider>
      <NavigationProgress />
      <Outlet />
      <AccountChangeDialog />
      <Toaster closeButton duration={5000} position='top-center' richColors />
      <NoticePopupGate />
      {import.meta.env.MODE === 'development' && (
        <>
          <ReactQueryDevtools buttonPosition='bottom-left' />
          <TanStackRouterDevtools position='bottom-right' />
        </>
      )}
    </ThemeCustomizationProvider>
  )
}

// 同一页面会话内避免重复检查；刷新后重新校验当前服务实例。
let setupStatusChecked = false

// 启动时判断初始化状态最多分别等 /api/status 和 /api/setup 这么久，服务端卡住时也能进入页面。
const SETUP_CHECK_TIMEOUT_MS = 8000

/**
 * 系统是否已初始化：/api/status 快照（与 main.tsx 共用一次请求）说已初始化就直接采用；
 * 状态请求失败或超时、或快照说尚未初始化时（同一标签页或其他标签页刚完成初始化，快照可能已过时），
 * 再查 /api/setup。都拿不到结果时返回 null，与以前一样继续进入页面。
 */
async function readSetupDone(
  queryClient: QueryClient
): Promise<boolean | null> {
  const status = await readStatusForGuard(queryClient, SETUP_CHECK_TIMEOUT_MS)
  if (status?.setup === true) return true

  const setup = await getSetupStatus({
    timeout: SETUP_CHECK_TIMEOUT_MS,
  }).catch((error) => {
    if (import.meta.env.DEV) {
      // eslint-disable-next-line no-console
      console.warn('[root.beforeLoad] setup status check failed', error)
    }
    return null
  })
  if (setup?.success && setup.data) return Boolean(setup.data.status)
  return null
}

export const Route = createRootRouteWithContext<{
  queryClient: QueryClient
}>()({
  // 应用初始化与路由解析前统一校验会话
  beforeLoad: async ({ context, location }) => {
    const legacyTarget = resolveLegacyRoute(location.href)
    if (legacyTarget) {
      throw redirect({ href: legacyTarget, replace: true })
    }

    const pathname = location?.pathname || ''
    const needsSetupCheck =
      !setupStatusChecked && !pathname.startsWith('/setup')
    // main.tsx 已在请求 /api/status 时发起了刷新，这里复用同一个请求。
    const authBootstrap = bootstrapAuthentication()

    // 只检查 setup 状态（如果需要）
    if (needsSetupCheck) {
      const [setupDone] = await Promise.all([
        readSetupDone(context.queryClient),
        authBootstrap,
      ])

      if (setupDone === false) {
        throw redirect({ to: '/setup' })
      }
      if (setupDone === true) setupStatusChecked = true
    } else {
      await authBootstrap
    }
  },
  component: RootComponent,
  notFoundComponent: NotFoundError,
  errorComponent: GeneralError,
})
