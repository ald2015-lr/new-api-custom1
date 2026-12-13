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
import type { TFunction } from 'i18next'
import { ChevronDown } from 'lucide-react'
import { useCallback, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { useDebounce } from '@/hooks/use-debounce'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { bulkAddTargets } from '../api'
import { OPTION_KEYS, SKIP_REASONS, codeLabel } from '../constants'
import {
  TARGET_CHANGE_KEYS,
  useAuditMutation,
  useQuickCheckEstimate,
  useSiteModels,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import type { SetupRequest } from '../lib/registration'
import { messageText } from '../lib/server-refusal'
import { parsePastedNames, selectableName } from '../lib/site-name-picker'
import type {
  BulkCreatedTarget,
  BulkTargetsResult,
  QuickCheckSet,
  SiteModelName,
} from '../types'
import { SiteNamePicker } from './site-name-picker'

type AddSiteNamesDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** "Prepare baselines in one click" for the names that wait, in their group. */
  onPrepare: (request: SetupRequest) => void
  /** "Quick check now" for the created site names. */
  onQuickCheck: (targetIds: number[]) => void
}

/** A checkbox with its label, for the dialog's options. */
function OptionCheckbox(props: {
  checked: boolean
  onChange: (checked: boolean) => void
  label: string
}) {
  const id = useId()
  return (
    <div className='flex items-center gap-2'>
      <Checkbox
        id={id}
        checked={props.checked}
        onCheckedChange={(checked) => props.onChange(checked === true)}
      />
      <Label htmlFor={id} className='font-normal'>
        {props.label}
      </Label>
    </div>
  )
}

/** Outcome rows listed one by one; a bulk add of thousands lists the rest as a count. */
const RESULT_LIST_MAX = 50

/** What a daily quick check of the selected names would add per day. */
function DailyCostLine(props: {
  names: string[]
  group: string
  checkSet: QuickCheckSet
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const names = useDebounce(props.names, 400)
  const estimateQuery = useQuickCheckEstimate(
    names.length > 0
      ? {
          names,
          audit_group: props.group,
          path: 'site',
          check_set: props.checkSet,
          daily: false,
        }
      : null
  )
  const estimate = estimateQuery.data
  if (names.length === 0 || !estimate) return null
  return (
    <p className='text-muted-foreground ps-6 text-sm'>
      {t(
        "About {{amount}} more per day (estimated at this site's prices; daily cap {{cap}}, names over the cap are skipped that day)",
        {
          amount: formatUsd(estimate.total_usd, locale),
          cap: formatUsd(estimate.budget.cap_usd, locale),
        }
      )}
      {/* The total leaves out names without a price; daily checks skip them. */}
      {estimate.unknown_price_names > 0 && (
        <>
          {' '}
          {t(
            '{{count}} names have no price estimate, so they are not checked automatically',
            { count: formatNumber(estimate.unknown_price_names, locale) }
          )}
        </>
      )}
    </p>
  )
}

/** What an added name does now: quick checks, deep comparison, or waiting. */
function addedStateLabel(t: TFunction, item: BulkCreatedTarget): string {
  if (item.enabled) return t('Deep comparison')
  if (item.pending_enable) return t('Waiting for baseline')
  return t('Quick check')
}

/** The outcome of a bulk add and the next steps it offers. */
function BulkResultView(props: {
  result: BulkTargetsResult
  onPrepare: (names: string[]) => void
  onQuickCheck: (ids: number[]) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const created = props.result.created ?? []
  const skipped = props.result.skipped ?? []
  const pending = created.filter((item) => item.pending_enable)
  const auditsStart = props.result.audits_start ?? 0
  return (
    <div className='space-y-3 text-sm'>
      {created.length > 0 && (
        <ul className='space-y-1'>
          {created.slice(0, RESULT_LIST_MAX).map((item) => (
            <li key={item.id} className='flex flex-wrap items-center gap-2'>
              <span className='font-mono'>{item.public_name}</span>
              <span className='text-muted-foreground'>
                {addedStateLabel(t, item)}
              </span>
              {item.not_ready && (
                <span className='text-muted-foreground text-xs'>
                  {messageText(t, item.not_ready)}
                </span>
              )}
            </li>
          ))}
          {created.length > RESULT_LIST_MAX && (
            <li className='text-muted-foreground'>
              {t('and {{count}} more', {
                count: formatNumber(created.length - RESULT_LIST_MAX, locale),
              })}
            </li>
          )}
        </ul>
      )}
      {skipped.length > 0 && (
        <ul className='text-muted-foreground space-y-1'>
          {skipped.slice(0, RESULT_LIST_MAX).map((item) => (
            <li key={item.name}>
              <span className='font-mono'>{item.name}</span>:{' '}
              {codeLabel(t, SKIP_REASONS, item.reason)}
            </li>
          ))}
          {skipped.length > RESULT_LIST_MAX && (
            <li>
              {t('and {{count}} more', {
                count: formatNumber(skipped.length - RESULT_LIST_MAX, locale),
              })}
            </li>
          )}
        </ul>
      )}
      {auditsStart > 0 && (
        <p>
          {t(
            '{{count}} of them started daily audits (within the daily audit cap)',
            {
              count: formatNumber(auditsStart, locale),
            }
          )}
        </p>
      )}
      <div className='flex flex-wrap gap-2'>
        {created.length > 0 && (
          <Button
            type='button'
            onClick={() => props.onQuickCheck(created.map((item) => item.id))}
          >
            {t('Quick check now (no official key needed)')}
          </Button>
        )}
        {pending.length > 0 && (
          <Button
            type='button'
            variant='outline'
            onClick={() =>
              props.onPrepare(pending.map((item) => item.public_name))
            }
          >
            {t('Prepare baselines in one click')}
          </Button>
        )}
      </div>
    </div>
  )
}

/**
 * Adds several site names at once (spec 8.4): picked from the site's own
 * names or pasted. Names get quick checks by default; deep comparison is an
 * option under Advanced (each such name waits until its baseline is ready).
 * The daily quick-check cost and the public-log permanence are stated
 * before the click.
 */
export function AddSiteNamesDialog(props: AddSiteNamesDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [group, setGroup] = useState('')
  const [selected, setSelected] = useState<string[]>([])
  const [pasted, setPasted] = useState('')
  // Pasted names left out because they are added already or cannot be
  // audited: said, never dropped silently.
  const [pasteLeftOut, setPasteLeftOut] = useState(0)
  const [quickCheck, setQuickCheck] = useState(true)
  // Deep comparison is optional and off by default; relay applies only to it.
  const [deep, setDeep] = useState(false)
  const [relay, setRelay] = useState(false)
  const [result, setResult] = useState<BulkTargetsResult | null>(null)
  const debouncedGroup = useDebounce(group.trim(), 400)
  const listQuery = useSiteModels(debouncedGroup, '')
  // Names a picker search found past the list's bound, of one group.
  const [found, setFound] = useState<{
    group: string
    names: ReadonlyMap<string, SiteModelName>
  }>({ group: '', names: new Map() })
  const rememberFound = useCallback(
    (names: SiteModelName[]) =>
      setFound((previous) => {
        const next = new Map(
          previous.group === debouncedGroup ? previous.names : []
        )
        for (const name of names) next.set(name.name, name)
        return { group: debouncedGroup, names: next }
      }),
    [debouncedGroup]
  )
  const optionsQuery = useSystemOptions()
  const option = (key: string) =>
    optionsQuery.data?.data?.find((o) => o.key === key)?.value
  const checkSet: QuickCheckSet =
    option(OPTION_KEYS.quickSet) === 'standard' ? 'standard' : 'lite'
  // Flagged names are checked only while daily quick checks are on.
  const dailyOff =
    optionsQuery.data != null && option(OPTION_KEYS.quickEnabled) !== 'true'

  const add = useAuditMutation({
    mutationFn: () =>
      bulkAddTargets({
        names: selected,
        audit_group: debouncedGroup,
        relay: deep && relay,
        quick_check: quickCheck,
        deep,
      }),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const served = useMemo(() => {
    const byName = new Map<string, SiteModelName>(
      found.group === debouncedGroup ? found.names : []
    )
    for (const g of listQuery.data?.groups ?? []) {
      for (const name of g.names) byName.set(name.name, name)
    }
    return byName
  }, [listQuery.data, found, debouncedGroup])
  const notServed = selected.filter((name) => !served.has(name))
  // Only deep comparison writes to the public log.
  const restricted =
    deep && listQuery.data?.public_log_enabled
      ? selected.filter((name) => served.get(name)?.restricted)
      : []

  const addPasted = () => {
    const current = new Set(selected)
    const names: string[] = []
    let leftOut = 0
    for (const name of parsePastedNames(pasted)) {
      if (current.has(name)) continue
      const known = served.get(name)
      if (known == null || selectableName(known)) names.push(name)
      else leftOut++
    }
    setSelected([...selected, ...names])
    setPasteLeftOut(leftOut)
    setPasted('')
  }

  const close = () => {
    props.onOpenChange(false)
    setSelected([])
    setResult(null)
  }

  const footer = result ? (
    <Button type='button' variant='outline' onClick={close}>
      {t('Close')}
    </Button>
  ) : (
    <>
      <Button type='button' variant='outline' onClick={close}>
        {t('Cancel')}
      </Button>
      <Button
        type='button'
        disabled={selected.length === 0 || add.isPending}
        onClick={() =>
          add.mutate(undefined, {
            onSuccess: (response) => {
              if (response.data) setResult(response.data)
            },
          })
        }
      >
        {t('Add {{count}}', { count: formatNumber(selected.length, locale) })}
      </Button>
    </>
  )

  return (
    <Dialog
      open={props.open}
      onOpenChange={(open) => {
        if (!open) close()
      }}
      title={t('Add site names')}
      contentClassName='sm:max-w-3xl'
      footer={footer}
    >
      {result ? (
        <BulkResultView
          result={result}
          onPrepare={(names) => {
            close()
            props.onPrepare({ names, auditGroup: debouncedGroup })
          }}
          onQuickCheck={(ids) => {
            close()
            props.onQuickCheck(ids)
          }}
        />
      ) : (
        <div className='space-y-4'>
          <SiteNamePicker
            group={debouncedGroup}
            selected={selected}
            onChange={setSelected}
            onSearchFound={rememberFound}
            showBaseline={deep}
          />
          <div className='space-y-2'>
            <Label htmlFor='fp-paste-names'>
              {t('Paste several names (one per line, or separated by commas)')}
            </Label>
            <Textarea
              id='fp-paste-names'
              value={pasted}
              onChange={(event) => setPasted(event.target.value)}
              className='font-mono'
            />
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={pasted.trim() === ''}
              onClick={addPasted}
            >
              {t('Add to selection')}
            </Button>
            {pasteLeftOut > 0 && (
              <p className='text-muted-foreground text-sm'>
                {t(
                  '{{count}} pasted names were left out: they are added already or cannot be audited',
                  { count: formatNumber(pasteLeftOut, locale) }
                )}
              </p>
            )}
          </div>
          {notServed.length > 0 && (
            <div className='space-y-1 text-sm'>
              <p className='font-medium'>
                {t('These names are not served by this site')}
              </p>
              <ul className='space-y-1'>
                {notServed.map((name) => (
                  <li key={name}>
                    <OptionCheckbox
                      checked
                      onChange={() =>
                        setSelected(selected.filter((n) => n !== name))
                      }
                      label={name}
                    />
                  </li>
                ))}
              </ul>
            </div>
          )}
          <div className='space-y-2'>
            <OptionCheckbox
              checked={quickCheck}
              onChange={setQuickCheck}
              label={t('Include in regular quick checks')}
            />
            {quickCheck && (
              <DailyCostLine
                names={selected}
                group={debouncedGroup}
                checkSet={checkSet}
              />
            )}
            {quickCheck && dailyOff && (
              <p className='text-muted-foreground ps-6 text-sm'>
                {t(
                  'Daily quick checks are off for now: these names are checked every day once you turn them on in the Quick checks tab.'
                )}
              </p>
            )}
          </div>
          {restricted.length > 0 && (
            <Alert variant='destructive'>
              <AlertDescription>
                <p>
                  {t(
                    'These names are open to some groups only; once audited they appear in the public log for good'
                  )}
                </p>
                <p className='font-mono'>{restricted.join(', ')}</p>
              </AlertDescription>
            </Alert>
          )}
          <Collapsible>
            <CollapsibleTrigger
              render={<Button type='button' variant='ghost' size='sm' />}
            >
              {t('Advanced')}
              <ChevronDown className='size-4' aria-hidden='true' />
            </CollapsibleTrigger>
            <CollapsibleContent className='space-y-2 pt-2'>
              <OptionCheckbox
                checked={deep}
                onChange={setDeep}
                label={t('Also turn on deep comparison')}
              />
              <p className='text-muted-foreground ps-6 text-sm'>
                {t(
                  'Needs an official reference first (an official key or OpenRouter) and costs more than quick checks; you can turn it on only for important models.'
                )}
              </p>
              {deep && (
                <>
                  <OptionCheckbox
                    checked={relay}
                    onChange={setRelay}
                    label={t(
                      'These names go through relays that add hidden prompts'
                    )}
                  />
                  {relay && (
                    <p className='text-muted-foreground ps-6 text-sm'>
                      {t(
                        'Relay names start at one audit a day (each failed audit adds confirm audits); you can change it per name later.'
                      )}
                    </p>
                  )}
                </>
              )}
              <Label htmlFor='fp-add-group'>{t('Audit group')}</Label>
              <Input
                id='fp-add-group'
                value={group}
                onChange={(event) => setGroup(event.target.value)}
                placeholder='default'
              />
              <p className='text-muted-foreground text-xs'>
                {t('Empty means the default group')}
              </p>
            </CollapsibleContent>
          </Collapsible>
        </div>
      )}
    </Dialog>
  )
}
