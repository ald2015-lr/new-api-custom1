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
import type { TFunction } from 'i18next'
import { useEffect, useId, useMemo, useRef } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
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
import { Textarea } from '@/components/ui/textarea'
import { toIntlLocale } from '@/i18n/languages'
import { BANNER_NOTICE_MAX_LENGTH } from '@/lib/banner-notice'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import { SettingsSwitchField } from '../components/settings-form-layout'
import { useSettingsPageReadOnly } from '../components/settings-page-context'
import { useUpdateOption } from '../hooks/use-update-option'
import type { UpdateOptionRequest } from '../types'

function createBannerNoticeSchema(t: TFunction) {
  return z
    .object({
      enabled: z.boolean(),
      content: z.string().max(
        BANNER_NOTICE_MAX_LENGTH,
        t('The banner notice cannot exceed {{max}} characters', {
          max: BANNER_NOTICE_MAX_LENGTH,
        })
      ),
    })
    .refine((values) => !values.enabled || values.content.trim() !== '', {
      path: ['content'],
      message: 'Enter the text of the banner, or turn the banner off',
    })
}

type BannerNoticeFormValues = z.infer<
  ReturnType<typeof createBannerNoticeSchema>
>

/** The saved banner notice settings. */
export type BannerNoticeSettings = { enabled: boolean; content: string }

/** The "Banner notice" block of the System Notice settings, saved on its own. */
export function BannerNoticeForm(props: BannerNoticeSettings) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const id = useId()
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const schema = useMemo(() => createBannerNoticeSchema(t), [t])
  const form = useForm<BannerNoticeFormValues>({
    resolver: zodResolver(schema),
    defaultValues: { enabled: props.enabled, content: props.content },
  })
  const { isSubmitting } = form.formState
  const length = useWatch({ control: form.control, name: 'content' }).length

  // The settings are refetched after each request of a save, and the first
  // answer still has one old value: it must not undo what is being saved.
  const savingRef = useRef(false)
  useEffect(() => {
    if (savingRef.current) return
    form.reset({ enabled: props.enabled, content: props.content })
  }, [props.enabled, props.content, form])

  const onSubmit = async (values: BannerNoticeFormValues) => {
    const content = values.content.trim()
    const updates: UpdateOptionRequest[] = []
    if (content !== props.content) {
      updates.push({ key: 'console_setting.banner_content', value: content })
    }
    if (values.enabled !== props.enabled) {
      updates.push({
        key: 'console_setting.banner_enabled',
        value: values.enabled,
      })
    }
    if (updates.length === 0) {
      toast.info(t('No changes to save'))
      return
    }
    // The text goes first when the banner is turned on and last when it is
    // turned off, so visitors never see the half-saved state.
    if (!values.enabled) updates.reverse()
    savingRef.current = true
    try {
      for (const update of updates) await updateOption.mutateAsync(update)
      form.reset({ enabled: values.enabled, content })
    } catch {
      /* useUpdateOption reports the failure. */
    } finally {
      savingRef.current = false
    }
  }

  return (
    <Form {...form}>
      <form
        onSubmit={form.handleSubmit(onSubmit)}
        noValidate
        aria-labelledby={`${id}-title`}
        className='flex min-w-0 flex-col gap-3'
      >
        <h4 id={`${id}-title`} className='font-medium'>
          {t('Banner notice')}
        </h4>
        <FormField
          control={form.control}
          name='enabled'
          render={({ field }) => (
            <SettingsSwitchField
              controlId={`${id}-enabled`}
              checked={field.value}
              onCheckedChange={field.onChange}
              disabled={readOnly}
              label={t('Show the banner')}
              description={t(
                'Under the top bar of every page, for signed-in users and visitors alike. It has no close button.'
              )}
            />
          )}
        />
        <FormField
          control={form.control}
          name='content'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Banner text')}</FormLabel>
              <FormControl>
                <Textarea
                  rows={3}
                  readOnly={readOnly}
                  placeholder={t(
                    'Planned maintenance on Friday at 22:00 UTC...'
                  )}
                  {...field}
                />
              </FormControl>
              <div className='flex items-start justify-between gap-3'>
                <FormDescription>
                  {t(
                    'Plain text. Line breaks are kept, and addresses that start with http:// or https:// become links.'
                  )}
                </FormDescription>
                <span
                  className={cn(
                    'text-muted-foreground shrink-0 text-xs tabular-nums',
                    length > BANNER_NOTICE_MAX_LENGTH && 'text-destructive'
                  )}
                >
                  {formatNumber(length, locale)} /{' '}
                  {formatNumber(BANNER_NOTICE_MAX_LENGTH, locale)}
                </span>
              </div>
              <FormMessage />
            </FormItem>
          )}
        />
        <div>
          <Button type='submit' disabled={readOnly || isSubmitting}>
            {t('Save banner')}
          </Button>
        </div>
      </form>
    </Form>
  )
}
