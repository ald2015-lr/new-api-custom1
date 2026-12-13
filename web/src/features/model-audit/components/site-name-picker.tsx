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
import { useVirtualizer } from '@tanstack/react-virtual'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { useDebounce } from '@/hooks/use-debounce'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import { SKIP_REASONS, VENDOR_NAMES, codeLabel } from '../constants'
import { useSiteModels } from '../hooks/use-model-audit'
import {
  type PickerRow,
  filterGroups,
  flattenRows,
  groupKey,
  groupSelection,
  namesNotYetAdded,
  selectableName,
  toggleGroup,
} from '../lib/site-name-picker'
import type { SiteModelGroup, SiteModelList, SiteModelName } from '../types'

/** Fixed row height of the virtualized list (px). */
const ROW_HEIGHT = 40

type SiteNamePickerProps = {
  /** The audit group whose names are listed ('' = default). */
  group: string
  selected: string[]
  onChange: (names: string[]) => void
  /**
   * The names a server search found past the first list's bound, so the
   * caller knows them (served, restricted) like the listed ones.
   */
  onSearchFound?: (names: SiteModelName[]) => void
  /** Show baseline readiness (only deep comparison needs a baseline). */
  showBaseline?: boolean
}

/** Whether a row takes keyboard focus: a box that can be ticked. */
function focusableRow(row: PickerRow) {
  return row.kind === 'group'
    ? row.group.names.some(selectableName)
    : selectableName(row.name)
}

function namesLoaded(list: SiteModelList | undefined) {
  return (list?.groups ?? []).reduce((sum, g) => sum + g.names.length, 0)
}

/**
 * The channels behind a name, in a tooltip: at most 5 and how many more.
 * The rows move focus with the arrow keys, so the tooltip's trigger takes
 * none: the same list is the description (descriptionId) of the row's box.
 */
function ChannelsCell(props: {
  name: SiteModelName
  channelNames: Record<string, string>
  descriptionId: string
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const name = props.name
  const label = t('{{count}} channels', {
    count: formatNumber(name.channel_count, locale),
  })
  const more = name.channel_count - name.channels.length
  const entries = name.channels.map((channel) => {
    let upstream = channel.upstream_model
    if (channel.mapping_error === 'unreadable') {
      upstream = t('Mapping cannot be read')
    } else if (channel.mapping_error === 'cycle') {
      upstream = t('Mapping loops')
    }
    return {
      id: channel.id,
      channel: props.channelNames[String(channel.id)] ?? `#${channel.id}`,
      upstream,
    }
  })
  const moreText =
    more > 0
      ? t('and {{count}} more', { count: formatNumber(more, locale) })
      : ''
  const description = [
    label,
    ...entries.map((entry) => `${entry.channel} → ${entry.upstream}`),
    moreText,
  ]
    .filter(Boolean)
    .join('; ')
  const srDescription = (
    <span id={props.descriptionId} className='sr-only'>
      {description}
    </span>
  )
  if (name.channels.length === 0) {
    return (
      <>
        <span className='text-muted-foreground text-xs' aria-hidden='true'>
          {label}
        </span>
        {srDescription}
      </>
    )
  }
  return (
    <>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              type='button'
              variant='ghost'
              size='sm'
              tabIndex={-1}
              aria-hidden='true'
              className='h-6 px-1 text-xs'
            />
          }
        >
          {label}
        </TooltipTrigger>
        <TooltipContent>
          <ul className='space-y-0.5'>
            {entries.map((entry) => (
              <li key={entry.id}>
                {entry.channel} →{' '}
                <span className='font-mono'>{entry.upstream}</span>
              </li>
            ))}
            {moreText && <li>{moreText}</li>}
          </ul>
        </TooltipContent>
      </Tooltip>
      {srDescription}
    </>
  )
}

/** "Baseline ready" or "No baseline yet" for a group header. */
function BaselineChip(props: { group: SiteModelGroup }) {
  const { t } = useTranslation()
  if (props.group.real_model === '') return null
  return props.group.baseline?.fresh ? (
    <StatusBadge
      label={t('Baseline ready')}
      variant='success'
      copyable={false}
    />
  ) : (
    <StatusBadge
      label={t('No baseline yet')}
      variant='neutral'
      copyable={false}
    />
  )
}

/** Whether quick checks can judge the names of a group, when all agree. */
function QuickSupportChip(props: { names: SiteModelName[] }) {
  const { t } = useTranslation()
  const names = props.names
  if (names.length === 0) return null
  if (names.every((name) => name.quick_alias === true)) {
    return (
      <StatusBadge
        label={t('Name does not say which model')}
        variant='neutral'
        copyable={false}
      />
    )
  }
  if (names.every((name) => name.quick_supported === true)) {
    return (
      <StatusBadge
        label={t('Quick check supported')}
        variant='success'
        copyable={false}
      />
    )
  }
  if (names.every((name) => name.quick_supported === false)) {
    return (
      <StatusBadge
        label={t('Quick check not supported')}
        variant='neutral'
        copyable={false}
      />
    )
  }
  return null
}

