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
import { Search } from 'lucide-react'
import { useDeferredValue, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from '@/components/ui/input-group'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { toIntlLocale } from '@/i18n/languages'
import { formatBytes } from '@/lib/format'
import { cn } from '@/lib/utils'

import { levelsThatFit } from '../lib/json-search'
import { mergeStream } from '../lib/merge-stream'
import type { JsonValue } from '../types'
import { JsonView, TextView } from './json-view'

/** From this many characters on, only the upper levels are open at first. */
const LARGE_TEXT = 200_000

interface BodyPanelProps {
  title: string
  /** The status of the answer */
  status?: number
  text: string
  /** Whether the text is a stream of events */
  isStream?: boolean
  /** Only the beginning was kept, of `size` bytes. */
  truncated: boolean
  size: number
}

/** The request or the answer of a record: copy, filter and read. */
export function BodyPanel(props: BodyPanelProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [filter, setFilter] = useState('')
  const shownFilter = useDeferredValue(filter)
  // What was cut off is shown as it is, but the rest of a stream can be merged.
  const [showEvents, setShowEvents] = useState(props.truncated)
  const { text, truncated } = props
  const merge = props.isStream && !showEvents
  const json = useMemo((): {
    value: JsonValue
    copy: string
    openLevels: number
  } | null => {
    if (!merge && (props.isStream || truncated)) return null
    try {
      const value = merge ? mergeStream(text) : (JSON.parse(text) as JsonValue)
      return {
        value,
        // Throws for what is nested too deeply, which is shown as text then.
        copy: merge ? JSON.stringify(value, null, 2) : text,
        openLevels: levelsThatFit(value, text.length > LARGE_TEXT ? 5 : 10),
      }
    } catch {
      return null
    }
  }, [text, truncated, merge, props.isStream])

  let note = ''
  if (truncated) {
    note = t('Too long to keep all of it: this is the beginning of {{size}}.', {
      size: formatBytes(props.size, locale),
    })
  } else if (!json && !props.isStream && text) {
    note = t('This is not JSON, so it is shown as text.')
  }
  let content
  if (!text) {
    content = (
      <p className='text-muted-foreground font-sans'>{t('No content')}</p>
    )
  } else if (json) {
    content = (
      <JsonView
        value={json.value}
        filter={shownFilter}
        openLevels={json.openLevels}
      />
    )
  } else {
    content = <TextView text={text} filter={shownFilter} />
  }

  return (
    <section
      aria-label={props.title}
      className='flex min-h-0 min-w-0 flex-col gap-2'
    >
      <div className='flex min-h-8 flex-wrap items-center gap-2'>
        <h3 className='text-muted-foreground text-sm'>{props.title}</h3>
        {props.status !== undefined && (
          <span
            className={cn(
              'text-sm font-semibold',
              props.status >= 400 && 'text-destructive'
            )}
          >
            HTTP {props.status}
          </span>
        )}
        {props.isStream && (
          <Tabs
            // A phone has no room for it beside the copy button.
            className='max-sm:order-last max-sm:w-full'
            value={showEvents ? 'events' : 'merged'}
            onValueChange={(value) => setShowEvents(value === 'events')}
          >
            <TabsList aria-label={t('View')}>
              <TabsTrigger value='merged' className='px-2 text-xs'>
                {t('Merged')}
              </TabsTrigger>
              <TabsTrigger value='events' className='px-2 text-xs'>
                {t('Raw events')}
              </TabsTrigger>
            </TabsList>
          </Tabs>
        )}
        <CopyButton
          value={json?.copy ?? text}
          className='ml-auto'
          aria-label={`${t('Copy')}: ${props.title}`}
        />
      </div>
      <InputGroup>
        <InputGroupAddon>
          <Search aria-hidden='true' />
        </InputGroupAddon>
        <InputGroupInput
          type='search'
          autoComplete='off'
          aria-label={`${t('Filter')}: ${props.title}`}
          placeholder={json ? t('Filter JSON...') : t('Filter...')}
          value={filter}
          onChange={(event) => setFilter(event.target.value)}
        />
      </InputGroup>
      {note && <p className='text-muted-foreground text-xs'>{note}</p>}
      <div
        role='region'
        aria-label={`${t('Content')}: ${props.title}`}
        // Scrolls with the keyboard too.
        tabIndex={0}
        aria-busy={filter !== shownFilter}
        className='bg-muted/60 focus-visible:ring-ring/50 max-h-[60dvh] min-h-24 flex-1 overflow-y-auto overscroll-contain rounded-lg border p-3 font-mono text-xs leading-5 [overflow-wrap:anywhere] whitespace-pre-wrap outline-none focus-visible:ring-3 lg:max-h-none'
      >
        {content}
      </div>
    </section>
  )
}
