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
import type { FormEvent } from 'react'
import { useWatch, type Control } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import {
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'

import {
  isWholeNumberUpTo,
  MAX_RATE_LIMIT_COUNT,
  MAX_RATE_LIMIT_MINUTES,
  type ApiKeyFormValues,
} from '../lib'

/** The owner's own request limit on an API key: so many requests in so long. */
export function ApiKeyRateLimitFields(props: {
  control: Control<ApiKeyFormValues>
}) {
  const { t } = useTranslation()
  const [count, minutes] = useWatch({
    control: props.control,
    name: ['rate_limit_count', 'rate_limit_minutes'],
  })
  const valid =
    isWholeNumberUpTo(count, MAX_RATE_LIMIT_COUNT) &&
    isWholeNumberUpTo(minutes, MAX_RATE_LIMIT_MINUTES)
  const fields = [
    {
      name: 'rate_limit_count',
      label: t('Rate limit (requests)'),
      max: MAX_RATE_LIMIT_COUNT,
      placeholder: t('Unlimited'),
    },
    {
      name: 'rate_limit_minutes',
      label: t('Within (minutes)'),
      max: MAX_RATE_LIMIT_MINUTES,
      placeholder: undefined,
    },
  ] as const
  return (
    <div className='grid gap-2'>
      <div className='grid grid-cols-2 items-start gap-3'>
        {fields.map((item) => (
          <FormField
            key={item.name}
            control={props.control}
            name={item.name}
            // Without requests the minutes do not matter: clear their error.
            rules={{ deps: ['rate_limit_minutes'] }}
            render={({ field }) => {
              const change = (event: FormEvent<HTMLInputElement>) => {
                const { validity, valueAsNumber } = event.currentTarget
                const empty = Number.isNaN(valueAsNumber) && !validity.badInput
                field.onChange(empty ? '' : valueAsNumber)
              }
              return (
                <FormItem>
                  <FormLabel>{item.label}</FormLabel>
                  <FormControl>
                    <Input
                      type='number'
                      inputMode='numeric'
                      min={0}
                      max={item.max}
                      step={1}
                      placeholder={item.placeholder}
                      value={Number.isNaN(field.value) ? '' : field.value}
                      onChange={change}
                      // React skips onChange for text that is unreadable from
                      // the first character ("-"): the value stays ''.
                      onInput={change}
                      name={field.name}
                      onBlur={field.onBlur}
                      ref={field.ref}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )
            }}
          />
        ))}
      </div>
      <p className='text-muted-foreground text-sm' aria-live='polite'>
        {valid
          ? t(
              'This API key can make at most {{max}} request(s) in any {{minutes}} minute(s), including failed ones. More are refused with error 429. Checking models, balance and task results does not count.',
              { max: count, minutes }
            )
          : t('Leave empty for no limit.')}
      </p>
    </div>
  )
}
