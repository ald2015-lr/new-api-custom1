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
import { useEffect } from 'react'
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
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { MAX_REGISTRATION_USD } from '../constants'
import { NumberInput } from './number-input'

const registrationInputsSchema = z.object({
  namesCount: z
    .number('Enter a whole number of at least 1')
    .int('Enter a whole number of at least 1')
    .min(1, 'Enter a whole number of at least 1'),
  maxUsd: z
    .number('Enter an amount above 0 and at most 10,000')
    .gt(0, 'Enter an amount above 0 and at most 10,000')
    .max(MAX_REGISTRATION_USD, 'Enter an amount above 0 and at most 10,000'),
  // NaN: left empty, the method's KBF target applies.
  kbfTargetItems: z.union([
    z.nan(),
    z
      .number('Enter a whole number of at least 1')
      .int('Enter a whole number of at least 1')
      .min(1, 'Enter a whole number of at least 1'),
  ]),
})

export type RegistrationInputs = z.infer<typeof registrationInputsSchema>

type RegistrationOptionsFormProps = {
  value: RegistrationInputs
  /** The FC questions the names count gives, shown read-only. */
  fcQuestions: number
  /** Called with every valid change; each one plans again. */
  onChange: (value: RegistrationInputs) => void
}

/** The options of a registration plan. */
export function RegistrationOptionsForm(props: RegistrationOptionsFormProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const form = useForm<RegistrationInputs>({
    resolver: zodResolver(registrationInputsSchema),
    mode: 'onChange',
    defaultValues: props.value,
  })
  const onChange = props.onChange

  useEffect(() => {
    const subscription = form.watch((values) => {
      const parsed = registrationInputsSchema.safeParse(values)
      if (parsed.success) onChange(parsed.data)
    })
    return () => subscription.unsubscribe()
  }, [form, onChange])

  // "Raise the cap" sets the cap from outside the form.
  const maxUsd = props.value.maxUsd
  useEffect(() => {
    if (form.getValues('maxUsd') !== maxUsd) {
      form.setValue('maxUsd', maxUsd, { shouldValidate: true })
    }
  }, [form, maxUsd])

  const fields = [
    {
      name: 'namesCount',
      labelKey: 'How many site names will use this model?',
      step: 1,
    },
    { name: 'maxUsd', labelKey: 'Spending cap (USD)', step: undefined },
    { name: 'kbfTargetItems', labelKey: 'KBF target items', step: 1 },
  ] as const

  return (
    <Form {...form}>
      <form
        noValidate
        className='grid gap-4 sm:grid-cols-3'
        onSubmit={(event) => event.preventDefault()}
      >
        {fields.map((entry) => (
          <FormField
            key={entry.name}
            control={form.control}
            name={entry.name}
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t(entry.labelKey)}</FormLabel>
                <FormControl>
                  <NumberInput
                    name={field.name}
                    ref={field.ref}
                    onBlur={field.onBlur}
                    value={field.value}
                    onValueChange={field.onChange}
                    min={entry.name === 'maxUsd' ? 0 : 1}
                    step={entry.step}
                  />
                </FormControl>
                {entry.name === 'namesCount' && (
                  <FormDescription>
                    {t('FC questions')}:{' '}
                    {formatNumber(props.fcQuestions, locale)}
                  </FormDescription>
                )}
                <FormMessage />
              </FormItem>
            )}
          />
        ))}
      </form>
    </Form>
  )
}
