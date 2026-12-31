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
import { ChevronRight } from 'lucide-react'
import {
  createContext,
  memo,
  useContext,
  useMemo,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  findMatches,
  isJsonContainer,
  searchPattern,
  type JsonContainer,
} from '../lib/json-search'
import type { JsonValue } from '../types'

/** Only this much is put on the page at once; the rest is a click away. */
const ENTRIES_AT_ONCE = 50
const CHARACTERS_AT_ONCE = 4000
const LINES_AT_ONCE = 100
/** Characters before a match that is far inside a long text */
const BEFORE_MATCH = 200
/** Deeper than this nothing opens by itself, however it is nested. */
const DEEPEST = 40

/** Whether a button stands in JSON, where the arrow keys lead to it. */
const InJson = createContext(false)

function MoreButton(props: { onClick: () => void; children: ReactNode }) {
  return (
    <Button
      type='button'
      variant='outline'
      size='xs'
      tabIndex={useContext(InJson) ? -1 : undefined}
      className='my-1 font-sans'
      onClick={props.onClick}
    >
      {props.children}
    </Button>
  )
}

/** A text with the matches marked. A very long one is shown in portions. */
function PortionedText(props: { text: string; pattern: RegExp | null }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [length, setLength] = useState(CHARACTERS_AT_ONCE)
  const [start, setStart] = useState(() => {
    const match = props.pattern ? props.text.search(props.pattern) : 0
    return match < CHARACTERS_AT_ONCE - BEFORE_MATCH ? 0 : match - BEFORE_MATCH
  })
  const shown = props.text.slice(start, start + length)
  const left = props.text.length - start - shown.length

  return (
    <>
      {start > 0 && (
        <>
          <MoreButton onClick={() => setStart(0)}>
            {t('Show from the beginning')}
          </MoreButton>{' '}
        </>
      )}
      {props.pattern
        ? shown.split(props.pattern).map((part, index) =>
            index % 2 === 1 ? (
              <mark
                // eslint-disable-next-line react/no-array-index-key -- The parts of a text never change their places.
                key={index}
                className='rounded-xs bg-yellow-200 text-black dark:bg-yellow-300'
              >
                {part}
              </mark>
            ) : (
              part
            )
          )
        : shown}
      {left > 0 && (
        <>
          {' '}
          <MoreButton onClick={() => setLength(length * 10)}>
            {t('Show more ({{characters}} characters left)', {
              characters: formatNumber(left, locale),
            })}
          </MoreButton>
        </>
      )}
    </>
  )
}

function NoMatches() {
  const { t } = useTranslation()
  return (
    <p role='status' className='text-muted-foreground font-sans'>
      {t('No matches found')}
    </p>
  )
}

/** Text that is no JSON. The filter leaves the lines with a match. */
export const TextView = memo(function TextView(props: {
  text: string
  filter: string
}) {
  const { t } = useTranslation()
  const [limit, setLimit] = useState(LINES_AT_ONCE)
  const pattern = useMemo(() => searchPattern(props.filter), [props.filter])
  const lines = useMemo(
    () =>
      pattern && props.text.split('\n').filter((line) => pattern.test(line)),
    [props.text, pattern]
  )
  if (!lines) return <PortionedText text={props.text} pattern={null} />
  if (lines.length === 0) return <NoMatches />

  return (
    <>
      {lines.slice(0, limit).map((line, index) => (
        // eslint-disable-next-line react/no-array-index-key -- Lines can repeat, and another filter starts anew.
        <div key={`${props.filter}:${index}`}>
          <PortionedText text={line} pattern={pattern} />
        </div>
      ))}
      {lines.length > limit && (
        <MoreButton onClick={() => setLimit(limit * 4)}>
          {t('Show more ({{count}} left)', { count: lines.length - limit })}
        </MoreButton>
      )}
    </>
  )
})

interface JsonViewProps {
  value: JsonValue
  /** Leaves the branches whose key or value contains this text */
  filter: string
  /** How many levels are open at first; fewer for a large text */
  openLevels: number
}

/**
 * JSON to read and select from: indented, coloured by kind, with the line
 * breaks of its strings. What is closed or further down in a long list or text
 * is not on the page yet, so a request of several megabytes stays usable. The
 * Tab key stops here only once; the arrow keys go from button to button.
 */
export const JsonView = memo(function JsonView(props: JsonViewProps) {
  const { value } = props
  const search = useMemo(() => {
    const pattern = searchPattern(props.filter)
    if (!pattern || !isJsonContainer(value)) return null
    return { pattern, found: findMatches(value, pattern) }
  }, [value, props.filter])
  if (search?.found.size === 0) return <NoMatches />

  return (
    <InJson value>
      <div onKeyDown={focusNeighbour}>
        <JsonNode
          // Another filter opens and closes everything anew.
          key={search ? props.filter : ''}
          name=''
          value={value}
          level={0}
          openLevels={props.openLevels}
          pattern={search?.pattern ?? null}
          found={search?.found ?? null}
        />
      </div>
    </InJson>
  )
})

