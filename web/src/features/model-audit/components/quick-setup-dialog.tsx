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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import {
  getServerErrorMessage,
  getServerMessage,
} from '@/lib/server-error-message'

import {
  REGISTER_MAX_ITEMS,
  applySetup,
  inChunks,
  planRegistration,
  proposeSetup,
  registerSetup,
} from '../api'
import { SKIP_REASONS, codeLabel } from '../constants'
import {
  REFERENCE_CHANGE_KEYS,
  REGISTRATION_CHANGE_KEYS,
  TARGET_CHANGE_KEYS,
  markAuditWrite,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import {
  EMPTY_EDITS,
  type ProposalEdits,
  applyRequestFrom,
  planStartable,
  proposalBlocked,
  registerRequestFrom,
} from '../lib/quick-setup'
import { raisedCap, registrationBlockers } from '../lib/registration'
import { messageText } from '../lib/server-refusal'
import type { ModelAuditSectionProps } from '../section-meta'
import type {
  RegisterResult,
  RegistrationPlan,
  ServerMessage,
  SetupProposal,
} from '../types'
import { ProposalCard } from './proposal-card'
import { RegistrationPlanView } from './registration-plan-view'
import { DataKeyFix } from './vendor-keys-section'

const ESTIMATE_CHANGED = 'The estimate has changed, please review it again'

type QuickSetupDialogProps = {
  /** The site names to prepare baselines for. */
  names: string[]
  auditGroup?: string
  onOpenChange: (open: boolean) => void
  onOpenSection?: ModelAuditSectionProps['onOpenSection']
}

/** A model after "Prepare": its plan, or why there is none. */
type PreparedModel = {
  plan: RegistrationPlan | null
  planError: ServerMessage | null
  baselineFresh: boolean
  error: string
}

/** One prepared model's estimate, with "raise the cap" when over it. */
function PreparedView(props: {
  prepared: PreparedModel
  raising: boolean
  onRaiseCap: (plan: RegistrationPlan) => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const prepared = props.prepared
  if (prepared.error) {
    return <p className='text-destructive text-sm'>{prepared.error}</p>
  }
  if (prepared.baselineFresh) {
    return (
      <p className='text-sm'>
        {t(
          'This model already has a usable baseline; no registration is needed'
        )}
      </p>
    )
  }
  if (prepared.planError) {
    return (
      <p className='text-destructive text-sm'>
        {messageText(t, prepared.planError)}
      </p>
    )
  }
  const plan = prepared.plan
  if (!plan) return null
  const blockers = registrationBlockers(plan)
  return (
    <div className='space-y-2'>
      <p className='text-sm font-medium'>
        {t('Registration costs about {{amount}} (cap {{cap}})', {
          amount: formatUsd(plan.cost_usd, locale),
          cap: formatUsd(plan.max_usd, locale),
        })}
      </p>
      <RegistrationPlanView plan={plan} />
      {blockers.tooFewFCBatches && (
        <p className='text-destructive text-sm'>
          {t('Audits need at least two FC batches. Raise FC questions.')}
        </p>
      )}
      {blockers.overCap && (
        <div className='flex flex-wrap items-center gap-2 text-sm'>
          <span className='text-destructive'>
            {t('The estimate exceeds the spending cap.')}
          </span>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={props.raising}
            onClick={() => props.onRaiseCap(plan)}
          >
            {t('Raise the cap to {{amount}} and plan again', {
              amount: formatUsd(raisedCap(plan.cost_usd), locale),
            })}
          </Button>
        </div>
      )}
    </div>
  )
}

/**
 * One-click setup (spec 8.5): proposes the real model, source, ids, prices
 * and comparison model behind site names; prepares every unblocked model
 * (references, names, plan) and shows the total; then registers them with
 * one confirmation, the first now and the rest queued.
 */
export function QuickSetupDialog(props: QuickSetupDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const auditGroup = props.auditGroup ?? ''
  const [edits, setEdits] = useState<Record<string, ProposalEdits>>({})
  const [prepared, setPrepared] = useState<Record<string, PreparedModel>>({})
  const [preparing, setPreparing] = useState(false)
  const [raising, setRaising] = useState(false)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [registering, setRegistering] = useState(false)
  // References whose registration already started or queued here (a
  // confirmation larger than one request may be cut short by a change).
  const [registered, setRegistered] = useState<ReadonlySet<number>>(new Set())
  const [done, setDone] = useState<RegisterResult | null>(null)

  // POST /propose writes nothing; it is read once per opening.
  const proposeQuery = useQuery({
    queryKey: ['fingerprint', 'propose', props.names, auditGroup],
    queryFn: () => proposeSetup(props.names, auditGroup),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
    meta: { errorToast: false, errorPage: false },
  })
  const result = proposeQuery.data
  const proposals = result?.proposals ?? []
  const editsOf = (proposal: SetupProposal) =>
    edits[proposal.model_key] ?? EMPTY_EDITS
  const ready = proposals.filter(
    (proposal) => proposalBlocked(proposal, editsOf(proposal)).length === 0
  )
  // Ready proposals not prepared yet, or whose preparation failed: a blocker
  // fixed after the first "Prepare" is prepared with another click.
  const toPrepare = ready.filter((proposal) => {
    const entry = prepared[proposal.model_key]
    return entry == null || entry.error !== '' || entry.planError != null
  })
  const preparedDone = Object.keys(prepared).length > 0
  const plans = proposals.flatMap((proposal) => {
    const entry = prepared[proposal.model_key]
    if (!entry?.plan || entry.baselineFresh || entry.planError) return []
    if (registered.has(entry.plan.reference_id)) return []
    return planStartable(entry.plan) ? [entry.plan] : []
  })
  const total = plans.reduce((sum, plan) => sum + plan.cost_usd, 0)
  const sharesBaseline = proposals.some(
    (proposal) =>
      (proposal.notes ?? []).includes('shares_baseline') &&
      plans.some((plan) => plan.model_key === proposal.model_key)
  )

  const refresh = (keys: readonly (readonly unknown[])[]) => {
    for (const queryKey of keys) {
      void queryClient.invalidateQueries({ queryKey })
    }
  }

  const prepareAll = async () => {
    setPreparing(true)
    const next: Record<string, PreparedModel> = { ...prepared }
    // One after another: each creates references the next may reuse. Names
    // created here get quick checks like every other name (the default
    // audit, within its own daily cap) besides the deep comparison.
    for (const proposal of toPrepare) {
      try {
        const response = await applySetup(
          applyRequestFrom(proposal, editsOf(proposal), {
            auditGroup,
            relay: true,
            quickCheck: true,
          })
        )
        const data = response.data
        next[proposal.model_key] = {
          plan: data?.plan ?? null,
          planError: data?.plan_error ?? null,
          baselineFresh: data?.baseline?.fresh === true && !data?.plan,
          error: '',
        }
      } catch (error) {
        next[proposal.model_key] = {
          plan: null,
          planError: null,
          baselineFresh: false,
          error: getServerErrorMessage(error, t('Save failed')),
        }
      }
      setPrepared({ ...next })
    }
    markAuditWrite()
    refresh([...TARGET_CHANGE_KEYS, ...REFERENCE_CHANGE_KEYS])
    setPreparing(false)
  }

  const raiseCap = async (modelKey: string, plan: RegistrationPlan) => {
    setRaising(true)
    try {
      const raised = await planRegistration(plan.reference_id, {
        max_usd: raisedCap(plan.cost_usd),
        fc_questions: plan.options.fc_questions,
      })
      setPrepared((previous) => ({
        ...previous,
        [modelKey]: { ...previous[modelKey], plan: raised },
      }))
    } catch (error) {
      handleServerError(error, t('Save failed'))
    } finally {
      setRaising(false)
    }
  }

  // At most REGISTER_MAX_ITEMS plans per request; the first request starts
  // one registration when none runs, the rest queue behind it.
  const register = async () => {
    setRegistering(true)
    let started: RegisterResult['started'] = null
    const queued: number[] = []
    const accepted: number[] = []
    const acceptPartial = () => {
      if (accepted.length === 0) return
      markAuditWrite()
      setRegistered((previous) => new Set([...previous, ...accepted]))
      refresh([...REGISTRATION_CHANGE_KEYS, ...TARGET_CHANGE_KEYS])
    }
    try {
      for (const chunk of inChunks(plans, REGISTER_MAX_ITEMS)) {
        const response = await registerSetup(registerRequestFrom(chunk))
        if (response.success && response.data && 'queued' in response.data) {
          started = started ?? response.data.started
          queued.push(...response.data.queued)
          accepted.push(...chunk.map((plan) => plan.reference_id))
          continue
        }
        acceptPartial()
        // A changed estimate answers with the new plans: show them and ask
        // again; nothing of this request started or queued.
        if (response.data && 'plans' in response.data) {
          const fresh = response.data.plans ?? []
          setPrepared((previous) => {
            const next = { ...previous }
            for (const plan of fresh) {
              if (next[plan.model_key]) {
                next[plan.model_key] = { ...next[plan.model_key], plan }
              }
            }
            return next
          })
          toast.warning(getServerMessage(response) || t(ESTIMATE_CHANGED))
        } else {
          handleServerError(response, t('Failed to start the registration'))
        }
        return
      }
      markAuditWrite()
      let message = t(
        '{{count}} models are queued for registration and start one after another',
        { count: queued.length }
      )
      if (started && queued.length === 0) message = t('Registration started')
      else if (started) {
        message = t('Registration started; {{count}} more queued', {
          count: queued.length,
        })
      }
      toast.success(message)
      setDone({ started, queued })
      refresh([...REGISTRATION_CHANGE_KEYS, ...TARGET_CHANGE_KEYS])
    } catch (error) {
      acceptPartial()
      handleServerError(error, t('Failed to start the registration'))
    } finally {
      setRegistering(false)
      setConfirmOpen(false)
    }
  }

  let body = <LoadingState />
  if (proposeQuery.isError) {
    body = (
      <ErrorState
        description={getServerErrorMessage(proposeQuery.error)}
        onRetry={() => void proposeQuery.refetch()}
      />
    )
  } else if (done) {
    let text = t(
      'Registration started. When it finishes, come back to the overview and click "Enable all".'
    )
    if (done.started == null) {
      // Another registration was running: every model waits its turn.
      text = t(
        'Another registration is running, so these {{count}} models are queued and start one after another. When they finish, come back to the overview and click "Enable all".',
        { count: formatNumber(done.queued.length, locale) }
      )
    } else if (done.queued.length > 0) {
      text = t(
        'The first registration started; {{count}} more are queued and start one after another. When they finish, come back to the overview and click "Enable all".',
        { count: formatNumber(done.queued.length, locale) }
      )
    }
    body = <p className='text-sm'>{text}</p>
  } else if (result) {
    body = (
      <div className='space-y-3'>
        {!result.data_key_ok && (
          <Alert variant='destructive'>
            <AlertDescription>
              <DataKeyFix />
            </AlertDescription>
          </Alert>
        )}
        {!result.catalog.available && (
          <Alert>
            <AlertDescription>
              {messageText(t, result.catalog.error) ||
                t(
                  'The OpenRouter model list could not be loaded; enter the model id and prices by hand'
                )}
            </AlertDescription>
          </Alert>
        )}
        {(result.skipped ?? []).length > 0 && (
          <ul className='text-muted-foreground text-sm'>
            {(result.skipped ?? []).map((item) => (
              <li key={item.name}>
                <span className='font-mono'>{item.name}</span>:{' '}
                {codeLabel(t, SKIP_REASONS, item.reason)}
              </li>
            ))}
          </ul>
        )}
        {proposals.map((proposal) => (
          <div key={proposal.model_key} className='space-y-2'>
            <ProposalCard
              proposal={proposal}
              edits={editsOf(proposal)}
              onEditsChange={(value) =>
                setEdits((previous) => ({
                  ...previous,
                  [proposal.model_key]: value,
                }))
              }
              onOpenSection={props.onOpenSection}
            />
            {prepared[proposal.model_key] && (
              <PreparedView
                prepared={prepared[proposal.model_key]}
                raising={raising}
                onRaiseCap={(plan) => void raiseCap(proposal.model_key, plan)}
              />
            )}
          </div>
        ))}
        {preparedDone && plans.length > 0 && (
          <p className='font-medium'>
            {t('Estimated total: {{amount}}', {
              amount: formatUsd(total, locale),
            })}
          </p>
        )}
      </div>
    )
  }

  const prepareButton = (
    <Button
      type='button'
      variant={preparedDone ? 'outline' : 'default'}
      disabled={toPrepare.length === 0 || preparing || registering || !result}
      onClick={() => void prepareAll()}
    >
      {toPrepare.length > 1 || (!preparedDone && proposals.length > 1)
        ? t('Prepare all and estimate the cost')
        : t('Prepare and estimate the cost')}
    </Button>
  )
  let footer = prepareButton
  if (done) {
    footer = (
      <Button
        type='button'
        variant='outline'
        onClick={() => props.onOpenChange(false)}
      >
        {t('Close')}
      </Button>
    )
  } else if (preparedDone) {
    footer = (
      <>
        {toPrepare.length > 0 && prepareButton}
        <Button
          type='button'
          disabled={plans.length === 0 || preparing || registering}
          onClick={() => setConfirmOpen(true)}
        >
          {t('Start registration')}
        </Button>
      </>
    )
  }

  return (
    <Dialog
      open
      onOpenChange={props.onOpenChange}
      title={t('Prepare baselines in one click')}
      contentClassName='sm:max-w-3xl'
      footer={footer}
    >
      {body}
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Start registration')}
        desc={t('Register {{count}} models, about {{amount}} in total', {
          count: formatNumber(plans.length, locale),
          amount: formatUsd(total, locale),
        })}
        isLoading={registering}
        handleConfirm={() => void register()}
      >
        {sharesBaseline && (
          <Alert>
            <AlertDescription>
              {t(
                'Registering again replaces the baseline for every site name that uses it'
              )}
            </AlertDescription>
          </Alert>
        )}
      </ConfirmDialog>
    </Dialog>
  )
}
