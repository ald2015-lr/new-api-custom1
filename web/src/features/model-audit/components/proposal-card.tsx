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
import { type ReactNode, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { useDebounce } from '@/hooks/use-debounce'
import { toIntlLocale } from '@/i18n/languages'

import {
  PROPOSAL_BLOCKERS,
  PROPOSAL_NOTES,
  REFERENCE_SOURCES,
  SOURCE_REASONS,
  VENDOR_NAMES,
  codeLabel,
} from '../constants'
import { useCatalog } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import {
  type ProposalEdits,
  manuallyFixable,
  proposalBlocked,
} from '../lib/quick-setup'
import { messageText } from '../lib/server-refusal'
import type { ModelAuditSectionProps } from '../section-meta'
import type { CatalogItem, ProposalPrices, SetupProposal } from '../types'
import { NumberInput } from './number-input'

type ProposalCardProps = {
  proposal: SetupProposal
  edits: ProposalEdits
  onEditsChange: (edits: ProposalEdits) => void
  onOpenSection?: ModelAuditSectionProps['onOpenSection']
}

/** The sentence that says where the reference comes from. */
function sourceSentence(t: TFunction, proposal: SetupProposal) {
  const vendor = VENDOR_NAMES[proposal.vendor] ?? proposal.vendor
  switch (proposal.source_reason) {
    case 'existing_reference':
      return t('Uses the existing reference')
    case 'official_key':
      return t('Uses your {{vendor}} official key', { vendor })
    case 'no_official_key':
      return t('Uses OpenRouter, because there is no {{vendor}} official key', {
        vendor,
      })
    default:
      return codeLabel(t, SOURCE_REASONS, proposal.source_reason)
  }
}

function PriceLine(props: { prices: ProposalPrices }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  if (!props.prices.known) {
    return <span className='text-muted-foreground'>-</span>
  }
  return (
    <span>
      {t('Price per million tokens: input {{input}}, output {{output}}', {
        input: formatUsd(props.prices.input_per_m, locale),
        output: formatUsd(props.prices.output_per_m, locale),
      })}
    </span>
  )
}

/** A labelled field of "Enter by hand". */
function ManualField(props: {
  label: string
  children: (id: string) => ReactNode
}) {
  const id = useId()
  return (
    <div className='space-y-1'>
      <Label htmlFor={id}>{props.label}</Label>
      {props.children(id)}
    </div>
  )
}

/**
 * A search in the OpenRouter catalog (debounced); a result fills the model
 * or the comparison model with its id and prices.
 */
function CatalogSearch(props: {
  vendor: string
  onPick: (item: CatalogItem, as: 'model' | 'comparison') => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const id = useId()
  const [query, setQuery] = useState('')
  const debounced = useDebounce(query.trim(), 400)
  const search = useCatalog(debounced, props.vendor, debounced !== '')
  const result = search.data
  return (
    <div className='space-y-2'>
      <Label htmlFor={id}>{t('Search OpenRouter models')}</Label>
      <Input
        id={id}
        value={query}
        onChange={(event) => setQuery(event.target.value)}
      />
      {result && !result.available && (
        <p className='text-muted-foreground text-xs'>
          {messageText(t, result.error) ||
            t(
              'The OpenRouter model list could not be loaded; enter the model id and prices by hand'
            )}
        </p>
      )}
      {result?.available && (
        <ul className='space-y-1'>
          {(result.items ?? []).map((item) => (
            <li key={item.id} className='flex flex-wrap items-center gap-2'>
              <span className='font-mono text-xs'>{item.id}</span>
              <span className='text-muted-foreground text-xs'>
                {formatUsd(item.input_per_m, locale)} /{' '}
                {formatUsd(item.output_per_m, locale)}
              </span>
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => props.onPick(item, 'model')}
              >
                {t('Use for this model')}
              </Button>
              <Button
                type='button'
                size='sm'
                variant='ghost'
                onClick={() => props.onPick(item, 'comparison')}
              >
                {t('Use as the comparison model')}
              </Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

/** The model id, prices and comparison model typed by hand. */
function ManualFields(props: {
  vendor: string
  catalog: boolean
  edits: ProposalEdits
  onChange: (edits: ProposalEdits) => void
}) {
  const { t } = useTranslation()
  const edits = props.edits
  const set = (patch: Partial<ProposalEdits>) =>
    props.onChange({ ...edits, ...patch })
  const pick = (item: CatalogItem, as: 'model' | 'comparison') => {
    if (as === 'model') {
      set({
        upstreamModel: item.id,
        priceInput: item.input_per_m,
        priceOutput: item.output_per_m,
      })
      return
    }
    set({
      discriminatorModelKey: item.id.slice(item.id.indexOf('/') + 1),
      discriminatorUpstream: item.id,
      discriminatorPriceInput: item.input_per_m,
      discriminatorPriceOutput: item.output_per_m,
    })
  }
  return (
    <div className='space-y-3'>
      {props.catalog && <CatalogSearch vendor={props.vendor} onPick={pick} />}
      <div className='grid gap-3 sm:grid-cols-3'>
        <ManualField label={t('Model id')}>
          {(id) => (
            <Input
              id={id}
              className='font-mono'
              value={edits.upstreamModel}
              onChange={(event) => set({ upstreamModel: event.target.value })}
            />
          )}
        </ManualField>
        <ManualField label={t('Input price per million tokens (USD)')}>
          {(id) => (
            <NumberInput
              id={id}
              min={0}
              value={edits.priceInput}
              onValueChange={(value) => set({ priceInput: value })}
            />
          )}
        </ManualField>
        <ManualField label={t('Output price per million tokens (USD)')}>
          {(id) => (
            <NumberInput
              id={id}
              min={0}
              value={edits.priceOutput}
              onValueChange={(value) => set({ priceOutput: value })}
            />
          )}
        </ManualField>
        <ManualField label={t('Comparison model key')}>
          {(id) => (
            <Input
              id={id}
              className='font-mono'
              value={edits.discriminatorModelKey}
              onChange={(event) =>
                set({ discriminatorModelKey: event.target.value })
              }
            />
          )}
        </ManualField>
        <ManualField label={t('Comparison model id')}>
          {(id) => (
            <Input
              id={id}
              className='font-mono'
              value={edits.discriminatorUpstream}
              onChange={(event) =>
                set({ discriminatorUpstream: event.target.value })
              }
            />
          )}
        </ManualField>
        <div className='grid grid-cols-2 gap-2'>
          <ManualField label={t('Comparison input price')}>
            {(id) => (
              <NumberInput
                id={id}
                min={0}
                value={edits.discriminatorPriceInput}
                onValueChange={(value) =>
                  set({ discriminatorPriceInput: value })
                }
              />
            )}
          </ManualField>
          <ManualField label={t('Comparison output price')}>
            {(id) => (
              <NumberInput
                id={id}
                min={0}
                value={edits.discriminatorPriceOutput}
                onValueChange={(value) =>
                  set({ discriminatorPriceOutput: value })
                }
              />
            )}
          </ManualField>
        </div>
      </div>
    </div>
  )
}

/**
 * One proposed model of one-click setup: the real model behind the names,
 * its source, ids and prices, the comparison model, the baseline state,
 * and each blocker with its fix (spec 8.5).
 */
export function ProposalCard(props: ProposalCardProps) {
  const { t } = useTranslation()
  const proposal = props.proposal
  const [manualOpen, setManualOpen] = useState(false)
  const remaining = proposalBlocked(proposal, props.edits)
  const vendor = VENDOR_NAMES[proposal.vendor] ?? proposal.vendor
  const discriminator = proposal.discriminator

  return (
    <article className='space-y-2 rounded-lg border p-3 text-sm'>
      <h3 className='font-medium'>
        {t('Real model: {{model}} ({{vendor}})', {
          model: proposal.model_key,
          vendor,
        })}
      </h3>
      <p className='text-muted-foreground font-mono text-xs'>
        {proposal.names.join(', ')}
      </p>
      <p>{sourceSentence(t, proposal)}</p>
      <dl className='grid gap-x-4 gap-y-1 sm:grid-cols-[auto_1fr]'>
        <dt className='text-muted-foreground'>
          {codeLabel(t, REFERENCE_SOURCES, proposal.source_type)}
        </dt>
        <dd className='font-mono'>{proposal.upstream_model || '-'}</dd>
        <dt className='text-muted-foreground'>{t('Price')}</dt>
        <dd>
          <PriceLine prices={proposal.prices} />
        </dd>
        <dt className='text-muted-foreground'>
          {t('Comparison model (a cheaper model of the same vendor)')}
        </dt>
        <dd>
          {discriminator ? (
            <div className='flex flex-col'>
              <span className='font-mono'>{discriminator.model_key}</span>
              <PriceLine prices={discriminator.prices} />
            </div>
          ) : (
            '-'
          )}
        </dd>
      </dl>
      {(proposal.notes ?? []).length > 0 && (
        <div className='flex flex-wrap gap-1'>
          {(proposal.notes ?? []).map((note) => (
            <StatusBadge
              key={note}
              label={codeLabel(t, PROPOSAL_NOTES, note)}
              variant='info'
              copyable={false}
            />
          ))}
        </div>
      )}
      {remaining.map((blocker) => (
        <Alert key={blocker} variant='destructive'>
          <AlertDescription className='flex flex-wrap items-center gap-2'>
            <span>
              {blocker === 'provider_missing' && proposal.vendor === 'google'
                ? t(
                    "OpenRouter's own Google endpoint does not serve this model"
                  )
                : codeLabel(t, PROPOSAL_BLOCKERS, blocker)}
            </span>
            {blocker === 'no_key' && (
              <>
                <span>{t('Add a key under Vendor keys first')}</span>
                {props.onOpenSection && (
                  <Button
                    type='button'
                    size='sm'
                    variant='outline'
                    onClick={() => props.onOpenSection?.('keys')}
                  >
                    {t('Go to Vendor keys')}
                  </Button>
                )}
              </>
            )}
            {manuallyFixable(blocker) && (
              <Button
                type='button'
                size='sm'
                variant='outline'
                onClick={() => setManualOpen(true)}
              >
                {t('Enter by hand')}
              </Button>
            )}
          </AlertDescription>
        </Alert>
      ))}
      <Collapsible open={manualOpen} onOpenChange={setManualOpen}>
        <CollapsibleTrigger
          render={<Button type='button' variant='ghost' size='sm' />}
        >
          {t('Enter by hand')}
          <ChevronDown className='size-4' aria-hidden='true' />
        </CollapsibleTrigger>
        <CollapsibleContent className='pt-2'>
          <ManualFields
            vendor={proposal.vendor}
            catalog={proposal.source_type === 'openrouter'}
            edits={props.edits}
            onChange={props.onEditsChange}
          />
        </CollapsibleContent>
      </Collapsible>
    </article>
  )
}
