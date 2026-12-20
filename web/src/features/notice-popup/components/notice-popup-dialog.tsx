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
import { Clock, Megaphone } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { RichContent } from '@/components/rich-content'
import { Button } from '@/components/ui/button'
import { useCountdown } from '@/hooks/use-countdown'
import { formatDateTimeObject } from '@/lib/time'

import { NOTICE_POPUP_LOCK_SECONDS } from '../constants'

export type NoticePopupDialogProps = {
  open: boolean
  content: string
  /** Unix seconds of the publish. */
  publishedAt: number
  /** Editor preview: the same card and lock, but Escape closes it at any time. */
  preview?: boolean
  onAcknowledge: () => void
}

/**
 * The System Notice as a forced popup: it cannot be closed until it has been
 * visible for NOTICE_POPUP_LOCK_SECONDS. Mount one per revision (or preview
 * opening) with its own `key`, so it never starts unlocked.
 */
export function NoticePopupDialog(props: NoticePopupDialogProps) {
  const { t } = useTranslation()
  const contentRef = useRef<HTMLDivElement>(null)
  // Set only by the countdown, so the button never flashes enabled.
  const [unlocked, setUnlocked] = useState(false)
  const countdown = useCountdown({
    initialSeconds: NOTICE_POPUP_LOCK_SECONDS,
    pauseWhenHidden: true,
    onComplete: () => setUnlocked(true),
  })
  const startCountdown = countdown.start
  const locked = !unlocked
  const publishedAt = new Date(props.publishedAt * 1000)

  useEffect(() => {
    if (props.open) startCountdown()
  }, [props.open, startCountdown])

  return (
    <Dialog
      open={props.open}
      onOpenChange={(open, details) => {
        if (open) return
        if (details.reason === 'escape-key' && (props.preview || !locked)) {
          props.onAcknowledge()
          return
        }
        details.cancel()
      }}
      disablePointerDismissal
      showCloseButton={false}
      initialFocus={contentRef}
      title={
        <>
          <Megaphone
            aria-hidden='true'
            className='text-primary size-5 shrink-0'
          />
          {t('System Notice')}
        </>
      }
      titleClassName='flex items-center gap-2'
      description={
        <span className='inline-flex items-center gap-1 text-xs tabular-nums'>
          <Clock aria-hidden='true' className='size-3.5' />
          <span className='sr-only'>{t('Published:')} </span>
          <time dateTime={publishedAt.toISOString()}>
            {formatDateTimeObject(publishedAt)}
          </time>
        </span>
      }
      headerClassName='border-b pb-3'
      // Above every other layer, the mobile sidebar (z-60) included, so the
      // first tap on the button reaches it.
      overlayClassName='z-70'
      contentClassName='z-70 sm:max-w-lg'
      footer={
        <Button
          className='h-11 w-full text-base sm:h-10'
          disabled={locked}
          onClick={props.onAcknowledge}
        >
          {locked
            ? t('I understand ({{seconds}}s)', {
                seconds: countdown.secondsLeft,
              })
            : t('I understand')}
        </Button>
      }
    >
      {/* contain: paint makes this wrapper the containing block of any fixed
          content and clips it, so the notice can never cover the title, the
          publish time or the button. */}
      <div
        ref={contentRef}
        tabIndex={-1}
        className='relative isolate overflow-hidden [contain:paint] outline-none'
      >
        <RichContent
          content={props.content}
          breaks
          strict
          className='text-sm [&_img]:mx-auto'
        />
      </div>
    </Dialog>
  )
}

export default NoticePopupDialog
