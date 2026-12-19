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
import {
  useCallback,
  useRef,
  useState,
  type ClipboardEvent,
  type DragEvent,
} from 'react'
import type {
  FieldPathByValue,
  FieldValues,
  PathValue,
  RefCallBack,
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

/** The image files among pasted or dropped files. */
function imageFilesOf(files: FileList | null | undefined): File[] {
  return [...(files ?? [])].filter((file) => file.type.startsWith('image/'))
}

/** The image tools of a notice or announcement editor. */
export type NoticeImageUploads = {
  /** An upload started since the last `discardPending` is still running. */
  uploading: boolean
  /** Without option:write nothing is uploaded. */
  readOnly: boolean
  /** Uploads the files one after another, inserting each at the cursor. */
  uploadImages: (files: File[]) => void
  /**
   * Drops the uploads still running, so their images are never inserted:
   * for an editor whose form will hold another text next (a dialog that
   * closes).
   */
  discardPending: () => void
  /**
   * Props for the editor's textarea, spread after the field's: its ref
   * merged with the field's (the cursor says where an image goes), and
   * paste and drop uploads.
   */
  textareaProps: (fieldRef: RefCallBack) => {
    ref: RefCallBack
    onPaste: (event: ClipboardEvent<HTMLTextAreaElement>) => void
    onDrop: (event: DragEvent<HTMLTextAreaElement>) => void
  }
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
  readOnly: boolean
): NoticeImageUploads {
  const { t } = useTranslation()
  const uploadImage = useUploadNoticeImage()
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)
  const queueRef = useRef(Promise.resolve())
  // Bumped by discardPending; uploads started before it are not inserted.
  const sessionRef = useRef(0)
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
    if (readOnly || files.length === 0) return
    const session = sessionRef.current
    setPending((count) => count + files.length)
    queueRef.current = queueRef.current.then(async () => {
      for (const file of files) {
        // Discarded: the rest of these files are not uploaded at all.
        if (sessionRef.current !== session) return
        try {
          const uploaded = await uploadImage.mutateAsync(
            await prepareNoticeImage(file)
          )
          if (sessionRef.current === session) {
            insertImage(uploaded.url, file.name)
          }
        } catch (error) {
          if (sessionRef.current !== session) {
            // Nobody waits for this image any more.
          } else if (error instanceof NoticeImageError) {
            toast.error(t(error.messageKey, error.params))
          } else {
            handleServerError(error, t('Failed to upload image'))
          }
        } finally {
          if (sessionRef.current === session) {
            setPending((count) => count - 1)
          }
        }
      }
    })
  }

  const discardPending = useCallback(() => {
    sessionRef.current += 1
    setPending(0)
  }, [])

  const uploadPastedOrDropped = (
    files: FileList | null | undefined,
    event: { preventDefault: () => void }
  ) => {
    const imageFiles = imageFilesOf(files)
    if (imageFiles.length === 0) return
    // Pasted or dropped image files never open in the tab, even read-only.
    event.preventDefault()
    uploadImages(imageFiles)
  }

  return {
    uploading: pending > 0,
    readOnly,
    uploadImages,
    discardPending,
    textareaProps: (fieldRef) => ({
      ref: (node: HTMLTextAreaElement | null) => {
        fieldRef(node)
        textareaRef.current = node
      },
      onPaste: (event) =>
        uploadPastedOrDropped(event.clipboardData?.files, event),
      onDrop: (event) =>
        uploadPastedOrDropped(event.dataTransfer?.files, event),
    }),
  }
}
