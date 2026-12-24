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
import type { Control } from 'react-hook-form'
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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { formatQuota } from '@/lib/format'

import { clearableNumberChange } from '../utils/numeric-field'
import type { QuotaFormValues } from './quota-settings-section'

/** The inviter's share of what the users they invited recharge, and its cap. */
export function InviteCommissionFields(props: {
  control: Control<QuotaFormValues>
}) {
  const { t } = useTranslation()
  const scopes = [
    { value: 'recharge', label: t('Each recharge') },
    { value: 'invitee', label: t('All commissions from one invited user') },
    { value: 'inviter', label: t('All commissions of one inviter') },
  ]
  return (
    <>
      <FormField
        control={props.control}
        name='InviteCommissionPercent'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('Recharge commission rate (%)')}</FormLabel>
            <FormControl>
              <Input
                type='number'
                min={0}
                max={100}
                step={0.01}
                value={field.value ?? ''}
                onChange={clearableNumberChange(field.onChange)}
                name={field.name}
                onBlur={field.onBlur}
                ref={field.ref}
              />
            </FormControl>
            <FormDescription>
              {t(
                'Each time an invited user tops up, pays for a subscription or uses a redemption code, the inviter gets this share as invitation balance, which never expires; 0 = off. Subscriptions bought with the balance do not count.'
              )}
            </FormDescription>
            <FormMessage />
          </FormItem>
        )}
      />

      <FormField
        control={props.control}
        name='InviteCommissionCapQuota'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('Recharge commission cap')}</FormLabel>
            <FormControl>
              <Input
                type='number'
                min={0}
                step={1}
                value={field.value ?? ''}
                onChange={clearableNumberChange(field.onChange)}
                name={field.name}
                onBlur={field.onBlur}
                ref={field.ref}
              />
            </FormControl>
            <FormDescription>
              {t('0 = no cap ({{formattedQuota}})', {
                formattedQuota: formatQuota(Number(field.value) || 0),
              })}
            </FormDescription>
            <FormMessage />
          </FormItem>
        )}
      />

      <FormField
        control={props.control}
        name='InviteCommissionCapScope'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('The cap limits')}</FormLabel>
            <Select
              items={scopes}
              value={field.value}
              onValueChange={field.onChange}
            >
              <FormControl>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
              </FormControl>
              <SelectContent alignItemWithTrigger={false}>
                <SelectGroup>
                  {scopes.map((scope) => (
                    <SelectItem key={scope.value} value={scope.value}>
                      {scope.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            <FormMessage />
          </FormItem>
        )}
      />
    </>
  )
}
