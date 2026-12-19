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
import { Eye, ImagePlus } from 'lucide-react'
import { useEffect, useRef, useState, type ClipboardEvent } from 'react'
import { useForm, useWatch } from 'react-hook-form'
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
import { Separator } from '@/components/ui/separator'
import { Textarea } from '@/components/ui/textarea'
import { NoticePopupDialog } from '@/features/notice-popup/components/notice-popup-dialog'
import {
  NOTICE_IMAGE_ACCEPT,
  NOTICE_IMAGE_MAX_BYTES,
} from '@/features/notice-popup/constants'

import { SettingsForm } from '../components/settings-form-layout'
import {
  SettingsPageFormActions,
  useSettingsPageReadOnly,
} from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useNoticeImageUploads } from '../hooks/use-notice-image-uploads'
import { useUpdateOption } from '../hooks/use-update-option'
import {
  NoticePopupControls,
  type NoticePopupSettings,
} from './notice-popup-controls'

const noticeSchema = z.object({
  Notice: z.string().optional(),
})

type NoticeFormValues = z.infer<typeof noticeSchema>

type NoticeSectionProps = {
  defaultValue: string
  popup: NoticePopupSettings
}

type NoticePreview = { key: number; content: string; publishedAt: number }

function imageFiles(files: FileList | null | undefined): File[] {
  return [...(files ?? [])].filter((file) => file.type.startsWith('image/'))
}

export function NoticeSection(props: NoticeSectionProps) {
  const { t } = useTranslation()
  // Without option:write the notice can be read and previewed, not saved,
  // published or given images.
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const [preview, setPreview] = useState<NoticePreview | null>(null)
  const form = useForm<NoticeFormValues>({
    resolver: zodResolver(noticeSchema),
    defaultValues: { Notice: props.defaultValue ?? '' },
  })
  const images = useNoticeImageUploads(form, textareaRef)
  const notice = useWatch({ control: form.control, name: 'Notice' }) ?? ''
  const noticeBlank = notice.trim() === ''

  useEffect(() => {
    form.reset({ Notice: props.defaultValue ?? '' })
  }, [props.defaultValue, form])

  const onSubmit = async (values: NoticeFormValues) => {
    const normalized = values.Notice ?? ''
    if (normalized === (props.defaultValue ?? '')) {
      return
    }
    await updateOption.mutateAsync({ key: 'Notice', value: normalized })
  }

  const handlePaste = (event: ClipboardEvent<HTMLTextAreaElement>) => {
    const files = imageFiles(event.clipboardData?.files)
    if (files.length === 0) return
    event.preventDefault()
    if (readOnly) return
    images.uploadImages(files)
  }

  return (
    <SettingsSection title={t('System Notice')}>
      <Form {...form}>
        <SettingsForm onSubmit={form.handleSubmit(onSubmit)}>
          <SettingsPageFormActions
            onSave={form.handleSubmit(onSubmit)}
            isSaving={updateOption.isPending}
            saveLabel='Save notice'
          />
          <FormField
            control={form.control}
            name='Notice'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Announcement content')}</FormLabel>
                <div className='flex flex-wrap gap-2'>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    disabled={readOnly || images.uploading}
                    onClick={() => fileInputRef.current?.click()}
                  >
                    <ImagePlus data-icon='inline-start' aria-hidden='true' />
                    {images.uploading ? t('Uploading...') : t('Insert image')}
                  </Button>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    disabled={noticeBlank}
                    onClick={() =>
                      setPreview({
                        key: Date.now(),
                        content: form.getValues('Notice') ?? '',
                        publishedAt: Math.floor(Date.now() / 1000),
                      })
                    }
                  >
                    <Eye data-icon='inline-start' aria-hidden='true' />
                    {t('Preview popup')}
                  </Button>
                  <input
                    ref={fileInputRef}
                    type='file'
                    accept={NOTICE_IMAGE_ACCEPT}
                    multiple
                    hidden
                    aria-label={t('Insert image')}
                    onChange={(event) => {
                      const files = [...(event.target.files ?? [])]
                      event.target.value = ''
                      images.uploadImages(files)
                    }}
                  />
                </div>
                <FormControl>
                  <Textarea
                    rows={12}
                    placeholder={t(
                      'Planned maintenance on Friday at 22:00 UTC...'
                    )}
                    {...field}
                    ref={(node) => {
                      field.ref(node)
                      textareaRef.current = node
                    }}
                    onPaste={handlePaste}
                    onDrop={(event) => {
                      const files = imageFiles(event.dataTransfer?.files)
                      if (files.length === 0) return
                      // Dropped files never open in the tab, even read-only.
                      event.preventDefault()
                      if (readOnly) return
                      images.uploadImages(files)
                    }}
                  />
                </FormControl>
                <FormDescription>
                  {t(
                    'Supports Markdown and HTML. Paste, drop or insert images (PNG, JPEG, GIF or WebP, up to {{size}} MB; larger screenshots are compressed).',
                    { size: NOTICE_IMAGE_MAX_BYTES / (1024 * 1024) }
                  )}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        </SettingsForm>
      </Form>
      <Separator />
      <NoticePopupControls
        popup={props.popup}
        noticeBlank={noticeBlank}
        getNotice={() => form.getValues('Notice') ?? ''}
        onPublished={(published) => form.reset({ Notice: published })}
      />
      {preview ? (
        <NoticePopupDialog
          key={preview.key}
          open
          preview
          content={preview.content}
          publishedAt={preview.publishedAt}
          onAcknowledge={() => setPreview(null)}
        />
      ) : null}
    </SettingsSection>
  )
}
