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
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { SettingsSwitchField } from '@/features/system-settings/components/settings-form-layout'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import {
  OPTION_KEYS,
  OVERVIEW_WARNINGS,
  QUICK_FRESH_DAYS_DEFAULT,
  QUICK_FRESH_DAYS_MAX,
  QUICK_FRESH_DAYS_MIN,
  codeLabel,
} from '../constants'
import { useCanWriteModelAudit } from '../hooks/use-can-write-model-audit'
import { markAuditWrite, modelAuditKeys } from '../hooks/use-model-audit'
import type { AdminOverview, AuditTarget } from '../types'
import { BudgetCaps } from './budget-caps'
import { NumberInput } from './number-input'

/** Rows are never deleted before this many days (quick_check.go). */
const QUICK_RETENTION_FLOOR_DAYS = 8
const QUICK_RETENTION_DEFAULT_DAYS = 90

const SWITCH_ID = 'fp-public-status-switch'
const FRESH_DAYS_ID = 'fp-quick-fresh-days'

/**
 * How long a quick result stays valid on the user page, and how long its
 * rows are kept as a result (at least that long).
 */
function QuickFreshDaysField() {
  const { t, i18n } = useTranslation()
  const canWrite = useCanWriteModelAudit()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const optionsQuery = useSystemOptions()
  const updateOption = useUpdateOption()
  const [draft, setDraft] = useState<number | null>(null)
  const options = optionsQuery.data?.data ?? []
  const stored = (key: string, fallback: number) => {
    const value = Number(options.find((option) => option.key === key)?.value)
    return Number.isFinite(value) && value > 0 ? value : fallback
  }
  const storedFresh = stored(
    OPTION_KEYS.quickFreshDays,
    QUICK_FRESH_DAYS_DEFAULT
  )
  const retention = stored(
    OPTION_KEYS.quickRetentionDays,
    QUICK_RETENTION_DEFAULT_DAYS
  )
  const value = draft ?? storedFresh
  const valid =
    Number.isInteger(value) &&
    value >= QUICK_FRESH_DAYS_MIN &&
    value <= QUICK_FRESH_DAYS_MAX
  const keptDays = Math.max(
    retention,
    (valid ? value : storedFresh) + 1,
    QUICK_RETENTION_FLOOR_DAYS
  )
  const save = () =>
    updateOption.mutate(
      { key: OPTION_KEYS.quickFreshDays, value: String(value) },
      {
        onSuccess: () => {
          markAuditWrite()
          setDraft(null)
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.overview,
          })
        },
      }
    )
  return (
    <div className='space-y-1.5'>
      <Label htmlFor={FRESH_DAYS_ID}>
        {t('Results stay valid for (days)')}
      </Label>
      <div className='flex flex-wrap items-center gap-2'>
        <NumberInput
          id={FRESH_DAYS_ID}
          className='w-28'
          value={value}
          onValueChange={setDraft}
          min={QUICK_FRESH_DAYS_MIN}
          max={QUICK_FRESH_DAYS_MAX}
          step={1}
          aria-invalid={!valid}
          disabled={!canWrite || !optionsQuery.data}
        />
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={
            !canWrite ||
            !valid ||
            value === storedFresh ||
            updateOption.isPending
          }
          onClick={save}
        >
          {t('Save')}
        </Button>
      </div>
      {!valid && (
        <p className='text-destructive text-sm'>
          {t('Field {{field}} must be between {{min}} and {{max}}', {
            field: t('Results stay valid for (days)'),
            min: formatNumber(QUICK_FRESH_DAYS_MIN, locale),
            max: formatNumber(QUICK_FRESH_DAYS_MAX, locale),
          })}
        </p>
      )}
      <p className='text-muted-foreground text-sm'>
        {t(
          'If a name has no newer result after this many days, the user page shows "Result out of date".'
        )}
      </p>
      <p className='text-muted-foreground text-sm'>
        {t(
          'Quick-check rows are kept at least {{days}} days (results stay valid that long).',
          { days: formatNumber(keptDays, locale) }
        )}
      </p>
    </div>
  )
}

type SettingsCardProps = {
  overview: AdminOverview | undefined
  targets: AuditTarget[]
}

/** Audit and public-log state, the user-page switch and the budget caps. */
export function SettingsCard(props: SettingsCardProps) {
  const { t } = useTranslation()
  const canWrite = useCanWriteModelAudit()
  const queryClient = useQueryClient()
  const optionsQuery = useSystemOptions()
  const updateOption = useUpdateOption()
  const [confirmOpen, setConfirmOpen] = useState(false)

  const options = optionsQuery.data?.data ?? []
  const publicStatus =
    options.find((option) => option.key === OPTION_KEYS.publicStatus)?.value ===
    'true'
  const auditsOn = props.overview?.enabled === true
  const publicLogOn = props.overview?.public_log_enabled === true
  const relayInPublicLog =
    publicLogOn &&
    props.targets.some((target) => target.enabled && target.relay)

  const savePublicStatus = (value: boolean) => {
    updateOption.mutate(
      { key: OPTION_KEYS.publicStatus, value: value ? 'true' : 'false' },
      {
        onSuccess: () => {
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.overview,
          })
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.budget,
          })
        },
        onSettled: () => setConfirmOpen(false),
      }
    )
  }

  return (
    <section className='bg-card space-y-3 rounded-lg border p-4'>
      {/* Until the overview is read the state is unknown, not "off". */}
      {props.overview && (
        <ul className='text-sm'>
          <li>{auditsOn ? t('Model audits: on') : t('Model audits: off')}</li>
          <li>
            {publicLogOn
              ? t('Public transparency log: on')
              : t('Public transparency log: off')}
          </li>
        </ul>
      )}
      {publicLogOn && (
        <p className='text-muted-foreground text-sm'>
          {t(
            'The public log names every audited model and its verdicts, whatever the user page shows.'
          )}
        </p>
      )}
      {relayInPublicLog && (
        <Alert variant='destructive'>
          <AlertDescription>
            {codeLabel(t, OVERVIEW_WARNINGS, 'relay_targets_in_public_log')}
          </AlertDescription>
        </Alert>
      )}
      <SettingsSwitchField
        controlId={SWITCH_ID}
        checked={publicStatus}
        // Until the stored value is read the switch could show "off" for a
        // page that is on, so it stays disabled (also when the read failed).
        disabled={!canWrite || updateOption.isPending || !optionsQuery.data}
        onCheckedChange={(checked) => {
          if (checked) {
            setConfirmOpen(true)
            return
          }
          savePublicStatus(false)
        }}
        label={t('Show the model status page to users')}
        description={t(
          'Users see the page only while model audits are enabled. Root and administrators with model audit access always see it.'
        )}
      />
      {!auditsOn && props.overview && (
        <p className='text-muted-foreground text-sm'>
          {t('Audits are off: users cannot see the page.')}
        </p>
      )}
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Turn on the model status page for users?')}
        desc={t(
          'Signed-in users will see the status of every audited model they can use. Their sidebar shows the entry within a few minutes or after they reload.'
        )}
        isLoading={updateOption.isPending}
        handleConfirm={() => savePublicStatus(true)}
        finalFocus={() => document.querySelector<HTMLElement>(`#${SWITCH_ID}`)}
      />
      <QuickFreshDaysField />
      <BudgetCaps />
    </section>
  )
}
