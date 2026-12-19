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
import { ImagePlus } from 'lucide-react'
import { useRef } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { NOTICE_IMAGE_ACCEPT } from '@/features/notice-popup/constants'

import type { NoticeImageUploads } from '../hooks/use-notice-image-uploads'

type InsertImageButtonProps = {
  uploads: NoticeImageUploads
}

/**
 * The Insert image button of a notice or announcement editor: picks image
 * files and uploads them with the editor's useNoticeImageUploads. Disabled
 * read-only and while images upload.
 */
export function InsertImageButton(props: InsertImageButtonProps) {
  const { t } = useTranslation()
  const fileInputRef = useRef<HTMLInputElement>(null)

  return (
    <>
      <Button
        type='button'
        variant='outline'
        size='sm'
        disabled={props.uploads.readOnly || props.uploads.uploading}
        onClick={() => fileInputRef.current?.click()}
      >
        <ImagePlus data-icon='inline-start' aria-hidden='true' />
        {props.uploads.uploading ? t('Uploading...') : t('Insert image')}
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
          // Lets the same file be chosen again.
          event.target.value = ''
          props.uploads.uploadImages(files)
        }}
      />
    </>
  )
}
