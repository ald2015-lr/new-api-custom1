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
import type { TFunction } from 'i18next'
import { CheckCircle2, ChevronDown, Circle, CircleSlash } from 'lucide-react'
import { type ReactNode, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { RiskAcknowledgementDialog } from '@/components/risk-acknowledgement-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { SettingsSwitchField } from '@/features/system-settings/components/settings-form-layout'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { UserQuotaDialog } from '@/features/users/components/user-quota-dialog'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatQuota } from '@/lib/format'
import { cn } from '@/lib/utils'

import { activateMethod, createAuditAccount, initLog } from '../api'
import {
  OPTION_KEYS,
  SETUP_STEPS,
  VENDOR_KEY_LABELS,
  VENDOR_KEY_SOURCES,
  codeLabel,
} from '../constants'
import {
  markAuditWrite,
  modelAuditKeys,
  useAuditMutation,
  useBudget,
  useSetup,
} from '../hooks/use-model-audit'
import { serverRefusal } from '../lib/server-refusal'
import {
  DATA_KEY_COMMANDS,
  LOG_KEY_ENV_LINES,
  LOG_KEYS_FIX,
  DEEP_TAB_STEPS,
  QUICK_TAB_STEPS,
  type SetupTabStep,
  type StepState,
  dataKeyFix,
  isNextStep,
  keygenCommand,
  logOriginHost,
  randomAuditUsername,
  stepState,
  stepsLeft,
} from '../lib/setup'
import type { ModelAuditSectionProps } from '../section-meta'
import type { SetupStatus } from '../types'
import { BudgetCaps } from './budget-caps'
import { CommandBlock } from './command-block'

const SETUP_CHANGE_KEYS = [
  modelAuditKeys.setup,
  modelAuditKeys.overview,
  modelAuditKeys.budget,
]

const SWITCH_ID = 'fp-master-switch'

/** The base URL to suggest: the stored one, the server's, else this page's origin. */
function suggestedBaseUrl(status: SetupStatus) {
  return status.e2e.base_url || status.e2e.suggested || window.location.origin
}

function StepIcon(props: { state: StepState }) {
  const { t } = useTranslation()
  if (props.state === 'done') {
    return (
      <CheckCircle2 className='text-success size-5' aria-label={t('Done')} />
    )
  }
  if (props.state === 'blocked') {
    return (
      <CircleSlash
        className='text-muted-foreground size-5'
        aria-label={t('Waiting for an earlier step')}
      />
    )
  }
  return <Circle className='text-warning size-5' aria-label={t('To do')} />
}

/** One step: its state, title, a sentence and its action. */
function SetupStepItem(props: {
  status: SetupStatus
  step: SetupTabStep
  title: string
  children: ReactNode
}) {
  const state = stepState(props.status, props.step)
  const next = isNextStep(props.status, props.step)
  return (
    <li
      aria-current={next ? 'step' : undefined}
      data-step={props.step}
      className={cn(
        'flex gap-3 rounded-lg border p-3',
        next && 'border-primary bg-primary/5'
      )}
    >
      <StepIcon state={state} />
      <div className='min-w-0 flex-1 space-y-2 text-sm'>
        <h3 className='font-medium'>{props.title}</h3>
        {props.children}
      </div>
    </li>
  )
}

function BaseUrlStep(props: { status: SetupStatus }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const updateOption = useUpdateOption()
  const suggested = suggestedBaseUrl(props.status)
  const [value, setValue] = useState(suggested)
  // Follows the stored address only when it changes: other steps refresh
  // the status and must not wipe what root is typing here.
  useEffect(() => {
    setValue(suggested)
  }, [suggested])
  return (
    <div className='space-y-2'>
      <p className='text-muted-foreground'>
        {t(
          "Enter the address users call the API with (starting with https); if the console and the API use different domains, use the API's"
        )}
      </p>
      <div className='flex flex-wrap gap-2'>
        <Input
          value={value}
          onChange={(event) => setValue(event.target.value)}
          aria-label={t('Site address')}
          className='min-w-64 flex-1 font-mono'
        />
        <Button
          type='button'
          size='sm'
          disabled={updateOption.isPending || value.trim() === ''}
          onClick={() =>
            updateOption.mutate(
              { key: OPTION_KEYS.e2eBaseUrl, value: value.trim() },
              {
                onSuccess: () => {
                  markAuditWrite()
                  for (const queryKey of SETUP_CHANGE_KEYS) {
                    void queryClient.invalidateQueries({ queryKey })
                  }
                },
              }
            )
          }
        >
          {t('Save')}
        </Button>
      </div>
    </div>
  )
}

function AuditAccountStep(props: { status: SetupStatus }) {
  const { t } = useTranslation()
  const account = props.status.audit_account
  // A refusal without a message key is a taken name: try one new name.
  const create = useAuditMutation({
    mutationFn: async () => {
      try {
        return await createAuditAccount(randomAuditUsername(), 'default')
      } catch (error) {
        if (serverRefusal(error)) throw error
        return createAuditAccount(randomAuditUsername(), 'default')
      }
    },
    invalidates: SETUP_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  if (account.exists) {
    return <p className='font-mono'>{account.username}</p>
  }
  return (
    <Button
      type='button'
      size='sm'
      disabled={create.isPending}
      onClick={() => create.mutate(undefined)}
    >
      {t('Create')}
    </Button>
  )
}

function FundAccountStep(props: { status: SetupStatus }) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const account = props.status.audit_account
  if (!account.exists) {
    return (
      <p className='text-muted-foreground'>
        {t('Create the audit account first')}
      </p>
    )
  }
  return (
    <div className='flex flex-wrap items-center gap-2'>
      <span>
        {t('Balance')}: {formatQuota(account.quota)}
      </span>
      <Button type='button' size='sm' onClick={() => setOpen(true)}>
        {t('Top up')}
      </Button>
      <UserQuotaDialog
        open={open}
        onOpenChange={setOpen}
        userId={account.user_id}
        currentQuota={account.quota}
        onSuccess={() => {
          markAuditWrite()
          for (const queryKey of SETUP_CHANGE_KEYS) {
            void queryClient.invalidateQueries({ queryKey })
          }
        }}
      />
    </div>
  )
}

function MethodStep(props: { status: SetupStatus }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const method = props.status.method
  const activate = useAuditMutation({
    mutationFn: () => activateMethod(),
    invalidates: SETUP_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  if (stepState(props.status, 'method') === 'done') {
    return <p className='font-mono'>{method.active_version}</p>
  }
  // Re-activation can make existing baselines incompatible (paid re-registration).
  const needsConfirm = method.active_version !== '' && method.baselines > 0
  return (
    <>
      <Button
        type='button'
        size='sm'
        disabled={activate.isPending}
        onClick={() => {
          if (needsConfirm) setConfirmOpen(true)
          else activate.mutate(undefined)
        }}
      >
        {t('Use the current settings')}
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Use the current settings')}
        desc={t(
          'This creates a new method version. The {{count}} existing baselines must be registered again (which costs money) if they are not compatible with it.',
          { count: formatNumber(method.baselines, locale) }
        )}
        isLoading={activate.isPending}
        handleConfirm={() =>
          activate.mutate(undefined, { onSuccess: () => setConfirmOpen(false) })
        }
      />
    </>
  )
}

function LogKeysStep(props: { status: SetupStatus; host: string }) {
  const { t } = useTranslation()
  const status = props.status
  if (stepState(status, 'log_keys') === 'done') {
    return <p className='font-mono'>{status.log_keys.origin}</p>
  }
  if (!status.data_key.ok) {
    return (
      <p className='text-muted-foreground'>{t('Set the data key first')}</p>
    )
  }
  const errors = Object.values(status.log_keys.errors ?? {})
  return (
    <div className='space-y-2'>
      <p>{t(LOG_KEYS_FIX)}</p>
      <CommandBlock command={keygenCommand(props.host)} />
      <CommandBlock command={LOG_KEY_ENV_LINES} />
      {errors.map((error) => (
        <p key={error.key} className='text-destructive'>
          {t(error.key, error.params ?? {})}
        </p>
      ))}
    </div>
  )
}

function LogInitStep(props: { status: SetupStatus; origin: string }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const init = useAuditMutation({
    mutationFn: () => initLog(),
    invalidates: SETUP_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const state = stepState(props.status, 'log_init')
  if (state === 'done') return null
  const keysReady =
    props.status.log_keys.signer_ok && props.status.log_keys.anchor_ok
  return (
    <>
      {state === 'blocked' && (
        <p className='text-muted-foreground'>
          {keysReady
            ? t('Turn on the master switch first')
            : t('Add the log key files first')}
        </p>
      )}
      <Button
        type='button'
        size='sm'
        variant='destructive'
        disabled={state === 'blocked' || init.isPending}
        onClick={() => setOpen(true)}
      >
        {t('Initialize the transparency log')}
      </Button>
      <RiskAcknowledgementDialog
        open={open}
        onOpenChange={setOpen}
        title={t('Initialize the transparency log')}
        checklist={[
          t('This cannot be undone'),
          t('The log name {{origin}} cannot be changed later', {
            origin: props.origin,
          }),
          t('I have backed up the key files and the data key'),
        ]}
        requiredText={props.origin}
        isLoading={init.isPending}
        onConfirm={() =>
          init.mutate(undefined, { onSuccess: () => setOpen(false) })
        }
      />
    </>
  )
}

function MasterSwitchStep(props: { status: SetupStatus }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const updateOption = useUpdateOption()
  const budgetQuery = useBudget()
  const [confirmOpen, setConfirmOpen] = useState(false)
  const status = props.status
  const save = (value: boolean) =>
    updateOption.mutate(
      { key: OPTION_KEYS.enabled, value: value ? 'true' : 'false' },
      {
        onSuccess: () => {
          markAuditWrite()
          for (const queryKey of SETUP_CHANGE_KEYS) {
            void queryClient.invalidateQueries({ queryKey })
          }
        },
        onSettled: () => setConfirmOpen(false),
      }
    )
  const caps = budgetQuery.data?.caps
  const quickDesc = t(
    'Scheduled checks start: quick checks spend at most {{quick}} USD a day.',
    { quick: formatNumber(status.budgets.quick_usd, locale) }
  )
  const deepDesc =
    status.budgets.unit === 'tokens'
      ? t(
          'After turning this on, audits run every day and use at most {{e2e}} tokens (audits) + {{ref}} tokens (references) a day.',
          {
            e2e: formatNumber(caps?.e2e_tokens ?? 0, locale),
            ref: formatNumber(caps?.reference_tokens ?? 0, locale),
          }
        )
      : t(
          'Deep comparison spends at most {{e2e}} USD (audits) + {{ref}} USD (references) a day.',
          {
            e2e: formatNumber(status.budgets.e2e_usd, locale),
            ref: formatNumber(status.budgets.reference_usd, locale),
          }
        )
  const desc = status.deep_needed ? `${quickDesc} ${deepDesc}` : quickDesc
  return (
    <>
      <SettingsSwitchField
        controlId={SWITCH_ID}
        checked={status.enabled}
        disabled={updateOption.isPending}
        onCheckedChange={(checked) => {
          if (checked) setConfirmOpen(true)
          else save(false)
        }}
        label={t('Master switch')}
        description={t(
          'Other servers apply this at their next sync (within a minute by default)'
        )}
      />
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Master switch')}
        desc={desc}
        isLoading={updateOption.isPending}
        handleConfirm={() => save(true)}
        finalFocus={() => document.querySelector<HTMLElement>(`#${SWITCH_ID}`)}
      />
    </>
  )
}

function trackState(t: TFunction, ready: boolean, left: number) {
  return ready ? t('Ready to use') : t('{{count}} steps left', { count: left })
}

/** The steps of the Setup tab, each with its state and action. */
function SetupSteps(props: {
  status: SetupStatus
  onOpenSection?: ModelAuditSectionProps['onOpenSection']
}) {
  const { t } = useTranslation()
  const status = props.status
  const host = logOriginHost(suggestedBaseUrl(status))
  const origin = status.log_keys.origin || `${host}/fingerprint-log`
  const configured = VENDOR_KEY_SOURCES.filter(
    (source) => status.vendor_keys[source]
  )
  let vendorKeysText = t('Not filled in')
  if (configured.length > 0) {
    vendorKeysText = configured
      .map((source) => codeLabel(t, VENDOR_KEY_LABELS, source))
      .join(', ')
  } else if (status.have_source) {
    vendorKeysText = t(
      'None: the existing references use their own keys or channels'
    )
  }
  const sentences: Record<SetupTabStep, ReactNode> = {
    data_key: status.data_key.ok ? (
      <p className='text-muted-foreground font-mono'>
        {status.data_key.source || '-'}
      </p>
    ) : (
      <div className='space-y-2'>
        <p>{t(dataKeyFix(status))}</p>
        {DATA_KEY_COMMANDS.map((command) => (
          <CommandBlock key={command} command={command} />
        ))}
      </div>
    ),
    e2e_base_url: <BaseUrlStep status={status} />,
    audit_account: <AuditAccountStep status={status} />,
    fund_account: <FundAccountStep status={status} />,
    vendor_keys: (
      <div className='flex flex-wrap items-center gap-2'>
        <span>{vendorKeysText}</span>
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
      </div>
    ),
    budgets: <BudgetCaps />,
    method: <MethodStep status={status} />,
    log_keys: <LogKeysStep status={status} host={host} />,
    log_init: <LogInitStep status={status} origin={origin} />,
    enable: <MasterSwitchStep status={status} />,
    quick_daily: (
      <div className='flex flex-wrap items-center gap-2'>
        <span>
          {status.quick_check_enabled
            ? t('On')
            : t('Schedule daily quick checks automatically')}
        </span>
        {!status.quick_check_enabled && props.onOpenSection && (
          <Button
            type='button'
            size='sm'
            variant='outline'
            onClick={() => props.onOpenSection?.('quick-checks')}
          >
            {t('Quick checks')}
          </Button>
        )}
      </div>
    ),
  }
  const titles: Record<SetupTabStep, string> = {
    data_key: t('Data key'),
    e2e_base_url: t('Site address'),
    audit_account: t('Audit account'),
    fund_account: t('Top up the audit account'),
    vendor_keys: t('Vendor keys'),
    budgets: t('Daily budgets'),
    method: t('Method version'),
    log_keys: t('Log key files'),
    log_init: t('Initialize the transparency log'),
    enable: t('Master switch'),
    quick_daily: t('Turn on daily quick checks'),
  }
  const renderSteps = (steps: readonly SetupTabStep[]) => (
    <ol className='space-y-2'>
      {steps.map((step) => (
        <SetupStepItem
          key={step}
          status={status}
          step={step}
          title={titles[step]}
        >
          {sentences[step]}
        </SetupStepItem>
      ))}
    </ol>
  )
  return (
    <div className='space-y-4'>
      <section className='space-y-2'>
        <h3 className='text-sm font-semibold'>{t('Quick check (default)')}</h3>
        {renderSteps(QUICK_TAB_STEPS)}
      </section>
      <Collapsible defaultOpen={status.deep_needed === true}>
        <section className='space-y-2'>
          <h3 className='text-sm font-semibold'>
            <CollapsibleTrigger className='group flex items-center gap-1'>
              {t('Deep comparison (optional)')}
              <ChevronDown
                aria-hidden='true'
                className='size-4 transition-transform group-data-[panel-open]:rotate-180'
              />
            </CollapsibleTrigger>
          </h3>
          <p className='text-muted-foreground text-sm'>
            {t(
              'These steps are needed only for names with deep comparison on.'
            )}
          </p>
          <CollapsibleContent>{renderSteps(DEEP_TAB_STEPS)}</CollapsibleContent>
        </section>
      </Collapsible>
    </div>
  )
}

/**
 * First-time setup (spec 8.7): what is done on the server that answered,
 * and one action per step, with the exact fix text for server-side items.
 */
export function SetupSection(props: ModelAuditSectionProps) {
  const { t } = useTranslation()
  const query = useSetup()
  if (query.isError) {
    return <ErrorState onRetry={() => void query.refetch()} />
  }
  if (!query.data) return <LoadingState />
  const status = query.data

  return (
    <div className='space-y-4'>
      <section className='bg-card space-y-1 rounded-lg border p-4 text-sm'>
        <p className='font-medium'>
          {t('Quick check (no official key needed): {{state}}', {
            state: trackState(
              t,
              stepsLeft(status, 'quick') === 0,
              stepsLeft(status, 'quick')
            ),
          })}
        </p>
        <p className='text-muted-foreground'>
          {t(
            '"Check each channel" works without the audit account and the site address'
          )}
        </p>
        <p className='font-medium'>
          {t('Deep comparison (optional)')}
          {': '}
          {trackState(
            t,
            stepsLeft(status, 'deep') === 0,
            stepsLeft(status, 'deep')
          )}
        </p>
        <p className='text-muted-foreground'>
          {t(
            'Checked on server {{node}}; with several servers, the data key and the log key files must be the same on each',
            { node: status.node }
          )}
        </p>
        {status.next_step === 'done' && (
          <p>{codeLabel(t, SETUP_STEPS, 'done')}</p>
        )}
      </section>
      {status.data_key.ok && !status.data_key.vendor_keys_readable && (
        <Alert variant='destructive'>
          <AlertDescription>
            {t(
              'Server {{node}} cannot open the saved keys: FINGERPRINT_DATA_KEY must be exactly the same on every server.',
              { node: status.node }
            )}
          </AlertDescription>
        </Alert>
      )}
      {!status.notices_reachable && (
        <Alert>
          <AlertDescription>
            {t(
              'You have no notification method that can reach you: set one in Personal settings → Notifications'
            )}
          </AlertDescription>
        </Alert>
      )}
      <SetupSteps status={status} onOpenSection={props.onOpenSection} />
    </div>
  )
}
