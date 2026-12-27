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
import { zodResolver } from '@hookform/resolvers/zod'
import i18next from 'i18next'
import { useId, useMemo } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Separator } from '@/components/ui/separator'
import { Switch } from '@/components/ui/switch'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import {
  SettingsForm,
  SettingsFormGrid,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useUpdateOption } from '../hooks/use-update-option'
import type { UpdateOptionRequest } from '../types'
import { safeNumberFieldProps } from '../utils/numeric-field'
import { HistoryLogCleanup } from './history-log-cleanup'
import {
  parseRejectTexts,
  rejectTextsSchema,
  serializeRejectTexts,
} from './reject-texts'
import { RejectTextsFields } from './reject-texts-fields'
import { ServerLogFiles } from './server-log-files'
import {
  MAX_USER_IP_RECORD_DAYS,
  UserIpRecordFields,
} from './user-ip-record-fields'

// The message of the server for the same limits.
const userIpRecordDaysError = () =>
  i18next.t(
    'The days to keep IP addresses must be a whole number between 1 and {{max}}',
    { max: MAX_USER_IP_RECORD_DAYS }
  )

const logSettingsSchema = z.object({
  LogConsumeEnabled: z.boolean(),
  LogResponseModelEnabled: z.boolean(),
  UserIpRecordEnabled: z.boolean(),
  UserIpRecordDays: z
    .number()
    .int({ error: userIpRecordDaysError })
    .min(1, { error: userIpRecordDaysError })
    .max(MAX_USER_IP_RECORD_DAYS, { error: userIpRecordDaysError }),
  log_setting: z.object({
    user_export_enabled: z.boolean(),
    max_range_days: z.number().int().min(1),
    reject_texts: rejectTextsSchema,
  }),
  system_task_setting: z.object({
    retention_days: z.number().int().min(1),
  }),
})

type LogSettingsFormValues = z.infer<typeof logSettingsSchema>

type LogSettingsSectionProps = {
  defaultValues: {
    LogConsumeEnabled: boolean
    LogResponseModelEnabled: boolean
    UserIpRecordEnabled: boolean
    UserIpRecordDays: number
    'log_setting.user_export_enabled': boolean
    'log_setting.max_range_days': number
    'log_setting.reject_texts': string
    'system_task_setting.retention_days': number
  }
}

