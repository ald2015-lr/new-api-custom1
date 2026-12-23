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
import { useId } from 'react'
import { useFormContext } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import {
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { REJECT_CODES } from '@/features/usage-logs/constants'
import { getRejectReasonText } from '@/features/usage-logs/lib/format'

import { SettingsControlGroup } from '../components/settings-form-layout'
import type { RejectTextsFormValues } from './reject-texts'

/**
 * The texts users see in the usage logs for an answer without output, for each
 * reason a short title and an explanation. The placeholders are the default
 * texts, in the language of the page.
 */
export function RejectTextsFields() {
  const { t } = useTranslation()
  const form = useFormContext<{
    log_setting: { reject_texts: RejectTextsFormValues }
  }>()
  const titleId = useId()

  return (
    <div
      role='group'
      aria-labelledby={titleId}
      className='flex min-w-0 flex-col gap-4'
    >
      <div className='space-y-1'>
        <h4 id={titleId} className='font-medium'>
          {t('Messages users see when there is no output')}
        </h4>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Leave a field empty to use the default text shown in gray. What you enter is shown to all users as written, in every language. The short title (up to 20 characters) appears in the log list and exported files, the explanation (up to 500 characters) in the log details.'
          )}
        </p>
        <p className='text-muted-foreground text-sm'>
          {t(
            'On a computer, the log list has room for about 14 Chinese characters of the short title. A longer one is cut off there and shown in full when you point at it.'
          )}
        </p>
      </div>
      <div className='grid min-w-0 gap-4 lg:grid-cols-2'>
        {REJECT_CODES.map((code) => {
          const defaults = getRejectReasonText({ reject_code: code }, t)
          return (
            <SettingsControlGroup
              key={code}
              role='group'
              aria-labelledby={`${titleId}-${code}`}
            >
              <h5 id={`${titleId}-${code}`} className='text-sm font-medium'>
                {defaults?.label}
              </h5>
              <FormField
                control={form.control}
                name={`log_setting.reject_texts.${code}.label`}
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Short title')}</FormLabel>
                    <FormControl>
                      <Input placeholder={defaults?.label} {...field} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
              <FormField
                control={form.control}
                name={`log_setting.reject_texts.${code}.explanation`}
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Explanation')}</FormLabel>
                    <FormControl>
                      <Textarea
                        placeholder={defaults?.explanation}
                        {...field}
                      />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
            </SettingsControlGroup>
          )
        })}
      </div>
    </div>
  )
}
