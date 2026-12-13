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

import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import { enableReadyTargets, getRegistrationQueue } from '../api'
import {
  REGISTRATION_CHANGE_KEYS,
  TARGET_CHANGE_KEYS,
  modelAuditKeys,
  useAuditMutation,
} from '../hooks/use-model-audit'
import { type SetupRequest, setupRequestsOf } from '../lib/registration'
import { messageText } from '../lib/server-refusal'
import { effectiveBaselineKey } from '../lib/status-rows'
import type { ModelAuditSectionProps } from '../section-meta'
import type { AdminOverview, AuditTarget, EnableReadyResult } from '../types'

type PendingEnableBannerProps = {
  overview: AdminOverview | undefined
  targets: AuditTarget[]
  /** Opens one-click setup for these site names of one audit group. */
  onPrepare: (request: SetupRequest) => void
  onOpenSection?: ModelAuditSectionProps['onOpenSection']
}

/**
 * Dropped registrations and "confirm again". The queue is read only when
 * the button is clicked: the Overview's first load stays at its five
 * requests and nothing polls on it.
 */
function DroppedRegistrations(props: {
  count: number
  targets: AuditTarget[]
  onPrepare: (request: SetupRequest) => void
  onOpenSection?: ModelAuditSectionProps['onOpenSection']
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const queryClient = useQueryClient()
  const [loading, setLoading] = useState(false)
  const estimateAgain = async () => {
    setLoading(true)
    try {
      const entries = await queryClient.fetchQuery({
        queryKey: modelAuditKeys.registrationQueue,
        queryFn: () => getRegistrationQueue({ fresh: true }),
        staleTime: 0,
        // This click shows its own failure; the page stays.
        meta: { errorToast: false, errorPage: false },
      })
      const keys = new Set(
        entries
          .filter((entry) => entry.status === 'dropped')
          .map((entry) => entry.model_key)
      )
      const sharing = props.targets.filter((target) =>
        keys.has(effectiveBaselineKey(target))
      )
      // One audit group at a time; without a site name of their models,
      // the queue in References says which they are.
      const request = setupRequestsOf(sharing)[0]
      if (request) props.onPrepare(request)
      else props.onOpenSection?.('references')
    } catch (error) {
      handleServerError(error, t('Failed to load'))
    } finally {
      setLoading(false)
    }
  }
  return (
    <div className='flex flex-wrap items-center gap-2'>
      <span>
        {t(
          '{{count}} queued registrations did not start because their cost changed; confirm them again',
          { count: formatNumber(props.count, locale) }
        )}
      </span>
      <Button
        type='button'
        size='sm'
        variant='outline'
        disabled={loading}
        onClick={() => void estimateAgain()}
      >
        {t('Estimate again')}
      </Button>
    </div>
  )
}

/**
 * Names whose deep comparison waits for a baseline (spec 4.4): how many
 * are ready, a one-click start, and the registrations still queued for
 * them. Names with quick checks only never appear here.
 */
export function PendingEnableBanner(props: PendingEnableBannerProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [failed, setFailed] = useState<EnableReadyResult['failed']>([])
  const enable = useAuditMutation({
    mutationFn: () => enableReadyTargets(),
    invalidates: [...TARGET_CHANGE_KEYS, ...REGISTRATION_CHANGE_KEYS],
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const targets = props.overview?.targets
  const queue = props.overview?.registration_queue
  const ready = targets?.ready_to_enable ?? 0
  const waiting = Math.max(0, (targets?.pending_enable ?? 0) - ready)
  const queued = queue?.queued ?? 0
  const dropped = queue?.dropped_recently ?? 0
  // Names still waiting for a baseline, for one-click setup: one button
  // per audit group, since setup looks up channels in one group.
  const waitingRequests = setupRequestsOf(
    props.targets.filter(
      (target) => target.pending_enable && target.ready !== true
    )
  )
  if (ready === 0 && waiting === 0 && queued === 0 && dropped === 0) {
    return null
  }

  return (
    <Alert>
      <AlertDescription className='space-y-2'>
        {ready > 0 && (
          <div className='flex flex-wrap items-center gap-2'>
            <span className='font-medium'>
              {t('Deep comparison: {{n}} names are ready to start', {
                n: formatNumber(ready, locale),
              })}
            </span>
            <Button
              type='button'
              size='sm'
              disabled={enable.isPending}
              onClick={() =>
                enable.mutate(undefined, {
                  onSuccess: (response) =>
                    setFailed(response.data?.failed ?? []),
                })
              }
            >
              {t('Enable all')}
            </Button>
            {props.overview?.enabled && (
              <span className='text-muted-foreground'>
                {t(
                  'Daily audits start after enabling, within the daily audit cap'
                )}
              </span>
            )}
          </div>
        )}
        {failed.length > 0 && (
          <ul className='text-destructive list-disc ps-4'>
            {failed.map((item) => (
              <li key={item.id}>
                <span className='font-mono'>{item.public_name}</span>:{' '}
                {messageText(t, item.error)}
              </li>
            ))}
          </ul>
        )}
        {waiting > 0 && (
          <div className='flex flex-wrap items-center gap-2'>
            <span className='text-muted-foreground'>
              {t(
                '{{n}} names with deep comparison are waiting for a baseline',
                {
                  n: formatNumber(waiting, locale),
                }
              )}
            </span>
            {waitingRequests.map((request) => (
              <Button
                key={request.auditGroup}
                type='button'
                size='sm'
                variant='outline'
                onClick={() => props.onPrepare(request)}
              >
                {waitingRequests.length > 1
                  ? t('Prepare baselines in one click: group {{group}}', {
                      group: request.auditGroup || 'default',
                    })
                  : t('Prepare baselines in one click')}
              </Button>
            ))}
          </div>
        )}
        {queued > 0 && (
          <p>
            {t(
              '{{count}} models are queued for registration and start one after another',
              { count: formatNumber(queued, locale) }
            )}
          </p>
        )}
        {dropped > 0 && (
          <DroppedRegistrations
            count={dropped}
            targets={props.targets}
            onPrepare={props.onPrepare}
            onOpenSection={props.onOpenSection}
          />
        )}
      </AlertDescription>
    </Alert>
  )
}
