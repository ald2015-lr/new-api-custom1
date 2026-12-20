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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Activity, Loader2 } from 'lucide-react'
import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { probePerfModel } from '@/features/performance-metrics/api'
import { formatLatency } from '@/features/performance-metrics/lib/format'
import type { PerfProbeResult } from '@/features/performance-metrics/types'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  holdsAdminPermission,
} from '@/lib/admin-permissions'
import {
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

/**
 * A channel's result as the status counts it: an upstream's rejection, such
 * as a 400, failed the test but is a successful call.
 */
function ProbeResultBadge(props: { result: PerfProbeResult }) {
  const { t } = useTranslation()
  if (props.result.success) {
    return (
      <StatusBadge label={t('Success')} variant='success' copyable={false} />
    )
  }
  if (props.result.counts_as_success) {
    return (
      <StatusBadge
        label={t('Answered (rejected upstream)')}
        variant='success'
        copyable={false}
      />
    )
  }
  return <StatusBadge label={t('Failed')} variant='danger' copyable={false} />
}

/**
 * 「立即检测」 for administrators holding channel:operate: one real test
 * request to each enabled channel of the model (at most 10), with each
 * channel's result. The outcomes count in the model's status at once, so the
 * status bars and the drawer metrics are read again; channel status is never
 * changed.
 */
export function ModelPerfProbe(props: { modelName: string }) {
  const { t } = useTranslation()
  const user = useAuthStore((state) => state.auth.user)
  const queryClient = useQueryClient()
  const summaryId = useId()
  const probe = useMutation({
    mutationFn: async () =>
      requireServerSuccess(await probePerfModel(props.modelName)),
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: ['perf-metrics-summary'],
      })
      void queryClient.invalidateQueries({
        queryKey: ['perf-metrics', props.modelName],
      })
    },
    // Refusals and failures are shown next to the button instead.
    meta: { errorToast: false },
  })

  if (
    !holdsAdminPermission(
      user,
      ADMIN_PERMISSION_RESOURCES.CHANNEL,
      ADMIN_PERMISSION_ACTIONS.OPERATE
    )
  ) {
    return null
  }

  const results = probe.data?.data?.results ?? []
  // Counted as the status counts them: an upstream's rejection is a
  // successful call.
  const succeeded = results.filter(
    (result) => result.success || result.counts_as_success
  ).length
  const skipped = probe.data?.data?.skipped_channels ?? 0

  return (
    <div className='bg-muted/20 rounded-lg border p-3'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <p className='text-muted-foreground min-w-0 flex-[1_1_16rem] text-xs'>
          {t(
            'Sends one real request to each enabled channel of this model (at most 10). Channel status is not changed.'
          )}
        </p>
        <Button
          type='button'
          variant='outline'
          size='sm'
          disabled={probe.isPending}
          onClick={() => probe.mutate()}
        >
          {probe.isPending ? (
            <Loader2 aria-hidden className='size-3.5 animate-spin' />
          ) : (
            <Activity aria-hidden className='size-3.5' />
          )}
          {probe.isPending ? t('Checking') : t('Check now')}
        </Button>
      </div>
      <div
        aria-live='polite'
        className='flex flex-col gap-2 [&:not(:empty)]:mt-3'
      >
        {probe.isError && (
          <p role='alert' className='text-destructive text-sm'>
            {getServerErrorMessage(probe.error)}
          </p>
        )}
        {probe.isSuccess && (
          <>
            <div className='flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm'>
              <span id={summaryId} className='font-medium'>
                {t('{{ok}} of {{total}} channels succeeded', {
                  ok: succeeded,
                  total: results.length,
                })}
              </span>
              {skipped > 0 && (
                <span className='text-muted-foreground'>
                  {t('Channels not checked: {{count}}', { count: skipped })}
                </span>
              )}
            </div>
            {/* A list rather than a table: upstream errors run to 1000 bytes
                and must wrap in full, not truncate. */}
            <ul
              aria-labelledby={summaryId}
              className='bg-background divide-y rounded-lg border'
            >
              {results.map((result) => (
                <li
                  key={result.channel_id}
                  className='flex flex-col gap-1 px-3 py-2'
                >
                  <div className='flex flex-wrap items-center gap-x-2 gap-y-1'>
                    <span className='text-sm font-medium'>
                      {result.channel_name}
                    </span>
                    <span className='text-muted-foreground font-mono text-xs'>
                      #{result.channel_id}
                    </span>
                    <ProbeResultBadge result={result} />
                    {result.latency_ms > 0 && (
                      <span className='text-muted-foreground ml-auto font-mono text-xs tabular-nums'>
                        {formatLatency(result.latency_ms)}
                      </span>
                    )}
                  </div>
                  {(result.message_key || result.message) && (
                    <p className='text-muted-foreground text-xs [overflow-wrap:anywhere] whitespace-pre-wrap'>
                      {/* Upstream text is shown as written, never looked up. */}
                      {result.message_key
                        ? t(result.message_key, result.message_params)
                        : result.message}
                    </p>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
    </div>
  )
}
