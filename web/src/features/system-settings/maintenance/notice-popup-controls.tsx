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
import { useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { NOTICE_POPUP_LOCK_SECONDS } from '@/features/notice-popup/constants'
import { formatDateTimeObject } from '@/lib/time'

import { SettingsSwitchField } from '../components/settings-form-layout'
import { useSettingsPageReadOnly } from '../components/settings-page-context'
import {
  usePublishNoticePopup,
  useUpdateOption,
} from '../hooks/use-update-option'

export type NoticePopupSettings = {
  enabled: boolean
  /** 0 when the notice was never published as a popup. */
  revision: number
  /** Unix seconds of the last publish. */
  publishedAt: number
  /** 'announcement' when the live popup was published from an announcement. */
  source?: string
}

type NoticePopupSwitchProps = {
  controlId: string
  enabled: boolean
  /** A popup was published at least once (revision above 0). */
  published: boolean
}

/**
 * The "Show as popup" switch, shared by the System Notice and announcements
 * pages. It saves the setting at once and is disabled until a popup was
 * published once.
 */
export function NoticePopupSwitch(props: NoticePopupSwitchProps) {
  const { t } = useTranslation()
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const [enabled, setEnabled] = useState(props.enabled)

  useEffect(() => {
    setEnabled(props.enabled)
  }, [props.enabled])

  const handleToggle = async (checked: boolean) => {
    try {
      await updateOption.mutateAsync({
        key: 'console_setting.notice_popup_enabled',
        value: checked,
      })
      setEnabled(checked)
    } catch {
      /* useUpdateOption reports the failure. */
    }
  }

  return (
    <SettingsSwitchField
      controlId={props.controlId}
      checked={enabled}
      disabled={readOnly || !props.published || updateOption.isPending}
      onCheckedChange={(checked) => void handleToggle(checked)}
      label={t('Show as popup')}
      description={t(
        'When off, nobody gets the popup. Turning it back on does not show it again to people who already closed it.'
      )}
    />
  )
}

type NoticePopupControlsProps = {
  popup: NoticePopupSettings
  /** The notice editor is blank, so there is nothing to publish. */
  noticeBlank: boolean
  /** The editor's current text, unsaved edits included. */
  getNotice: () => string
  /** Called with the published text once the publish succeeded. */
  onPublished: (notice: string) => void
}

/** The "Popup announcement" block of the System Notice settings. */
export function NoticePopupControls(props: NoticePopupControlsProps) {
  const { t } = useTranslation()
  const titleId = useId()
  const readOnly = useSettingsPageReadOnly()
  const publish = usePublishNoticePopup()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const published = props.popup.revision > 0
  const publishedTime = formatDateTimeObject(
    new Date(props.popup.publishedAt * 1000)
  )

  const handlePublish = async () => {
    const notice = props.getNotice()
    try {
      await publish.mutateAsync(notice)
    } catch {
      // usePublishNoticePopup reports the failure; the confirmation stays
      // open so the publish can be retried.
      return
    }
    props.onPublished(notice)
    setConfirmOpen(false)
    toast.success(t('Popup published'))
  }

  return (
    <div
      role='group'
      aria-labelledby={titleId}
      className='flex min-w-0 flex-col gap-3'
    >
      <h4 id={titleId} className='font-medium'>
        {t('Popup announcement')}
      </h4>
      <NoticePopupSwitch
        controlId='notice-popup-enabled'
        enabled={props.popup.enabled}
        published={published}
      />
      <p className='text-sm tabular-nums'>
        {published
          ? t('Last published: {{time}}', { time: publishedTime })
          : t('Not published as a popup yet')}
      </p>
      {published && props.popup.source === 'announcement' ? (
        <p className='text-sm'>
          {t(
            'The current popup is an announcement published on {{time}} from Console Content → Announcements. Publishing the notice here replaces it.',
            { time: publishedTime }
          )}
        </p>
      ) : null}
      <div className='text-muted-foreground flex flex-col gap-1 text-xs'>
        <p>
          {t(
            'Saving only updates the text and does not show the popup again. Publish to show it once to everyone.'
          )}
        </p>
        <p>
          {t(
            'Signed-in users see it once per account on any device. Visitors who are not signed in see it once per browser.'
          )}
        </p>
      </div>
      <div>
        <Button
          type='button'
          disabled={readOnly || props.noticeBlank || publish.isPending}
          onClick={() => setConfirmOpen(true)}
        >
          {t('Publish as popup')}
        </Button>
      </div>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Publish this notice as a popup?')}
        desc={t(
          'Everyone who opens the site will see it once, including people who closed an earlier popup. It can be closed after {{seconds}} seconds.',
          { seconds: NOTICE_POPUP_LOCK_SECONDS }
        )}
        confirmText={t('Publish as popup')}
        isLoading={publish.isPending}
        handleConfirm={() => void handlePublish()}
      />
    </div>
  )
}