export function LogSettingsSection(props: LogSettingsSectionProps) {
  const { t } = useTranslation()
  const user = useAuthStore((s) => s.auth.user)
  const isRoot = user?.role === ROLE.SUPER_ADMIN
  // History log cleanup also deletes top-up records, so the server needs
  // billing:write besides ops:write; a deputy admin never holds it.
  const canCleanHistoryLogs =
    holdsAdminPermission(
      user,
      ADMIN_PERMISSION_RESOURCES.OPS,
      ADMIN_PERMISSION_ACTIONS.WRITE
    ) &&
    holdsAdminPermission(
      user,
      ADMIN_PERMISSION_RESOURCES.BILLING,
      ADMIN_PERMISSION_ACTIONS.WRITE
    )
  const updateOption = useUpdateOption()
  const recordingTitleId = useId()
  const searchTitleId = useId()
  const taskHistoryTitleId = useId()
  const formDefaults = useMemo<LogSettingsFormValues>(
    () => ({
      LogConsumeEnabled: props.defaultValues.LogConsumeEnabled,
      LogResponseModelEnabled: props.defaultValues.LogResponseModelEnabled,
      UserIpRecordEnabled: props.defaultValues.UserIpRecordEnabled,
      UserIpRecordDays: props.defaultValues.UserIpRecordDays,
      log_setting: {
        user_export_enabled:
          props.defaultValues['log_setting.user_export_enabled'],
        max_range_days: props.defaultValues['log_setting.max_range_days'],
        reject_texts: parseRejectTexts(
          props.defaultValues['log_setting.reject_texts']
        ),
      },
      system_task_setting: {
        retention_days:
          props.defaultValues['system_task_setting.retention_days'],
      },
    }),
    [props.defaultValues]
  )
  const form = useForm<LogSettingsFormValues>({
    resolver: zodResolver(logSettingsSchema),
    defaultValues: formDefaults,
  })

  useResetForm(form, formDefaults)

  const onSubmit = async (values: LogSettingsFormValues) => {
    const updates: UpdateOptionRequest[] = []
    const rejectTexts = serializeRejectTexts(values.log_setting.reject_texts)
    if (
      rejectTexts !==
      serializeRejectTexts(formDefaults.log_setting.reject_texts)
    ) {
      updates.push({ key: 'log_setting.reject_texts', value: rejectTexts })
    }
    const changes = [
      ['LogConsumeEnabled', values.LogConsumeEnabled],
      ['LogResponseModelEnabled', values.LogResponseModelEnabled],
      ['UserIpRecordEnabled', values.UserIpRecordEnabled],
      ['UserIpRecordDays', values.UserIpRecordDays],
      [
        'log_setting.user_export_enabled',
        values.log_setting.user_export_enabled,
      ],
      ['log_setting.max_range_days', values.log_setting.max_range_days],
      [
        'system_task_setting.retention_days',
        values.system_task_setting.retention_days,
      ],
    ] as const
    for (const [key, value] of changes) {
      if (value !== props.defaultValues[key]) updates.push({ key, value })
    }
    if (updates.length > 0) await updateOption.mutateAsync(updates)
  }

  return (
    <SettingsSection title={t('Log Maintenance')} className='gap-6'>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
            saveLabel='Save log settings'
          />
          <div
            role='group'
            aria-labelledby={recordingTitleId}
            className='flex min-w-0 flex-col gap-4'
          >
            <h4 id={recordingTitleId} className='font-medium'>
              {t('Log recording')}
            </h4>
            <FormField
              control={form.control}
              name='LogConsumeEnabled'
              render={({ field }) => (
                <SettingsSwitchItem>
                  <SettingsSwitchContent>
                    <FormLabel>{t('Record quota usage')}</FormLabel>
                    <FormDescription>
                      {t(
                        'Track per-request consumption to power usage analytics. Keeping this on increases database writes.'
                      )}
                    </FormDescription>
                  </SettingsSwitchContent>
                  <FormControl>
                    <Switch
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  </FormControl>
                  <FormMessage />
                </SettingsSwitchItem>
              )}
            />
            <FormField
              control={form.control}
              name='LogResponseModelEnabled'
              render={({ field }) => (
                <SettingsSwitchItem>
                  <SettingsSwitchContent>
                    <FormLabel>
                      {t('Show response model in usage logs')}
                    </FormLabel>
                    <FormDescription>
                      {t(
                        'Show the model name returned by the upstream when it differs from the requested model. Applies to all users, including administrators; the data is still recorded while hidden.'
                      )}
                    </FormDescription>
                  </SettingsSwitchContent>
                  <FormControl>
                    <Switch
                      checked={field.value}
                      onCheckedChange={field.onChange}
                    />
                  </FormControl>
                  <FormMessage />
                </SettingsSwitchItem>
              )}
            />
          </div>

          {isRoot && (
            <>
              <Separator />
              <UserIpRecordFields />
            </>
          )}

          <Separator />

          <div
            role='group'
            aria-labelledby={searchTitleId}
            className='flex min-w-0 flex-col gap-4'
          >
            <h4 id={searchTitleId} className='font-medium'>
              {t('Log search and export')}
            </h4>
            <SettingsFormGrid>
              <FormField
                control={form.control}
                name='log_setting.user_export_enabled'
                render={({ field }) => (
                  <SettingsSwitchItem>
                    <SettingsSwitchContent>
                      <FormLabel>{t('Allow users to export logs')}</FormLabel>
                      <FormDescription>
                        {t(
                          'Users can download their own logs from the usage log page. Administrators can always export.'
                        )}
                      </FormDescription>
                    </SettingsSwitchContent>
                    <FormControl>
                      <Switch
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    </FormControl>
                    <FormMessage />
                  </SettingsSwitchItem>
                )}
              />
              <FormField
                control={form.control}
                name='log_setting.max_range_days'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Longest log time range (days)')}</FormLabel>
                    <FormControl>
                      <Input
                        type='number'
                        min={1}
                        step={1}
                        {...safeNumberFieldProps(field)}
                      />
                    </FormControl>
                    <FormDescription>
                      {t(
                        'The longest time range a user can view at once in the logs and on the dashboard, and the longest range any export can cover.'
                      )}
                    </FormDescription>
                    <FormMessage />
                  </FormItem>
                )}
              />
            </SettingsFormGrid>
          </div>

          <Separator />

          <RejectTextsFields />

          <Separator />

          <div
            role='group'
            aria-labelledby={taskHistoryTitleId}
            className='flex min-w-0 flex-col gap-4'
          >
            <h4 id={taskHistoryTitleId} className='font-medium'>
              {t('System task records')}
            </h4>
            <SettingsFormGrid>
              <FormField
                control={form.control}
                name='system_task_setting.retention_days'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Keep finished tasks for (days)')}</FormLabel>
                    <FormControl>
                      <Input
                        type='number'
                        min={1}
                        step={1}
                        placeholder='30'
                        {...safeNumberFieldProps(field)}
                      />
                    </FormControl>
                    <FormDescription>
                      {t(
                        'Finished system tasks older than this are deleted automatically every day.'
                      )}
                    </FormDescription>
                    <FormMessage />
                  </FormItem>
                )}
              />
            </SettingsFormGrid>
          </div>
        </SettingsForm>
      </Form>

      {canCleanHistoryLogs && (
        <>
          <Separator />
          <HistoryLogCleanup />
        </>
      )}

      <Separator />

      <ServerLogFiles />
    </SettingsSection>
  )
}
