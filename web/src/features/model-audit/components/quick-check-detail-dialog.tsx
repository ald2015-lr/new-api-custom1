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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import { cancelQuickCheck } from '../api'
import {
  ABSTAIN_REASONS,
  type CodeTable,
  PRICE_BASES,
  QUICK_CHECK_SET_LABELS,
  QUICK_CHECK_SIGNALS,
  QUICK_CHECK_STRENGTHS,
  RUN_TRIGGERS,
  codeLabel,
} from '../constants'
import {
  QUICK_CHECK_CHANGE_KEYS,
  isRunActive,
  useAuditMutation,
  useQuickCheck,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import { claimText, detectedText, quickCheckChip } from '../lib/quick-check'
import { messageText } from '../lib/server-refusal'
import type { QuickCheckSignals, QuickCheckView } from '../types'

type QuickCheckDetailDialogProps = {
  checkId: number | null
  onOpenChange: (open: boolean) => void
}

/** Counts and classifier hits of the tokenizer reading; never upstream text. */
function TechnicalDetails(props: { signals: QuickCheckSignals }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const tokenizer = props.signals.tokenizer
  const diffs = Object.entries(tokenizer?.d ?? {})
  return (
    <div className='space-y-2 text-xs'>
      {tokenizer && (
        <dl className='grid gap-x-4 gap-y-1 sm:grid-cols-[auto_1fr]'>
          <dt className='text-muted-foreground'>
            {t('Reference token count')}
          </dt>
          <dd>{formatNumber(tokenizer.ref_tokens, locale)}</dd>
          {tokenizer.gemini && (
            <>
              <dt className='text-muted-foreground'>
                {t('Gemini classifier')}
              </dt>
              <dd className='font-mono'>
                {tokenizer.gemini.cls ?? '-'} (
                {formatNumber(tokenizer.gemini.hits, locale)}/
                {formatNumber(tokenizer.gemini.evaluated, locale)})
              </dd>
            </>
          )}
          {tokenizer.claude && (
            <>
              <dt className='text-muted-foreground'>
                {t('Claude classifier')}
              </dt>
              <dd className='font-mono'>
                {tokenizer.claude.tokenizer ?? '-'} (
                {formatNumber(tokenizer.claude.old_hits, locale)}/
                {formatNumber(tokenizer.claude.new_hits, locale)}/
                {formatNumber(tokenizer.claude.evaluated, locale)})
              </dd>
            </>
          )}
          {tokenizer.local_count && (
            <>
              <dt className='text-muted-foreground'>
                {t('Counted locally as')}
              </dt>
              <dd className='font-mono'>{tokenizer.local_count}</dd>
            </>
          )}
        </dl>
      )}
      {diffs.length > 0 && (
        <table className='w-full font-mono'>
          <thead>
            <tr>
              <th className='text-start font-medium'>{t('Probe')}</th>
              <th className='text-end font-medium'>{t('Token difference')}</th>
            </tr>
          </thead>
          <tbody>
            {diffs.map(([probe, diff]) => (
              <tr key={probe}>
                <td>{probe}</td>
                <td className='text-end'>{formatNumber(diff, locale)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {props.signals.engine && (
        <p className='text-muted-foreground'>{props.signals.engine}</p>
      )}
    </div>
  )
}

/** The labels of codes, joined; '-' when none. */
function codeList(
  t: TFunction,
  table: CodeTable,
  codes: string[] | null | undefined
) {
  if (!codes || codes.length === 0) return '-'
  return codes.map((code) => codeLabel(t, table, code)).join('; ')
}

function CheckBody(props: { check: QuickCheckView }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const check = props.check
  const chip = quickCheckChip(t, check)
  const detected = detectedText(t, check)
  const strength = Object.hasOwn(QUICK_CHECK_STRENGTHS, check.strength)
    ? codeLabel(t, QUICK_CHECK_STRENGTHS, check.strength)
    : '-'
  const [confirmStop, setConfirmStop] = useState(false)
  const cancel = useAuditMutation({
    mutationFn: () => cancelQuickCheck(check.id),
    invalidates: QUICK_CHECK_CHANGE_KEYS,
    successMessage: 'Cancelled',
    errorMessage: 'Failed to cancel the run',
  })

  return (
    <div className='space-y-4 text-sm'>
      <div className='flex flex-wrap items-center gap-2'>
        <StatusBadge
          label={chip.label}
          variant={chip.variant}
          copyable={false}
        />
        <span className='text-muted-foreground'>{strength}</span>
        {isRunActive(check.status) && (
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={cancel.isPending}
            onClick={() => setConfirmStop(true)}
          >
            {t('Stop this check')}
          </Button>
        )}
      </div>
      <ConfirmDialog
        open={confirmStop}
        onOpenChange={setConfirmStop}
        title={t('Stop this check')}
        desc={t(
          'Stop this quick check? The requests it already sent are still charged.'
        )}
        destructive
        isLoading={cancel.isPending}
        handleConfirm={() =>
          cancel.mutate(undefined, { onSuccess: () => setConfirmStop(false) })
        }
      />
      <dl className='grid gap-x-4 gap-y-1 sm:grid-cols-[auto_1fr]'>
        <dt className='text-muted-foreground'>{t('Site name')}</dt>
        <dd className='font-mono'>{check.public_name}</dd>
        <dt className='text-muted-foreground'>{t('Claim')}</dt>
        <dd>
          {t('The name says {{model}}', { model: claimText(t, check) || '-' })}
        </dd>
        <dt className='text-muted-foreground'>{t('Detected')}</dt>
        <dd>
          {detected ? t('Detected: {{model}}', { model: detected }) : '-'}
        </dd>
        <dt className='text-muted-foreground'>{t('Decisive signals')}</dt>
        <dd>{codeList(t, QUICK_CHECK_SIGNALS, check.decisive)}</dd>
        <dt className='text-muted-foreground'>
          {t('Why there is no stronger reading')}
        </dt>
        <dd>{codeList(t, ABSTAIN_REASONS, check.abstain)}</dd>
        <dt className='text-muted-foreground'>{t('Path')}</dt>
        <dd>
          {check.path === 'channel'
            ? `${t('Channel')}: ${check.channel_name || `#${check.channel_id}`}`
            : t('Through the site')}
        </dd>
        <dt className='text-muted-foreground'>{t('Check set')}</dt>
        <dd>{codeLabel(t, QUICK_CHECK_SET_LABELS, check.check_set)}</dd>
        <dt className='text-muted-foreground'>{t('Trigger')}</dt>
        <dd>{codeLabel(t, RUN_TRIGGERS, check.trigger_kind)}</dd>
        <dt className='text-muted-foreground'>{t('Requests')}</dt>
        <dd>
          {formatNumber(check.requests_sent, locale)} /{' '}
          {formatNumber(check.requests_planned, locale)}
        </dd>
        <dt className='text-muted-foreground'>{t('Cost')}</dt>
        <dd>
          {formatUsd(check.cost_usd, locale)} (
          {t('Estimated: {{amount}}', {
            amount: formatUsd(check.estimate_usd, locale),
          })}
          , {codeLabel(t, PRICE_BASES, check.price_basis)})
        </dd>
        <dt className='text-muted-foreground'>{t('Time')}</dt>
        <dd>{formatTimestampToDate(check.finished_at || check.created_at)}</dd>
      </dl>
      {check.status === 'succeeded' && check.verdict === 'consistent' && (
        <p className='text-muted-foreground'>
          {t(
            '"No problem found" is not proof: the test questions are public, so a relay that recognises them can answer them honestly and still serve another model otherwise.'
          )}
        </p>
      )}
      {check.error && (
        <p className='text-destructive'>{messageText(t, check.error)}</p>
      )}
      {check.signals && (
        <Collapsible>
          <CollapsibleTrigger
            render={<Button type='button' variant='ghost' size='sm' />}
          >
            {t('Technical details')}
            <ChevronDown className='size-4' aria-hidden='true' />
          </CollapsibleTrigger>
          <CollapsibleContent className='pt-2'>
            <TechnicalDetails signals={check.signals} />
          </CollapsibleContent>
        </Collapsible>
      )}
      {check.engine_version && !check.signals?.engine && (
        <p className='text-muted-foreground text-xs'>{check.engine_version}</p>
      )}
    </div>
  )
}

/** One quick check: claim against reading, its signals and its cost. */
export function QuickCheckDetailDialog(props: QuickCheckDetailDialogProps) {
  const { t } = useTranslation()
  const query = useQuickCheck(props.checkId)

  let body = <LoadingState />
  if (query.isError) {
    body = <ErrorState onRetry={() => void query.refetch()} />
  } else if (query.data) {
    body = <CheckBody check={query.data} />
  }

  return (
    <Dialog
      open={props.checkId != null}
      onOpenChange={props.onOpenChange}
      title={t('Quick check')}
      contentClassName='sm:max-w-2xl'
    >
      {body}
    </Dialog>
  )
}
