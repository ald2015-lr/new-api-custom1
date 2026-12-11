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
import { useEffect, useState } from 'react'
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

import { planRegistration, startRegistration } from '../api'
import {
  REGISTRATION_CHANGE_KEYS,
  useBaselines,
} from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import {
  defaultNamesCount,
  fcQuestionsFor,
  geminiBlockedNames,
  namesSharingKey,
  raisedCap,
  registrationBlockers,
} from '../lib/registration'
import type {
  AuditTarget,
  Reference,
  RegistrationOptions,
  RegistrationPlan,
} from '../types'
import {
  RegistrationOptionsForm,
  type RegistrationInputs,
} from './registration-options-form'
import { RegistrationPlanView } from './registration-plan-view'
import { RegistrationProgress } from './registration-progress'

const ESTIMATE_CHANGED = 'The estimate has changed, please review it again'

type RegistrationDialogProps = {
  reference: Reference | null
  targets: AuditTarget[]
  onOpenChange: (open: boolean) => void
}

/** Names count → plan → confirm → progress of a baseline registration. */
export function RegistrationDialog(props: RegistrationDialogProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const reference = props.reference
  const referenceId = reference?.id ?? 0
  const modelKey = reference?.model_key ?? ''
  const [inputs, setInputs] = useState<RegistrationInputs | null>(null)
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [starting, setStarting] = useState(false)
  const [runId, setRunId] = useState<number | null>(null)
  const baselinesQuery = useBaselines(reference ? modelKey : null)

  useEffect(() => {
    setInputs(null)
    setRunId(null)
  }, [referenceId])

  // The stored defaults: POST /plan calls no upstream. Both plan queries
  // show a refusal in place (the server's message), so they do not toast.
  const defaultsQuery = useQuery({
    queryKey: ['fingerprint', 'plan', referenceId, 'defaults'],
    queryFn: () => planRegistration(referenceId, {}),
    enabled: reference != null,
    meta: { errorToast: false, errorPage: false },
  })
  const questionsPerBatch = defaultsQuery.data?.fc_questions_per_batch ?? 0
  const current: RegistrationInputs | null =
    inputs ??
    (defaultsQuery.data
      ? {
          namesCount: defaultNamesCount(props.targets, modelKey),
          maxUsd: defaultsQuery.data.options.max_usd ?? 0,
          kbfTargetItems: Number.NaN,
        }
      : null)
  const options: RegistrationOptions | null = current
    ? {
        fc_questions: fcQuestionsFor(current.namesCount, questionsPerBatch),
        max_usd: current.maxUsd,
        ...(Number.isNaN(current.kbfTargetItems)
          ? {}
          : { kbf_target_items: current.kbfTargetItems }),
      }
    : null
  const planKey = ['fingerprint', 'plan', referenceId, options]
  const planQuery = useQuery({
    queryKey: planKey,
    queryFn: () => planRegistration(referenceId, options ?? {}),
    enabled: reference != null && options != null && runId == null,
    meta: { errorToast: false, errorPage: false },
  })
  const plan = planQuery.data

  const start = async (shown: RegistrationPlan) => {
    setStarting(true)
    try {
      const response = await startRegistration(
        referenceId,
        shown.hash,
        shown.options
      )
      if (response.success && response.data && 'run_id' in response.data) {
        toast.success(getServerMessage(response) || t('Registration started'))
        setRunId(response.data.run_id)
        for (const queryKey of REGISTRATION_CHANGE_KEYS) {
          void queryClient.invalidateQueries({ queryKey })
        }
      } else if (response.message_key === ESTIMATE_CHANGED && response.data) {
        queryClient.setQueryData(planKey, response.data)
        toast.warning(t(ESTIMATE_CHANGED))
      } else {
        handleServerError(response, t('Failed to start the registration'))
      }
    } catch (error) {
      handleServerError(error, t('Failed to start the registration'))
    } finally {
      setStarting(false)
      setConfirmOpen(false)
    }
  }

  const sharing = namesSharingKey(props.targets, modelKey)
  const replacesActive =
    sharing.length > 0 &&
    (baselinesQuery.data?.items ?? []).some((b) => b.status === 'active')
  const blocked =
    reference?.source_type === 'official' && reference.vendor === 'google'
      ? geminiBlockedNames(props.targets, modelKey)
      : []
  const blockers = plan ? registrationBlockers(plan) : null

  // A refused plan (an option out of the server's bounds) keeps the options
  // on screen, so root can correct the option it names.
  let planView = <LoadingState size='sm' />
  if (planQuery.isError) {
    planView = (
      <Alert variant='destructive'>
        <AlertDescription className='flex flex-wrap items-center gap-2'>
          {getServerErrorMessage(planQuery.error)}
          <Button
            type='button'
            size='sm'
            variant='outline'
            onClick={() => void planQuery.refetch()}
          >
            {t('Retry')}
          </Button>
        </AlertDescription>
      </Alert>
    )
  } else if (plan) {
    planView = <RegistrationPlanView plan={plan} />
  }

  let body = <LoadingState />
  if (defaultsQuery.isError) {
    body = (
      <ErrorState
        description={getServerErrorMessage(defaultsQuery.error)}
        onRetry={() => void defaultsQuery.refetch()}
      />
    )
  } else if (runId != null) {
    body = (
      <RegistrationProgress
        runId={runId}
        plannedRequests={plan?.requests ?? 0}
      />
    )
  } else if (current) {
    body = (
      <div className='space-y-4'>
        <RegistrationOptionsForm
          value={current}
          fcQuestions={options?.fc_questions ?? 0}
          onChange={setInputs}
        />
        {replacesActive && (
          <Alert>
            <AlertDescription>
              {t(
                'Registering again replaces the baseline of every site name that uses it ({{names}} now).',
                { names: formatNumber(sharing.length, locale) }
              )}
            </AlertDescription>
          </Alert>
        )}
        {blocked.length > 0 && (
          <Alert variant='destructive'>
            <AlertDescription>
              {t(
                'Site names {{names}} cannot be audited on the Gemini path; their audits will be skipped once this baseline is active.',
                { names: blocked.join(', ') }
              )}
            </AlertDescription>
          </Alert>
        )}
        {planView}
        {plan && !plan.activates && (
          <p className='text-sm'>
            {t('This plan does not activate a baseline.')}
          </p>
        )}
        {blockers?.tooFewFCBatches && (
          <p className='text-destructive text-sm'>
            {t('Audits need at least two FC batches. Raise FC questions.')}
          </p>
        )}
        {plan && blockers?.overCap && (
          <div className='flex flex-wrap items-center gap-2 text-sm'>
            <span className='text-destructive'>
              {t('The estimate exceeds the spending cap.')}
            </span>
            <Button
              type='button'
              size='sm'
              variant='outline'
              onClick={() =>
                setInputs({ ...current, maxUsd: raisedCap(plan.cost_usd) })
              }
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

  const canStart =
    plan != null &&
    runId == null &&
    !planQuery.isFetching &&
    !blockers?.tooFewFCBatches &&
    !blockers?.overCap

  return (
    <Dialog
      open={reference != null}
      onOpenChange={props.onOpenChange}
      title={t('Plan registration')}
      description={modelKey}
      contentClassName='sm:max-w-3xl'
      footer={
        runId == null ? (
          <Button
            type='button'
            disabled={!canStart}
            onClick={() => setConfirmOpen(true)}
          >
            {t('Start registration')}
          </Button>
        ) : undefined
      }
    >
      {body}
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Start registration')}
        desc={t('Start registration? It spends up to {{max}}.', {
          max: formatUsd(plan?.max_usd, locale),
        })}
        isLoading={starting}
        handleConfirm={() => {
          if (plan) void start(plan)
        }}
      />
    </Dialog>
  )
}
