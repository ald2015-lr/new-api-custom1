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
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import { useFormContext } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { SideDrawerSection } from '@/components/drawer-layout'
import { MultiSelect } from '@/components/multi-select'
import { Alert, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import {
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { getEnabledModels } from '@/features/channels/api'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { blocksEveryModel, matchDeniedModel, type UserFormValues } from '../lib'

type UserAccessRestrictionsSectionProps = {
  /** Groups returned by /api/group/ */
  groups: string[]
}

/**
 * Denied groups and denied model rules of the user being edited. The server
 * enforces both; the preview only shows which enabled models a rule hits.
 */
export function UserAccessRestrictionsSection(
  props: UserAccessRestrictionsSectionProps
) {
  const { t } = useTranslation()
  const form = useFormContext<UserFormValues>()
  const currentUser = useAuthStore((s) => s.auth.user)
  const groupsLabelId = useId()
  const modelsLabelId = useId()
  const previewLabelId = useId()
  const [previewOpen, setPreviewOpen] = useState(false)

  const ownGroup = form.watch('group') ?? ''
  const restrictions = form.watch('access_restrictions')
  const deniedGroups = useMemo(
    () => restrictions?.denied_groups ?? [],
    [restrictions?.denied_groups]
  )
  const deniedModels = useMemo(
    () => restrictions?.denied_models ?? [],
    [restrictions?.denied_models]
  )

  // The enabled-model list needs channel:read, which root can take away.
  const canReadChannels = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.READ
  )
  const enabledModelsQuery = useQuery({
    queryKey: ['enabled-models'],
    queryFn: async () => requireServerSuccess(await getEnabledModels()),
    enabled: canReadChannels && deniedModels.length > 0,
    meta: { errorToast: false, errorPage: false },
  })

  // Every group except `auto` and the user's own group, plus every stored
  // value, so an entry that no longer applies can still be seen and removed.
  const groupOptions = useMemo(() => {
    const known = new Set(props.groups)
    const values = props.groups.filter(
      (group) => group !== 'auto' && group !== ownGroup
    )
    for (const group of deniedGroups) {
      if (!values.includes(group)) values.push(group)
    }
    return values.map((group) => {
      let hint: string | undefined
      if (group === ownGroup) {
        hint = t('Current group of the user, not in effect')
      } else if (!known.has(group)) {
        hint = t('Group no longer exists')
      }
      return { value: group, label: group, hint }
    })
  }, [props.groups, ownGroup, deniedGroups, t])

  const flaggedGroups = groupOptions.filter(
    (option) => option.hint && deniedGroups.includes(option.value)
  )

  const blockedModels = useMemo(
    () =>
      (enabledModelsQuery.data?.data ?? []).filter(
        (model) => matchDeniedModel(deniedModels, model) !== null
      ),
    [enabledModelsQuery.data, deniedModels]
  )
  const showPreview =
    canReadChannels && deniedModels.length > 0 && enabledModelsQuery.isSuccess

  if (!restrictions) return null

  return (
    <SideDrawerSection>
      <h3 className='text-sm font-medium'>{t('Usage restrictions')}</h3>

      <FormField
        control={form.control}
        name='access_restrictions.denied_groups'
        render={({ field }) => (
          <FormItem>
            <FormLabel id={groupsLabelId}>{t('Denied groups')}</FormLabel>
            <FormControl>
              <MultiSelect
                options={groupOptions}
                selected={field.value ?? []}
                onChange={field.onChange}
                placeholder={t('Select groups to deny')}
                aria-labelledby={groupsLabelId}
              />
            </FormControl>
            <FormDescription className='text-xs'>
              {t(
                'The user cannot use the selected groups: existing API keys on them are refused, and new API keys and auto groups will not pick them.'
              )}
            </FormDescription>
            {flaggedGroups.length > 0 && (
              <ul className='text-warning flex flex-col gap-0.5 text-xs'>
                {flaggedGroups.map((option) => (
                  <li key={option.value}>
                    {t('{{name}}: {{reason}}', {
                      name: option.value,
                      reason: option.hint,
                    })}
                  </li>
                ))}
              </ul>
            )}
            <FormMessage />
          </FormItem>
        )}
      />

      <FormField
        control={form.control}
        name='access_restrictions.denied_models'
        render={({ field }) => (
          <FormItem>
            <FormLabel id={modelsLabelId}>{t('Denied models')}</FormLabel>
            <FormControl>
              <MultiSelect
                options={[]}
                selected={field.value ?? []}
                onChange={field.onChange}
                placeholder={t('Enter a model keyword and press Enter')}
                emptyText={t('Enter a model keyword and press Enter')}
                allowCreate
                aria-labelledby={modelsLabelId}
              />
            </FormControl>
            <FormDescription className='text-xs'>
              {t(
                'Enter a keyword to block a whole family: claude blocks every model whose name contains claude (case-insensitive). You can also use * as a wildcard, for example gpt-4*.'
              )}
            </FormDescription>
            {blocksEveryModel(deniedModels) && (
              <Alert variant='destructive'>
                <AlertTriangle aria-hidden='true' />
                <AlertTitle>{t('This blocks every model')}</AlertTitle>
              </Alert>
            )}
            {showPreview && (
              <Collapsible open={previewOpen} onOpenChange={setPreviewOpen}>
                <div className='text-muted-foreground flex flex-wrap items-center gap-x-2 gap-y-1 text-xs'>
                  <span id={previewLabelId}>
                    {t('These rules block {{count}} models', {
                      count: blockedModels.length,
                    })}
                  </span>
                  {blockedModels.length > 0 && (
                    <CollapsibleTrigger
                      render={
                        <Button
                          type='button'
                          variant='link'
                          size='sm'
                          className='h-auto p-0 text-xs'
                        />
                      }
                    >
                      {previewOpen
                        ? t('Hide blocked models')
                        : t('Show blocked models')}
                    </CollapsibleTrigger>
                  )}
                </div>
                <CollapsibleContent>
                  <ul
                    aria-labelledby={previewLabelId}
                    className='bg-muted/40 mt-2 max-h-48 overflow-y-auto rounded-md px-3 py-2 font-mono text-xs'
                  >
                    {blockedModels.map((model) => (
                      <li key={model} className='break-all'>
                        {model}
                      </li>
                    ))}
                  </ul>
                </CollapsibleContent>
              </Collapsible>
            )}
            <FormMessage />
          </FormItem>
        )}
      />
    </SideDrawerSection>
  )
}
