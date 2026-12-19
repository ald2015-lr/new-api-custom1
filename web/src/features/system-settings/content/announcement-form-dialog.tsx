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
import { useWatch, type UseFormReturn } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { DateTimePicker } from '@/components/datetime-picker'
import { Dialog } from '@/components/dialog'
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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { NOTICE_IMAGE_MAX_BYTES } from '@/features/notice-popup/constants'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import { InsertImageButton } from '../components/insert-image-button'
import { useSettingsPageReadOnly } from '../components/settings-page-context'
import { useNoticeImageUploads } from '../hooks/use-notice-image-uploads'
import { ANNOUNCEMENT_TYPE_OPTIONS, type AnnouncementFormValues } from './utils'

const ANNOUNCEMENT_FORM_ID = 'announcement-form'

type AnnouncementFormDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** Reset by the caller before it opens the dialog. */
  form: UseFormReturn<AnnouncementFormValues>
  editing: boolean
  /** The saved maximum characters per announcement. */
  maxLength: number
  onSubmit: (values: AnnouncementFormValues) => void
}

/** Adds or edits one announcement of the list, images included. */
export function AnnouncementFormDialog(props: AnnouncementFormDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  // Without option:write nothing can be saved, so images are not uploaded.
  const readOnly = useSettingsPageReadOnly()
  const images = useNoticeImageUploads(props.form, 'content', readOnly)
  const content = useWatch({ control: props.form.control, name: 'content' })
  const length = content?.length ?? 0

  // The form is reset for the next announcement after a close, so images
  // still uploading are dropped rather than inserted into that one.
  const handleOpenChange = (open: boolean) => {
    if (!open) images.discardPending()
    props.onOpenChange(open)
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={handleOpenChange}
      title={props.editing ? t('Edit Announcement') : t('Add Announcement')}
      description={t('Create or update system announcements for the dashboard')}
      contentClassName='max-w-2xl'
      contentHeight='auto'
      bodyClassName='space-y-4'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => handleOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          {/* An entry saved mid-upload would miss its image. */}
          <Button
            type='submit'
            form={ANNOUNCEMENT_FORM_ID}
            disabled={images.uploading}
          >
            {props.editing ? t('Update') : t('Add')}
          </Button>
        </>
      }
    >
      <Form {...props.form}>
        <form
          id={ANNOUNCEMENT_FORM_ID}
          onSubmit={props.form.handleSubmit((values) => {
            if (images.uploading) return
            props.onSubmit(values)
          })}
          className='space-y-4'
        >
          <FormField
            control={props.form.control}
            name='content'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Content')}</FormLabel>
                <div className='flex flex-wrap gap-2'>
                  <InsertImageButton uploads={images} />
                </div>
                <FormControl>
                  <Textarea
                    placeholder={t(
                      'Enter announcement content (supports Markdown/HTML)'
                    )}
                    rows={6}
                    {...field}
                    {...images.textareaProps(field.ref)}
                  />
                </FormControl>
                <div className='flex items-start justify-between gap-3'>
                  <FormDescription>
                    <span className='block'>
                      {t(
                        'Maximum {{max}} characters. Supports Markdown and HTML.',
                        { max: formatNumber(props.maxLength, locale) }
                      )}
                    </span>
                    <span className='block'>
                      {t(
                        'Paste, drop or insert images (PNG, JPEG, GIF or WebP, up to {{size}} MB). Each image link counts toward the limit.',
                        { size: NOTICE_IMAGE_MAX_BYTES / (1024 * 1024) }
                      )}
                    </span>
                  </FormDescription>
                  <span
                    className={cn(
                      'text-muted-foreground shrink-0 text-xs tabular-nums',
                      length > props.maxLength && 'text-destructive'
                    )}
                  >
                    {formatNumber(length, locale)} /{' '}
                    {formatNumber(props.maxLength, locale)}
                  </span>
                </div>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={props.form.control}
            name='publishDate'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Publish Date')}</FormLabel>
                <FormControl>
                  <DateTimePicker
                    value={field.value ? new Date(field.value) : undefined}
                    onChange={(date) =>
                      field.onChange(date ? date.toISOString() : '')
                    }
                    placeholder={t('Select publish date')}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Date and time when this announcement should be displayed'
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={props.form.control}
            name='type'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Type')}</FormLabel>
                <Select
                  items={ANNOUNCEMENT_TYPE_OPTIONS.map((option) => ({
                    value: option.value,
                    label: (
                      <div className='flex items-center gap-2'>
                        <div
                          className={`h-3 w-3 rounded-full ${option.color}`}
                        />
                        {option.label}
                      </div>
                    ),
                  }))}
                  onValueChange={field.onChange}
                  value={field.value}
                >
                  <FormControl>
                    <SelectTrigger>
                      <SelectValue
                        placeholder={t('Select announcement type')}
                      />
                    </SelectTrigger>
                  </FormControl>
                  <SelectContent alignItemWithTrigger={false}>
                    <SelectGroup>
                      {ANNOUNCEMENT_TYPE_OPTIONS.map((option) => (
                        <SelectItem key={option.value} value={option.value}>
                          <div className='flex items-center gap-2'>
                            <div
                              className={`h-3 w-3 rounded-full ${option.color}`}
                            />
                            {option.label}
                          </div>
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={props.form.control}
            name='extra'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Extra Notes (Optional)')}</FormLabel>
                <FormControl>
                  <Input placeholder={t('Additional information')} {...field} />
                </FormControl>
                <FormDescription>
                  {t('Optional supplementary information (max 100 characters)')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        </form>
      </Form>
    </Dialog>
  )
}
