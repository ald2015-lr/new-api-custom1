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
import { useMemo, useState, type FormEvent } from 'react'
import type { Resolver } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { DateTimePicker } from '@/components/datetime-picker'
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
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { getCurrencyDisplay } from '@/lib/currency'
import { formatQuota } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { dateToUnixTimestamp, getLocalTimeZoneLabel } from '@/lib/time'

import { FormDirtyIndicator } from '../components/form-dirty-indicator'
import { FormNavigationGuard } from '../components/form-navigation-guard'
import {
  SettingsForm,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { SettingsPageFormActions } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useSettingsForm } from '../hooks/use-settings-form'
import { useUpdateEmptyRefundOptions } from '../hooks/use-update-option'
import {
  clearableNumberChange,
  integerRangeSchema,
} from '../utils/numeric-field'
import { EmptyRefundOverview } from './empty-refund-overview'

// The bounds the server enforces
// (setting/operation_setting/empty_refund_setting.go).
const MAX_DAYS = 365
const MAX_ABORTED_WAIT_SECONDS = 3600
const MAX_EXCLUDED_MODELS_LENGTH = 2000
const MAX_UNIX_TIME = 253402300799
const SECONDS_PER_DAY = 24 * 60 * 60

const emptyRefundSchema = z.object({
  empty_refund_setting: z
    .object({
      enabled: z.boolean(),
      // The wallet ceiling, common.MaxWalletQuota, is 2^53 - 1.
      daily_limit_quota: integerRangeSchema(
        1,
        Number.MAX_SAFE_INTEGER,
        'The daily refund limit must be an integer between 1 and {{max}}'
      ),
      max_days: integerRangeSchema(
        1,
        MAX_DAYS,
        'The refund period must be an integer between 1 and {{max}} days'
      ),
      start_time: integerRangeSchema(
        0,
        MAX_UNIX_TIME,
        'Invalid refund start time'
      ),
      refund_refused: z.boolean(),
      refund_aborted: z.boolean(),
      aborted_wait_seconds: integerRangeSchema(
        0,
        MAX_ABORTED_WAIT_SECONDS,
        'The waiting time must be an integer between 0 and {{max}} seconds'
      ),
      excluded_models: z.string().max(MAX_EXCLUDED_MODELS_LENGTH, {
        error: () =>
          i18next.t('The excluded models can have at most {{max}} characters', {
            max: MAX_EXCLUDED_MODELS_LENGTH,
          }),
      }),
    })
    .superRefine((setting, ctx) => {
      if (!setting.enabled || setting.start_time > 0) return
      ctx.addIssue({
        code: 'custom',
        path: ['start_time'],
        message: i18next.t('Set the start time before you turn on refunds'),
      })
    }),
})

type EmptyRefundFormValues = z.infer<typeof emptyRefundSchema>

type EmptyRefundSectionProps = {
  defaultValues: EmptyRefundFormValues
}

