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

import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { BASELINE_STATUSES, codeLabel, codeVariant } from '../constants'
import { useSuggestion } from '../hooks/use-model-audit'
import type { TargetSuggestion } from '../types'
import type { ConvertibleTarget } from './convert-target-dialog'

type SuggestionPanelProps = {
  name: string
  auditGroup: string
  /** The target being edited: its own row is not "already audited". */
  editingTargetId?: number
  onUseKey: (key: string) => void
  onCreateReference: (upstreamId: string, suggestedVendor: string) => void
  onConvert: (target: ConvertibleTarget) => void
}

const EVIDENCE_LABELS: Record<string, string> = {
  channel_mapping: 'Evidence: channel mapping',
  line_tag: 'Evidence: name without line tag',
}

/** The warnings of a suggestion, each a translated sentence. */
function SuggestionWarnings(props: {
  suggestion: TargetSuggestion
  editingTargetId?: number
  onConvert: (target: ConvertibleTarget) => void
}) {
  const { t } = useTranslation()
  const s = props.suggestion
  const warnings: string[] = []
  if (!s.served) {
    warnings.push(t('This name is not served by any enabled channel.'))
  }
  if (!s.auditable) {
    warnings.push(
      t(
        'This name cannot be audited: it is longer than 128 bytes or contains spaces.'
      )
    )
  }
  if (!s.audit_account_active) {
    warnings.push(
      t(
        'This group has no audit account. Audits are cancelled until one is created.'
      )
    )
  }
  if (s.channels.length === 0) {
    warnings.push(
      t(
        'No channel serves this name in this group. Audits will stop as model unavailable.'
      )
    )
  }
  const existing =
    s.existing_target && s.existing_target.id !== props.editingTargetId
      ? s.existing_target
      : null
  if (existing) warnings.push(t('This name is already audited.'))
  if (warnings.length === 0) return null

  return (
    <Alert>
      <AlertDescription>
        <ul className='list-disc space-y-1 ps-4'>
          {warnings.map((warning) => (
            <li key={warning}>{warning}</li>
          ))}
        </ul>
        {existing?.legacy && (
          <div className='mt-2 flex flex-wrap items-center gap-2'>
            <span>
              {t('This name is audited under {{key}}.', {
                key: existing.model_key,
              })}
            </span>
            <Button
              type='button'
              size='sm'
              variant='outline'
              onClick={() =>
                props.onConvert({
                  id: existing.id,
                  model_key: existing.model_key,
                  public_name: s.name,
                })
              }
            >
              {t('Switch to per-name keying')}
            </Button>
          </div>
        )}
      </AlertDescription>
    </Alert>
  )
}

/**
 * What the server knows about a site name: its channels and their upstream
 * ids, and the baseline keys they suggest. A suggestion fills the baseline
 * field only when root clicks its button.
 */
export function SuggestionPanel(props: SuggestionPanelProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useSuggestion(props.name, props.auditGroup)

  if (props.name === '') return null
  if (query.isLoading) return <LoadingState size='sm' inline />
  if (query.isError) {
    return (
      <p className='text-destructive text-sm'>
        {getServerErrorMessage(query.error)}
      </p>
    )
  }
  const s = query.data
  if (!s) return null

  return (
    <div className='bg-muted/30 space-y-3 rounded-lg border p-3 text-sm'>
      <SuggestionWarnings
        suggestion={s}
        editingTargetId={props.editingTargetId}
        onConvert={props.onConvert}
      />
      {s.channels.length > 0 && (
        <div>
          <h4 className='font-medium'>{t('Channels behind this name')}</h4>
          <ul className='mt-1 space-y-0.5'>
            {s.channels.map((channel) => (
              <li key={channel.channel_id}>
                {channel.channel_name} #{channel.channel_id} →{' '}
                <span className='font-mono'>
                  {channel.mapping_error === 'unreadable' &&
                    t('Mapping cannot be read')}
                  {channel.mapping_error === 'cycle' && t('Mapping loops')}
                  {channel.mapping_error === '' && channel.upstream_model}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
      <div>
        <h4 className='font-medium'>{t('Suggestions')}</h4>
        {s.suggestions.length === 0 && (
          <p className='text-muted-foreground'>{t('No reference matches')}</p>
        )}
        <ul className='mt-1 space-y-2'>
          {s.suggestions.map((suggestion) => (
            <li
              key={suggestion.baseline_model_key}
              className='flex flex-wrap items-center gap-2'
            >
              <span className='font-mono'>{suggestion.baseline_model_key}</span>
              {suggestion.evidence.map((evidence) => (
                <span key={evidence} className='text-muted-foreground text-xs'>
                  {t(EVIDENCE_LABELS[evidence] ?? evidence)}
                </span>
              ))}
              {suggestion.baseline ? (
                <StatusBadge
                  label={t('Baseline: {{status}}', {
                    status: codeLabel(
                      t,
                      BASELINE_STATUSES,
                      suggestion.baseline.status
                    ),
                  })}
                  variant={codeVariant(
                    BASELINE_STATUSES,
                    suggestion.baseline.status
                  )}
                  copyable={false}
                />
              ) : (
                <span className='text-muted-foreground text-xs'>
                  {t('No baseline yet')}
                </span>
              )}
              {suggestion.sharing_targets > 0 && (
                <span className='text-muted-foreground text-xs'>
                  {t('Site names sharing it: {{names}}', {
                    names: formatNumber(suggestion.sharing_targets, locale),
                  })}
                </span>
              )}
              <Button
                type='button'
                size='sm'
                variant='outline'
                // The name starts with the visible text (WCAG 2.5.3) and
                // tells the suggestions apart.
                aria-label={t('Use this key: {{key}}', {
                  key: suggestion.baseline_model_key,
                })}
                onClick={() => props.onUseKey(suggestion.baseline_model_key)}
              >
                {t('Use this key')}
              </Button>
            </li>
          ))}
        </ul>
      </div>
      {s.unmatched.length > 0 && (
        <ul className='space-y-1'>
          {s.unmatched.map((id) => (
            <li key={id} className='flex flex-wrap items-center gap-2'>
              <span className='font-mono'>{id}</span>
              <span className='text-muted-foreground text-xs'>
                {t('No reference matches')}
              </span>
              <Button
                type='button'
                size='sm'
                variant='outline'
                aria-label={t('Create reference for {{id}}', { id })}
                onClick={() => props.onCreateReference(id, s.suggested_vendor)}
              >
                {t('Create reference')}
              </Button>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
