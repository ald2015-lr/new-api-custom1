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
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StatusBadge } from '@/components/status-badge'
import { NOTICE_POPUP_LOCK_SECONDS } from '@/features/notice-popup/constants'

import { usePublishAnnouncementPopup } from '../hooks/use-update-option'
import type { Announcement } from './utils'

/** The forced popup as the announcements page needs it. */
export type AnnouncementPopupState = {
  enabled: boolean
  /** 0 when no popup was ever published. */
  revision: number
  /** 'announcement' when the live popup was published from an announcement. */
  source: string
  /** The announcement text as it was when published. */
  content: string
  /** The effective id of the announcement it was published from. */
  announcementId: number
}

/**
 * Marks the announcement the live popup shows. `outdated` says that it was
 * edited since, so the popup still shows the published text.
 */
export function AnnouncementPopupBadge(props: { outdated: boolean }) {
  const { t } = useTranslation()
  return (
    <div className='flex flex-col items-start gap-1'>
      <StatusBadge label={t('In popup')} variant='info' copyable={false} />
      {props.outdated ? (
        <p className='text-muted-foreground text-xs whitespace-normal'>
          {t(
            'The popup shows this announcement as it was when published. Publish it again to update the popup.'
          )}
        </p>
      ) : null}
    </div>
  )
}

type PublishAnnouncementDialogProps = {
  /** The saved announcement to publish; null keeps the dialog closed. */
  announcement: Announcement | null
  onClose: () => void
}

/** Confirms publishing a saved announcement as the popup, then publishes it. */
export function PublishAnnouncementDialog(
  props: PublishAnnouncementDialogProps
) {
  const { t } = useTranslation()
  const publish = usePublishAnnouncementPopup()

  const handlePublish = async () => {
    if (!props.announcement) return
    try {
      await publish.mutateAsync({
        id: props.announcement.id,
        content: props.announcement.content,
      })
    } catch {
      // usePublishAnnouncementPopup reports the failure; the confirmation
      // stays open so the publish can be retried.
      return
    }
    props.onClose()
    toast.success(t('Popup published'))
  }

  return (
    <ConfirmDialog
      open={props.announcement !== null}
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={t('Publish this announcement as a popup?')}
      desc={t(
        'Everyone who opens the site will see it once, including people who closed an earlier popup. It can be closed after {{seconds}} seconds.',
        { seconds: NOTICE_POPUP_LOCK_SECONDS }
      )}
      confirmText={t('Publish as popup')}
      isLoading={publish.isPending}
      handleConfirm={() => void handlePublish()}
    />
  )
}
