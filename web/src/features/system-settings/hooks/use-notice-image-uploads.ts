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
import { useRef, useState, type RefObject } from 'react'
import type {
  FieldPathByValue,
  FieldValues,
  PathValue,
  UseFormReturn,
} from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  NoticeImageError,
  prepareNoticeImage,
} from '@/features/notice-popup/lib/image-upload'
import { handleServerError } from '@/lib/handle-server-error'

import { useUploadNoticeImage } from './use-update-option'

/** The image files among pasted, dropped or chosen files. */
export function imageFilesOf(files: FileList | null | undefined): File[] {
  return [...(files ?? [])].filter((file) => file.type.startsWith('image/'))
}

/**
 * Uploads images for a notice or announcement editor one after another, in
 * the order they were added, and inserts each into the text field at the
 * cursor as an image that links to itself (tapping it on a phone opens it
 * full size).
 */
export function useNoticeImageUploads<TFieldValues extends FieldValues>(
  form: UseFormReturn<TFieldValues>,
  fieldName: FieldPathByValue<TFieldValues, string | undefined>,
  textareaRef: RefObject<HTMLTextAreaElement | null>
) {
  const { t } = useTranslation()
  const uploadImage = useUploadNoticeImage()
  const queueRef = useRef(Promise.resolve())
  const [pending, setPending] = useState(0)

  const insertImage = (url: string, fileName: string) => {
    const alt =
      fileName
        .replace(/\.[^.]*$/, '')
        .replaceAll(/[[\]()\r\n]/g, ' ')
        .trim() || 'image'
    const snippet = `\n[![${alt}](${url})](${url})\n`
    const value = (form.getValues(fieldName) as string | undefined) ?? ''
    const textarea = textareaRef.current
    const start = textarea?.selectionStart ?? value.length
    const end = textarea?.selectionEnd ?? value.length
    form.setValue(
      fieldName,
      (value.slice(0, start) + snippet + value.slice(end)) as PathValue<
        TFieldValues,
        typeof fieldName
      >,
      { shouldDirty: true }
    )
    const caret = start + snippet.length
    requestAnimationFrame(() => {
      textareaRef.current?.focus()
      textareaRef.current?.setSelectionRange(caret, caret)
    })
  }

  const uploadImages = (files: File[]) => {
    if (files.length === 0) return
    setPending((count) => count + files.length)
    queueRef.current = queueRef.current.then(async () => {
      for (const file of files) {
        try {
          const uploaded = await uploadImage.mutateAsync(
            await prepareNoticeImage(file)
          )
          insertImage(uploaded.url, file.name)
        } catch (error) {
          if (error instanceof NoticeImageError) {
            toast.error(t(error.messageKey, error.params))
          } else {
            handleServerError(error, t('Failed to upload image'))
          }
        } finally {
          setPending((count) => count - 1)
        }
      }
    })
  }

  return { uploading: pending > 0, uploadImages }
}