/** The empty response refund's options and what users got back with it. */
export function EmptyRefundSection(props: EmptyRefundSectionProps) {
  const { t } = useTranslation()
  const updateOptions = useUpdateEmptyRefundOptions()
  const { form, handleSubmit, isDirty, isSubmitting } =
    useSettingsForm<EmptyRefundFormValues>({
      resolver: zodResolver(emptyRefundSchema) as Resolver<
        EmptyRefundFormValues,
        unknown,
        EmptyRefundFormValues
      >,
      defaultValues: props.defaultValues,
      // One request: refunds must not start with the old limits.
      onSubmit: async (_data, changedFields) => {
        await updateOptions.mutateAsync(
          changedFields as Record<string, string | number | boolean>
        )
      },
    })

  const currency = getCurrencyDisplay()
  const startTime = form.watch('empty_refund_setting.start_time')
  // One Date per time: the picker shows its value again whenever it changes.
  const startDate = useMemo(
    () => (startTime > 0 ? new Date(startTime * 1000) : undefined),
    [startTime]
  )

  // A longer period reaches no further back than the start time: without a word
  // about it the setting would seem not to work.
  const [openedAt] = useState(() => Date.now() / 1000)
  const daysSinceStart = Math.max(
    0,
    Math.ceil((openedAt - startTime) / SECONDS_PER_DAY)
  )
  const maxDays = Number(form.watch('empty_refund_setting.max_days'))
  const startTimeShortensPeriod = startTime > 0 && daysSinceStart < maxDays

  const save = async (event?: FormEvent) => {
    event?.preventDefault()
    try {
      await handleSubmit()
    } catch (error) {
      // The failed request was already shown; the form keeps its values.
      handleServerError(error, t('Failed to update setting'))
    }
  }

  return (
    <SettingsSection title={t('Empty Response Refund')}>
      <FormNavigationGuard when={isDirty} />
      <Form {...form}>
        <SettingsForm onSubmit={save}>
          <SettingsPageFormActions
            onSave={() => void save()}
            isSaving={updateOptions.isPending || isSubmitting}
          />
          <FormDirtyIndicator isDirty={isDirty} />

          <FormField
            control={form.control}
            name='empty_refund_setting.enabled'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Allow users to refund empty responses')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      'Adds a page where users get back the wallet quota of requests that returned no output. A refund is no recharge: it earns no invite commission and makes nobody a paid user.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.daily_limit_quota'
            render={({ field }) => (
              <FormItem className='self-start'>
                <FormLabel>{t('Daily refund limit per user')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={1}
                    step={1}
                    value={field.value ?? ''}
                    onChange={clearableNumberChange(field.onChange)}
                    name={field.name}
                    onBlur={field.onBlur}
                    ref={field.ref}
                  />
                </FormControl>
                <FormDescription>
                  {t('{{formattedQuota}} per user and Beijing day', {
                    formattedQuota: formatQuota(Number(field.value) || 0),
                  })}
                  {currency.meta.kind !== 'tokens' && (
                    <span className='block'>
                      {t(
                        'Enter {{units}} for {{amount}}. The limit can be as high as you like.',
                        {
                          units: currency.config.quotaPerUnit,
                          amount: formatQuota(currency.config.quotaPerUnit),
                        }
                      )}
                    </span>
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.max_days'
            render={({ field }) => (
              <FormItem className='self-start'>
                <FormLabel>{t('Longest period (days)')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={1}
                    max={MAX_DAYS}
                    step={1}
                    value={field.value ?? ''}
                    onChange={clearableNumberChange(field.onChange)}
                    name={field.name}
                    onBlur={field.onBlur}
                    ref={field.ref}
                  />
                </FormControl>
                <FormDescription>
                  {t('How far back users can search, 1 to {{max}} days', {
                    max: MAX_DAYS,
                  })}
                  {startTimeShortensPeriod && (
                    <span className='text-warning block'>
                      {t(
                        'For now users can only search the last {{days}} days, because of the time set in "Only refund requests since".',
                        { days: daysSinceStart }
                      )}
                    </span>
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.start_time'
            render={({ field }) => (
              <FormItem className='lg:col-span-2'>
                <FormLabel>{t('Only refund requests since')}</FormLabel>
                <FormControl>
                  <DateTimePicker
                    label={t('Only refund requests since')}
                    value={startDate}
                    onChange={(date) =>
                      field.onChange(date ? dateToUnixTimestamp(date) : 0)
                    }
                    placeholder={t('Not set')}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Earlier requests are never refunded. If you used another refund system before, import its refunds first or choose the time you stopped it; otherwise they are paid twice.'
                  )}{' '}
                  {t('Time zone: {{zone}}', {
                    zone: getLocalTimeZoneLabel(startDate),
                  })}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.refund_refused'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>{t('Refund refused answers')}</FormLabel>
                  <FormDescription>
                    {t(
                      'Requests without output because the model refused or a content filter blocked them.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.refund_aborted'
            render={({ field }) => (
              <SettingsSwitchItem>
                <SettingsSwitchContent>
                  <FormLabel>
                    {t('Refund requests the client closed')}
                  </FormLabel>
                  <FormDescription>
                    {t(
                      'A user can close a request on purpose before the first word and get its cost back while you still pay the upstream. Some channels do not record who closed the request.'
                    )}
                  </FormDescription>
                </SettingsSwitchContent>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </SettingsSwitchItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.aborted_wait_seconds'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Refund after a long wait (seconds)')}</FormLabel>
                <FormControl>
                  <Input
                    type='number'
                    min={0}
                    max={MAX_ABORTED_WAIT_SECONDS}
                    step={1}
                    value={field.value ?? ''}
                    onChange={clearableNumberChange(field.onChange)}
                    name={field.name}
                    onBlur={field.onBlur}
                    ref={field.ref}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'With the switch above off, a request the client closed is still refunded if it had waited at least this long without a single word. 0 refunds none of them.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='empty_refund_setting.excluded_models'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Excluded models')}</FormLabel>
                <FormControl>
                  <Textarea rows={4} {...field} />
                </FormControl>
                <FormDescription>
                  {t(
                    'One per line. A model is excluded when its name contains the text; letter case does not matter. Embedding, rerank, image, audio and moderation models are always excluded.'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        </SettingsForm>
      </Form>

      <EmptyRefundOverview />
    </SettingsSection>
  )
}
