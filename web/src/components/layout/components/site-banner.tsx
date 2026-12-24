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
import { Megaphone } from 'lucide-react'
import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { splitBannerNotice } from '@/lib/banner-notice'
import { cn } from '@/lib/utils'

/** The height of the banner on this page; 0px in theme.css without one. */
const HEIGHT_VARIABLE = '--site-banner-height'

type SiteBannerProps = {
  /** The banner notice (`useBannerNotice`), not blank. */
  text: string
  /** Lines the icon and the text up with the header above. */
  contentClassName?: string
}

/**
 * The banner notice: a quiet strip under the header of every page, which
 * cannot be closed. The text is plain text; its line breaks are kept and its
 * URLs are links. A text of more than four lines (six on a large window, one
 * on a very low one such as a phone on its side, where a list has room for a
 * few rows only) scrolls inside the strip.
 *
 * The strip takes its room in the page's own flow. What is sized against the
 * viewport subtracts `--site-banner-height`, the measured height.
 */
export function SiteBanner(props: SiteBannerProps) {
  const { t } = useTranslation()
  const stripRef = useRef<HTMLElement>(null)
  const [scrolls, setScrolls] = useState(false)
  const parts = useMemo(() => splitBannerNotice(props.text), [props.text])

  // Before the browser paints, so the page never shows with a wrong height.
  useLayoutEffect(() => {
    const strip = stripRef.current
    if (!strip) return
    // A new text shows from its first line.
    strip.scrollTop = 0
    const pageStyle = document.documentElement.style
    const measure = () => {
      const { height } = strip.getBoundingClientRect()
      pageStyle.setProperty(HEIGHT_VARIABLE, `${height}px`)
      setScrolls(strip.scrollHeight > strip.clientHeight)
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(strip, { box: 'border-box' })
    return () => {
      observer.disconnect()
      pageStyle.removeProperty(HEIGHT_VARIABLE)
    }
  }, [props.text])

  return (
    <section
      ref={stripRef}
      aria-label={t('Announcement')}
      // A long text can be scrolled with the keyboard.
      tabIndex={scrolls ? 0 : undefined}
      data-slot='site-banner'
      className='focus-visible:ring-ring max-h-[calc(4lh+1rem)] shrink-0 overflow-y-auto border-b text-sm leading-normal outline-none focus-visible:ring-2 focus-visible:ring-inset [@media(max-height:500px)]:max-h-[calc(1lh+1rem)] md:[@media(min-height:600px)]:max-h-[calc(6lh+1rem)]'
    >
      <div className={cn('flex gap-2.5 py-2', props.contentClassName)}>
        <span className='flex h-lh shrink-0 items-center'>
          <Megaphone
            aria-hidden='true'
            className='text-muted-foreground size-4'
          />
        </span>
        <p className='text-foreground/80 min-w-0 flex-1 wrap-anywhere whitespace-pre-wrap'>
          {parts.map((part) =>
            part.href ? (
              <a
                key={part.start}
                href={part.href}
                target='_blank'
                rel='noopener noreferrer'
                className='text-foreground underline underline-offset-2 hover:no-underline'
              >
                {part.text}
              </a>
            ) : (
              part.text
            )
          )}
        </p>
      </div>
    </section>
  )
}