/** The arrow keys up and down go to the button before or after this one. */
function focusNeighbour(event: KeyboardEvent<HTMLElement>) {
  const step = { ArrowUp: -1, ArrowDown: 1 }[event.key]
  if (!step) return
  const buttons = [...event.currentTarget.querySelectorAll('button')]
  const at = buttons.indexOf(event.target as HTMLButtonElement)
  const next = buttons[at + step]
  if (!next) return
  event.preventDefault()
  next.focus()
}

interface JsonNodeProps {
  /** The key of a field, or the place in an array; empty for the whole */
  name: string
  isField?: boolean
  value: JsonValue
  level: number
  openLevels: number
  /** Another entry follows */
  comma?: boolean
  pattern: RegExp | null
  /** Set where only the branches with a match are shown */
  found: Map<JsonContainer, boolean> | null
}

function valueColor(value: JsonValue): string {
  if (typeof value === 'string') return 'text-purple-700 dark:text-purple-300'
  if (typeof value === 'number') return 'text-orange-700 dark:text-orange-300'
  return 'text-blue-700 dark:text-blue-300'
}

function JsonNode(props: JsonNodeProps) {
  const { value, pattern } = props
  const comma = props.comma ? ',' : ''
  const field = props.isField && (
    <span className='mr-1.5 max-w-1/2 shrink-0'>
      &quot;
      <PortionedText text={props.name} pattern={pattern} />
      &quot;:
    </span>
  )
  if (isJsonContainer(value)) {
    return <JsonBranch {...props} value={value} field={field} comma={comma} />
  }

  const quote = typeof value === 'string' ? '"' : ''
  return (
    // Beside its key a text keeps its left edge; a phone has no room for that.
    <div className='pl-5 sm:flex'>
      {field}
      <span className={cn('min-w-0', valueColor(value))}>
        {quote}
        <PortionedText text={String(value)} pattern={pattern} />
        {quote}
        <span className='text-foreground'>{comma}</span>
      </span>
    </div>
  )
}

function JsonBranch(
  props: Omit<JsonNodeProps, 'value' | 'comma'> & {
    value: JsonContainer
    field: ReactNode
    comma: string
  }
) {
  const { t } = useTranslation()
  const { value, pattern, found } = props
  const isArray = Array.isArray(value)
  const [open, setOpen] = useState(
    props.level < DEEPEST &&
      (found ? found.get(value) === true : props.level < props.openLevels)
  )
  const [limit, setLimit] = useState(ENTRIES_AT_ONCE)
  const [start, end] = isArray ? '[]' : '{}'
  const size = isArray ? value.length : Object.keys(value).length

  /** A key that matches keeps all of its branch. */
  const matchesKey = (key: string) => !isArray && pattern?.test(key) === true
  let entries: [string, JsonValue][] = open ? Object.entries(value) : []
  if (found) {
    entries = entries.filter(
      ([key, entry]) =>
        matchesKey(key) ||
        (isJsonContainer(entry)
          ? found.has(entry)
          : pattern?.test(String(entry)))
    )
  }

  if (size === 0) {
    return (
      <div className='pl-5'>
        {props.field}
        {start + end + props.comma}
      </div>
    )
  }
  return (
    <div>
      <div className='relative pl-5'>
        <Button
          type='button'
          variant='ghost'
          tabIndex={props.level === 0 ? undefined : -1}
          aria-expanded={open}
          aria-label={props.name || 'JSON'}
          className='text-muted-foreground absolute top-0.5 left-0 size-4 rounded-sm p-0 after:absolute after:-inset-1 aria-expanded:bg-transparent'
          onClick={() => setOpen(!open)}
        >
          <ChevronRight
            aria-hidden='true'
            className={cn('size-3.5 transition-transform', open && 'rotate-90')}
          />
        </Button>
        {props.field}
        {start}
        {!open && (
          <>
            <span className='text-muted-foreground font-sans'>
              {' … '}
              {t('{{value}} item(s)', { value: size })}{' '}
            </span>
            {end + props.comma}
          </>
        )}
      </div>
      {open && (
        <>
          <div className='ml-2 border-l border-dashed pl-2 sm:pl-3'>
            {entries.slice(0, limit).map(([key, entry], index) => (
              <JsonNode
                key={key}
                name={key}
                isField={!isArray}
                value={entry}
                level={props.level + 1}
                openLevels={props.openLevels}
                comma={index < entries.length - 1}
                pattern={pattern}
                found={matchesKey(key) ? null : found}
              />
            ))}
            {entries.length > limit && (
              <div className='pl-5'>
                <MoreButton onClick={() => setLimit(limit * 4)}>
                  {t('Show more ({{count}} left)', {
                    count: entries.length - limit,
                  })}
                </MoreButton>
              </div>
            )}
          </div>
          <div className='pl-5'>{end + props.comma}</div>
        </>
      )}
    </div>
  )
}
