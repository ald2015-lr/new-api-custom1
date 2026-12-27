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
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'

import {
  SettingsFormGrid,
  SettingsSwitchContent,
  SettingsSwitchItem,
} from '../components/settings-form-layout'
import { safeNumberFieldProps } from '../utils/numeric-field'

export const MAX_USER_IP_RECORD_DAYS = 365

/** Whether the addresses of all API calls are recorded, for root's eyes only. */
export function UserIpRecordFields() {
  const { t } = useTranslation()
  const form = useFormContext<{
    UserIpRecordEnabled: boolean
    UserIpRecordDays: number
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
          {t('API call addresses')}
        </h4>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Helps to see whether an API key was stolen. Look at them in the usage logs, or in the menu of a user under Users.'
          )}
        </p>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Only root sees the addresses; users and other administrators do not. Exception: users who show the addresses in their own logs.'
          )}
        </p>
        <p className='text-muted-foreground text-sm'>
          {t(
            'Please mention in the privacy policy of your site that IP addresses are recorded for security.'
          )}
        </p>
      </div>
      <SettingsFormGrid>
        <FormField
          control={form.control}
          name='UserIpRecordEnabled'
          render={({ field }) => (
            <SettingsSwitchItem>
              <SettingsSwitchContent>
                <FormLabel>
                  {t('Record the IP address of every API call')}
                </FormLabel>
                <FormDescription>
                  {t(
                    'Counts from the moment it is on. Earlier logs have no address.'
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
          name='UserIpRecordDays'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Keep the address list for (days)')}</FormLabel>
              <FormControl>
                <Input
                  type='number'
                  min={1}
                  max={MAX_USER_IP_RECORD_DAYS}
                  step={1}
                  {...safeNumberFieldProps(field)}
                />
              </FormControl>
              <FormDescription>
                {t(
                  'Older entries of the list are deleted every day. The addresses in the usage logs stay as long as the logs.'
                )}
              </FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
      </SettingsFormGrid>
    </div>
  )
}
