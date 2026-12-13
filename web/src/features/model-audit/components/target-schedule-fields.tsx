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
import type { UseFormReturn } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Checkbox } from '@/components/ui/checkbox'
import {
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { AUDIT_PROTOCOLS } from '../constants'
import { useCachedOverview } from '../hooks/use-model-audit'
import { type TargetFormValues, geminiNameValid } from '../lib/target-form'
import { NumberInput } from './number-input'

type TargetScheduleFieldsProps = {
  form: UseFormReturn<TargetFormValues>
}

/**
 * The two checks of a name: regular quick checks (the default) and the
 * optional deep comparison (`enabled`; saved off until its baseline is
 * ready).
 */
export function TargetCheckSwitches(props: TargetScheduleFieldsProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const form = props.form
  const cycleDays = useCachedOverview().data?.quick_coverage?.cycle_days ?? 0
  return (
    <>
      <FormField
        control={form.control}
        name='quickCheck'
        render={({ field }) => (
          <FormItem className='flex flex-row items-center justify-between gap-4'>
            <div className='space-y-1'>
              <FormLabel>{t('Include in regular quick checks')}</FormLabel>
              {cycleDays > 0 && (
                <FormDescription>
                  {t(
                    'With the current budget, about once every {{days}} days',
                    { days: formatNumber(cycleDays, locale) }
                  )}
                </FormDescription>
              )}
            </div>
            <FormControl>
              <Switch checked={field.value} onCheckedChange={field.onChange} />
            </FormControl>
          </FormItem>
        )}
      />
      <FormField
        control={form.control}
        name='enabled'
        render={({ field }) => (
          <FormItem className='flex flex-row items-center justify-between gap-4'>
            <div className='space-y-1'>
              <FormLabel>{t('Deep comparison')}</FormLabel>
              <FormDescription>
                {t(
                  'Needs an official reference first (an official key or OpenRouter) and costs more than quick checks; you can turn it on only for important models.'
                )}
              </FormDescription>
            </div>
            <FormControl>
              <Switch checked={field.value} onCheckedChange={field.onChange} />
            </FormControl>
          </FormItem>
        )}
      />
    </>
  )
}

/**
 * The deep comparison schedule of a name: relay flag, audit frequency and
 * protocol override. Shown only while deep comparison is on.
 */
export function TargetScheduleFields(props: TargetScheduleFieldsProps) {
  const { t } = useTranslation()
  const form = props.form
  const name = form.watch('name')
  const geminiAllowed = geminiNameValid(name)

  return (
    <>
      <FormField
        control={form.control}
        name='relay'
        render={({ field }) => (
          <FormItem className='flex flex-row items-center gap-2'>
            <FormControl>
              <Checkbox
                checked={field.value}
                onCheckedChange={field.onChange}
              />
            </FormControl>
            <FormLabel className='font-normal'>
              {t('Served through relays that add their own prompts')}
            </FormLabel>
          </FormItem>
        )}
      />
      <div className='grid gap-4 sm:grid-cols-2'>
        <FormField
          control={form.control}
          name='auditsPerDay'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Audits per day')}</FormLabel>
              <FormControl>
                <NumberInput
                  name={field.name}
                  ref={field.ref}
                  onBlur={field.onBlur}
                  value={field.value}
                  onValueChange={field.onChange}
                  min={0}
                  max={48}
                  step={1}
                />
              </FormControl>
              <FormDescription>{t('0 uses the setting')}</FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='auditIntervalDays'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Audit every N days')}</FormLabel>
              <FormControl>
                <NumberInput
                  name={field.name}
                  ref={field.ref}
                  onBlur={field.onBlur}
                  value={field.value}
                  onValueChange={field.onChange}
                  min={0}
                  max={30}
                  step={1}
                />
              </FormControl>
              <FormDescription>{t('0 uses the setting')}</FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
      </div>
      <FormField
        control={form.control}
        name='auditProtocol'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('Audit protocol')}</FormLabel>
            <FormControl>
              <NativeSelect
                className='w-full'
                name={field.name}
                ref={field.ref}
                onBlur={field.onBlur}
                value={field.value}
                onChange={(event) => field.onChange(event.target.value)}
              >
                <NativeSelectOption value=''>{t('Default')}</NativeSelectOption>
                {AUDIT_PROTOCOLS.map((protocol) => (
                  <NativeSelectOption
                    key={protocol}
                    value={protocol}
                    disabled={protocol === 'gemini' && !geminiAllowed}
                  >
                    {protocol}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </FormControl>
            {!geminiAllowed && name !== '' && (
              <FormDescription>
                {t('This name cannot be sent on the Gemini path.')}
              </FormDescription>
            )}
            <FormMessage />
          </FormItem>
        )}
      />
    </>
  )
}