/** A name's state when it cannot be picked: added, waiting, or invalid. */
function NameState(props: { name: SiteModelName }) {
  const { t } = useTranslation()
  const target = props.name.target
  if (target) {
    return target.pending_enable ? (
      <StatusBadge
        label={t('Waiting for baseline')}
        variant='warning'
        copyable={false}
      />
    ) : (
      <StatusBadge label={t('Already added')} variant='info' copyable={false} />
    )
  }
  if (!props.name.auditable) {
    return (
      <span className='text-muted-foreground text-xs'>
        {codeLabel(t, SKIP_REASONS, 'name_invalid')}
      </span>
    )
  }
  return null
}

/**
 * The site's model names grouped by the real model they serve: searchable,
 * multi-select with a box per name and per group, virtualized for
 * thousands of names (spec 8.4). Arrow keys move between rows, Space
 * toggles, Left and Right fold a group.
 */
export function SiteNamePicker(props: SiteNamePickerProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [query, setQuery] = useState('')
  const debouncedQuery = useDebounce(query.trim(), 400)
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set())
  const [active, setActive] = useState(0)
  const focusPending = useRef(false)
  const scrollRef = useRef<HTMLDivElement>(null)
  const listId = useId()

  const baseQuery = useSiteModels(props.group, '')
  // Past the server's 5000-name bound the search also asks the server.
  const truncated =
    baseQuery.data != null && baseQuery.data.total > namesLoaded(baseQuery.data)
  const searchQuery = useSiteModels(
    props.group,
    debouncedQuery,
    truncated && debouncedQuery !== ''
  )
  const list =
    truncated && debouncedQuery !== '' && searchQuery.data
      ? searchQuery.data
      : baseQuery.data
  const onSearchFound = props.onSearchFound
  useEffect(() => {
    if (!searchQuery.data || !onSearchFound) return
    onSearchFound(searchQuery.data.groups.flatMap((g) => g.names))
  }, [searchQuery.data, onSearchFound])

  const selected = useMemo(() => new Set(props.selected), [props.selected])
  const groups = useMemo(
    () => filterGroups(list?.groups ?? [], query),
    [list, query]
  )
  const rows = useMemo(
    () => flattenRows(groups, collapsed),
    [groups, collapsed]
  )
  const notAdded = useMemo(
    () => namesNotYetAdded(baseQuery.data?.groups ?? []),
    [baseQuery.data]
  )
  const channelNames = list?.channel_names ?? {}

  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => ROW_HEIGHT,
    overscan: 8,
  })

  // The row that holds the list's tab stop: the active one, or the first
  // row with a box that can be ticked when the active one has none.
  const clamped = Math.min(active, Math.max(0, rows.length - 1))
  const activeIndex =
    rows[clamped] && focusableRow(rows[clamped])
      ? clamped
      : Math.max(0, rows.findIndex(focusableRow))

  useEffect(() => {
    if (!focusPending.current) return
    focusPending.current = false
    scrollRef.current
      ?.querySelector<HTMLElement>(
        `[data-row-index="${activeIndex}"] [role="checkbox"]`
      )
      ?.focus()
  }, [activeIndex, rows])

  const toggleName = (name: string) => {
    props.onChange(
      selected.has(name)
        ? props.selected.filter((n) => n !== name)
        : [...props.selected, name]
    )
  }
  const setGroupCollapsed = (key: string, value: boolean) => {
    setCollapsed((previous) => {
      const next = new Set(previous)
      if (value) next.add(key)
      else next.delete(key)
      return next
    })
  }
  const moveTo = (index: number) => {
    focusPending.current = true
    setActive(index)
    virtualizer.scrollToIndex(index)
  }
  const step = (from: number, delta: number) => {
    for (let i = from + delta; i >= 0 && i < rows.length; i += delta) {
      if (focusableRow(rows[i])) return i
    }
    return from
  }
  const onKeyDown = (event: React.KeyboardEvent) => {
    const row = rows[activeIndex]
    if (event.key === 'ArrowDown') moveTo(step(activeIndex, 1))
    else if (event.key === 'ArrowUp') moveTo(step(activeIndex, -1))
    else if (event.key === 'Home') moveTo(step(-1, 1))
    else if (event.key === 'End') moveTo(step(rows.length, -1))
    else if (row?.kind === 'group' && event.key === 'ArrowLeft') {
      setGroupCollapsed(groupKey(row.group), true)
    } else if (row?.kind === 'group' && event.key === 'ArrowRight') {
      setGroupCollapsed(groupKey(row.group), false)
    } else return
    event.preventDefault()
  }

  if (baseQuery.isError) {
    return <ErrorState onRetry={() => void baseQuery.refetch()} />
  }
  if (!baseQuery.data) return <LoadingState size='sm' />

  const renderRow = (row: PickerRow, index: number) => {
    const tabIndex = index === activeIndex ? 0 : -1
    if (row.kind === 'group') {
      const key = groupKey(row.group)
      const state = groupSelection(row.group, selected)
      const title = row.group.real_model || t('Not detected')
      const isCollapsed = collapsed.has(key)
      const canSelect = row.group.names.some(selectableName)
      return (
        <div className='bg-muted/40 flex h-full items-center gap-2 px-2'>
          <Button
            type='button'
            variant='ghost'
            size='icon'
            className='size-6'
            tabIndex={-1}
            aria-expanded={!isCollapsed}
            aria-label={
              isCollapsed
                ? t('Expand {{model}}', { model: title })
                : t('Collapse {{model}}', { model: title })
            }
            onClick={() => setGroupCollapsed(key, !isCollapsed)}
          >
            {isCollapsed ? (
              <ChevronRight className='size-4' aria-hidden='true' />
            ) : (
              <ChevronDown className='size-4' aria-hidden='true' />
            )}
          </Button>
          <Checkbox
            tabIndex={tabIndex}
            checked={state === 'all'}
            indeterminate={state === 'some'}
            disabled={!canSelect}
            aria-label={t('Select all names of {{model}}', { model: title })}
            onCheckedChange={() =>
              props.onChange(toggleGroup(props.selected, row.group))
            }
            onFocus={() => setActive(index)}
          />
          <span className='truncate font-medium'>{title}</span>
          {row.group.vendor && (
            <span className='text-muted-foreground text-xs'>
              {VENDOR_NAMES[row.group.vendor] ?? row.group.vendor}
            </span>
          )}
          <QuickSupportChip names={row.group.names} />
          {props.showBaseline && <BaselineChip group={row.group} />}
          <span className='text-muted-foreground ms-auto text-xs'>
            {formatNumber(row.group.names.length, locale)}
          </span>
        </div>
      )
    }
    const name = row.name
    const canSelect = selectableName(name)
    return (
      <div className='flex h-full items-center gap-2 ps-10 pe-2'>
        <Checkbox
          tabIndex={canSelect ? tabIndex : -1}
          checked={canSelect && selected.has(name.name)}
          disabled={!canSelect}
          aria-label={name.name}
          aria-describedby={`${listId}-channels-${index}`}
          onCheckedChange={() => toggleName(name.name)}
          onFocus={() => setActive(index)}
        />
        <span className='min-w-0 truncate font-mono text-sm'>{name.name}</span>
        <ChannelsCell
          name={name}
          channelNames={channelNames}
          descriptionId={`${listId}-channels-${index}`}
        />
        <span className='ms-auto'>
          <NameState name={name} />
        </span>
      </div>
    )
  }

  return (
    <div className='space-y-2'>
      <div className='flex flex-wrap items-center gap-2'>
        <Input
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          placeholder={t('Search names or models')}
          aria-label={t('Search names or models')}
          className='min-w-48 flex-1'
        />
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={notAdded.length === 0}
          onClick={() =>
            props.onChange([
              ...props.selected,
              ...notAdded.filter((name) => !selected.has(name)),
            ])
          }
        >
          {t('Select all not yet added ({{count}})', {
            count: formatNumber(notAdded.length, locale),
          })}
        </Button>
      </div>
      {truncated && (
        <p className='text-muted-foreground text-xs'>
          {t(
            '{{shown}} of {{total}} names are listed; search to find the others',
            {
              shown: formatNumber(namesLoaded(baseQuery.data), locale),
              total: formatNumber(baseQuery.data.total, locale),
            }
          )}
        </p>
      )}
      <div
        ref={scrollRef}
        role='group'
        aria-label={t('Site model names')}
        className='h-80 overflow-auto rounded-md border'
        onKeyDown={onKeyDown}
      >
        {rows.length === 0 ? (
          <p className='text-muted-foreground p-4 text-sm'>
            {t('No matching names')}
          </p>
        ) : (
          <div
            className='relative w-full'
            style={{ height: virtualizer.getTotalSize() }}
          >
            {virtualizer.getVirtualItems().map((item) => (
              <div
                key={rows[item.index].key}
                data-row-index={item.index}
                className={cn(
                  'absolute inset-x-0 top-0 border-b',
                  rows[item.index].kind === 'group' && 'font-medium'
                )}
                style={{
                  height: item.size,
                  transform: `translateY(${item.start}px)`,
                }}
              >
                {renderRow(rows[item.index], item.index)}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
