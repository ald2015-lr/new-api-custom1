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
import { LayoutDashboard } from 'lucide-react'
import { useCallback, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { IconBadge } from '@/components/ui/icon-badge'
import { Switch } from '@/components/ui/switch'
import { parseSidebarModulesAdmin } from '@/features/system-settings/maintenance/config'
import { useStatus } from '@/hooks/use-status'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  PROFILE_OWNER_MISMATCH,
  PROFILE_OWNER_MISMATCH_MESSAGE,
} from '@/lib/response-identity'
import { AuthOperationError } from '@/lib/secure-verification'
import { useAuthStore } from '@/stores/auth-store'

import { getUserProfile } from '../api'

type SidebarModuleConfig = {
  enabled: boolean
  [key: string]: boolean
}

type SidebarModulesConfig = Record<string, SidebarModuleConfig>

type SectionDef = {
  key: string
  title: string
  description: string
  modules: { key: string; title: string; description: string }[]
}

export function SidebarModulesCard() {
  const { t } = useTranslation()
  const { status } = useStatus()
  const [loading, setLoading] = useState(false)
  const [config, setConfig] = useState<SidebarModulesConfig>({})
  // The user whose settings the card shows; saving is allowed only for them.
  const [ownerId, setOwnerId] = useState<number | null>(null)
  // Until the settings are loaded there is nothing to save: a failed load
  // offers a retry instead of defaults that would overwrite the saved ones.
  const [loadState, setLoadState] = useState<'loading' | 'loaded' | 'failed'>(
    'loading'
  )

  const sectionDefs: SectionDef[] = [
    {
      key: 'chat',
      title: t('Chat Area'),
      description: t('Playground and chat functions'),
      modules: [
        {
          key: 'playground',
          title: t('Playground'),
          description: t('AI model testing environment'),
        },
        {
          key: 'chat',
          title: t('Chat'),
          description: t('Chat session management'),
        },
      ],
    },
    {
      key: 'console',
      title: t('Console Area'),
      description: t('Data management and log viewing'),
      modules: [
        {
          key: 'detail',
          title: t('Dashboard'),
          description: t('System data statistics'),
        },
        {
          key: 'token',
          title: t('Token Management'),
          description: t('API token management'),
        },
        {
          key: 'log',
          title: t('Usage Logs'),
          description: t('API usage records'),
        },
        {
          key: 'audit',
          title: t('Audit Logs'),
          description: t('Login, security and access records'),
        },
        {
          key: 'midjourney',
          title: t('Drawing Logs'),
          description: t('Drawing task records'),
        },
        {
          key: 'task',
          title: t('Task Logs'),
          description: t('System task records'),
        },
      ],
    },
    {
      key: 'personal',
      title: t('Personal Center Area'),
      description: t('User personal functions'),
      modules: [
        {
          key: 'topup',
          title: t('Wallet Management'),
          description: t('Balance and top-up management'),
        },
        {
          key: 'personal',
          title: t('Personal Settings'),
          description: t('Personal info settings'),
        },
        {
          key: 'security',
          title: t('Security & Access'),
          description: t('Manage your security settings and account access'),
        },
      ],
    },
  ]

  const adminConfig = parseSidebarModulesAdmin(
    status?.SidebarModulesAdmin as string | null | undefined
  )
  const visibleSectionDefs = status
    ? sectionDefs.flatMap((section) => {
        const adminSection = adminConfig[section.key]
        if (!adminSection?.enabled) return []

        const modules = section.modules.filter(
          (module) => adminSection[module.key] === true
        )
        return modules.length ? [{ ...section, modules }] : []
      })
    : []

  const loadConfig = useCallback(async () => {
    setLoadState('loading')
    try {
      // getUserProfile rejects a profile that is not the signed-in user's.
      const res = await getUserProfile()
      if (!res.success || !res.data) {
        setOwnerId(null)
        setLoadState('failed')
        return
      }
      let parsed: SidebarModulesConfig = {}
      try {
        if (res.data.sidebar_modules) {
          parsed = JSON.parse(res.data.sidebar_modules)
        }
      } catch {
        parsed = {}
      }
      setConfig(parsed)
      setOwnerId(res.data.id)
      setLoadState('loaded')
    } catch {
      setOwnerId(null)
      setLoadState('failed')
    }
  }, [])

  useEffect(() => {
    loadConfig()
  }, [loadConfig])

  const toggleSection = (sectionKey: string, val: boolean) => {
    setConfig((prev) => ({
      ...prev,
      [sectionKey]: { ...prev[sectionKey], enabled: val },
    }))
  }

  const toggleModule = (
    sectionKey: string,
    moduleKey: string,
    val: boolean
  ) => {
    setConfig((prev) => ({
      ...prev,
      [sectionKey]: { ...prev[sectionKey], [moduleKey]: val },
    }))
  }

  const handleSave = async () => {
    const userId = useAuthStore.getState().auth.user?.id
    if (ownerId === null || userId !== ownerId) {
      handleServerError(
        new AuthOperationError(
          PROFILE_OWNER_MISMATCH_MESSAGE,
          PROFILE_OWNER_MISMATCH
        )
      )
      return
    }
    setLoading(true)
    try {
      const serialized = JSON.stringify(config)
      const res = await api.put('/api/user/self', {
        sidebar_modules: serialized,
      })
      if (res.data.success) {
        // Sync to auth-store so useSidebarConfig re-runs and the sidebar
        // updates immediately without needing a page refresh. Ignored when
        // the tab signed in as someone else meanwhile.
        useAuthStore
          .getState()
          .auth.updateUser(ownerId, { sidebar_modules: serialized })
        toast.success(t('Saved successfully'))
      } else {
        handleServerError(res.data, t('Save failed'))
      }
    } catch (error) {
      handleServerError(error, t('Save failed, please retry'))
    } finally {
      setLoading(false)
    }
  }

  const handleReset = () => {
    const defaults: SidebarModulesConfig = {}
    for (const sec of visibleSectionDefs) {
      defaults[sec.key] = { enabled: true }
      for (const mod of sec.modules) defaults[sec.key][mod.key] = true
    }
    setConfig(defaults)
    toast.success(t('Reset to default configuration'))
  }

  if (!status) return null

  return (
    <Card data-card-hover='false' className='gap-0 overflow-hidden py-0'>
      <CardHeader className='border-b p-3 !pb-3 sm:p-5 sm:!pb-5'>
        <div className='flex items-center gap-3'>
          <IconBadge tone='info' size='title'>
            <LayoutDashboard />
          </IconBadge>
          <div className='min-w-0'>
            <CardTitle className='text-lg tracking-tight sm:text-xl'>
              {t('Sidebar Personal Settings')}
            </CardTitle>
            <CardDescription className='text-xs sm:text-sm'>
              {t('Customize sidebar display content')}
            </CardDescription>
          </div>
        </div>
      </CardHeader>
      <CardContent className='space-y-4 p-3 sm:space-y-5 sm:p-5'>
        {loadState === 'loading' && <LoadingState />}
        {loadState === 'failed' && (
          <ErrorState
            title={t('Failed to load settings')}
            onRetry={() => void loadConfig()}
            className='min-h-[200px]'
          />
        )}
        {loadState === 'loaded' && (
          <>
            {visibleSectionDefs.map((section) => {
              const sectionEnabled = config[section.key]?.enabled !== false
              return (
                <div
                  key={section.key}
                  className='bg-background/60 rounded-xl border p-3'
                >
                  <div className='flex items-start justify-between gap-3'>
                    <div className='min-w-0'>
                      <p className='text-sm font-medium'>{section.title}</p>
                      <p className='text-muted-foreground text-xs'>
                        {section.description}
                      </p>
                    </div>
                    <Switch
                      checked={sectionEnabled}
                      onCheckedChange={(v) => toggleSection(section.key, v)}
                    />
                  </div>
                  <div className='mt-3 grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-1'>
                    {section.modules.map((mod) => (
                      <div
                        key={mod.key}
                        className={`flex min-h-16 items-center justify-between rounded-lg border p-3 ${
                          sectionEnabled ? '' : 'opacity-50'
                        }`}
                      >
                        <div className='mr-2 min-w-0'>
                          <p className='truncate text-sm font-medium'>
                            {mod.title}
                          </p>
                          <p className='text-muted-foreground truncate text-xs'>
                            {mod.description}
                          </p>
                        </div>
                        <Switch
                          checked={config[section.key]?.[mod.key] !== false}
                          onCheckedChange={(v) =>
                            toggleModule(section.key, mod.key, v)
                          }
                          disabled={!sectionEnabled}
                        />
                      </div>
                    ))}
                  </div>
                </div>
              )
            })}

            <div className='flex flex-col-reverse gap-2 border-t pt-4 sm:flex-row sm:justify-end'>
              <Button variant='outline' onClick={handleReset}>
                {t('Reset to Default')}
              </Button>
              <Button onClick={handleSave} disabled={loading}>
                {loading ? t('Saving...') : t('Save Changes')}
              </Button>
            </div>
          </>
        )}
      </CardContent>
    </Card>
  )
}
