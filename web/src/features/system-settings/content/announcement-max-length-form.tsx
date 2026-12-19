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
import { useForm, type Resolver } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { Button } from '@/components/ui/button'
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

import { useSettingsPageReadOnly } from '../components/settings-page-context'
import { useUpdateOption } from '../hooks/use-update-option'
import {
  integerRangeSchema,
  safeNumberFieldProps,
} from '../utils/numeric-field'
import {
  ANNOUNCEMENT_MAX_LENGTH_MAX,
  ANNOUNCEMENT_MAX_LENGTH_MIN,
} from './utils'

const maxLengthSchema = z.object({
  maxLength: integerRangeSchema(
    ANNOUNCEMENT_MAX_LENGTH_MIN,
    ANNOUNCEMENT_MAX_LENGTH_MAX,
    'Maximum characters per announcement must be an integer between 1 and 20000'
  ),
})

type MaxLengthFormValues = { maxLength: number }

type AnnouncementMaxLengthFormProps = {
  /** The saved limit the announcement editor applies. */
  maxLength: number
}

/**
 * Saves the maximum characters per announcement on its own. The editor's
 * limit follows only once the server accepted the value.
 */
export function AnnouncementMaxLengthForm(
  props: AnnouncementMaxLengthFormProps
) {
  const { t } = useTranslation()
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const form = useForm<MaxLengthFormValues>({
    resolver: zodResolver(maxLengthSchema) as Resolver<
      MaxLengthFormValues,
      unknown,
      MaxLengthFormValues
    >,
    defaultValues: { maxLength: props.maxLength },
  })

  useEffect(() => {
    form.reset({ maxLength: props.maxLength })
  }, [props.maxLength, form])

  const onSubmit = async (values: MaxLengthFormValues) => {
    try {
      await updateOption.mutateAsync({
        key: 'console_setting.announcement_max_length',
        value: values.maxLength,
      })
    } catch {
      // useUpdateOption reports the server's reason; the typed value stays
      // in the input without changing the editor's limit.
    }
  }

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(onSubmit)} noValidate>
        <FormField
          control={form.control}
          name='maxLength'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Maximum characters per announcement')}</FormLabel>
              <div className='flex flex-wrap items-center gap-2'>
                <FormControl>
                  <Input
                    type='number'
                    min={ANNOUNCEMENT_MAX_LENGTH_MIN}
                    max={ANNOUNCEMENT_MAX_LENGTH_MAX}
                    step={1}
                    className='w-32'
                    disabled={readOnly}
                    {...safeNumberFieldProps(field)}
                  />
                </FormControl>
                <Button
                  type='submit'
                  size='sm'
                  variant='outline'
                  disabled={readOnly || updateOption.isPending}
                >
                  {t('Save')}
                </Button>
              </div>
              <FormDescription>
                {t(
                  'From 1 to 20000. Default 2000. It cannot be set below the longest saved announcement.'
                )}
              </FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
      </form>
    </Form>
  )
}
