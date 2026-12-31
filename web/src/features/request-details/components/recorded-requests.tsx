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
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQueryClient,
} from '@tanstack/react-query'
import { RefreshCw, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { logTokenName } from '@/features/usage-logs/lib/format'
import { useDebounce } from '@/hooks/use-debounce'
import { toIntlLocale } from '@/i18n/languages'
import {
  formatLogQuota,
  formatNumber,
  formatTimestampToDate,
} from '@/lib/format'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { cn } from '@/lib/utils'

import { deleteRequestDetails, getRequestDetails } from '../api'
import { REQUEST_DETAIL_USERS_KEY } from '../hooks/use-request-detail-user'
import type { RequestDetailSummary, RequestDetailUser } from '../types'
import { RequestDetailDialog } from './request-detail-dialog'

/** How often the list looks for the first request, in milliseconds. */
const FIRST_REQUEST_INTERVAL = 5_000

/** The requests of a user that were saved, the newest first. */
export function RecordedRequests(props: {
  user: { id: number; username: string }
  state?: RequestDetailUser
  canDelete: boolean
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [modelInput, setModelInput] = useState('')
  const [status, setStatus] = useState<'' | 'error'>('')
  // The record stays set while its dialog closes.
  const [selected, setSelected] = useState(0)
  const [selectedOpen, setSelectedOpen] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const model = useDebounce(modelInput.trim(), 300)
  const userId = props.user.id
  const filtered = model !== '' || status !== ''
  const enabled = props.state?.enabled === true

  const query = useInfiniteQuery({
    queryKey: ['request-details', userId, model, status],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      getRequestDetails(
        { user_id: userId, before: pageParam, model, status },
        signal
      ),
    getNextPageParam: (page) => page.next || undefined,
    placeholderData: keepPreviousData,
    refetchInterval: ({ state }) =>
      enabled && !filtered && state.data?.pages[0]?.items.length === 0
        ? FIRST_REQUEST_INTERVAL
        : false,
    // The dialog shows the failure itself.
    meta: { errorToast: false, errorPage: false },
  })
  const deletion = useMutation({
    mutationFn: () => deleteRequestDetails(userId),
    onSuccess: ({ deleted }) => {
      toast.success(t('Deleted detailed logs: {{count}}', { count: deleted }))
      setConfirming(false)
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: REQUEST_DETAIL_USERS_KEY })
      void queryClient.invalidateQueries({
        queryKey: ['request-details', userId],
      })
    },
  })
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: REQUEST_DETAIL_USERS_KEY })
    void query.refetch()
  }

  const items = query.data?.pages.flatMap((page) => page.items) ?? []
  // The filter can leave none of them.
  const hasRecords = items.length > 0 || (props.state?.records ?? 0) > 0
  const errorText =
    query.isError &&
    getServerErrorMessage(query.error, t('Please try again later.'))
  let content
  if (items.length > 0) {
    content = (
      <>
        <ul
          aria-label={t('Requests')}
          aria-busy={query.isPlaceholderData}
          className={cn(
            'divide-y rounded-lg border transition-opacity',
            query.isPlaceholderData && 'opacity-40'
          )}
        >
          {items.map((item) => (
            <RecordedRequest
              key={item.id}
              item={item}
              onOpen={() => {
                setSelected(item.id)
                setSelectedOpen(true)
              }}
            />
          ))}
        </ul>
        {errorText && (
          <p role='alert' className='text-destructive text-sm'>
            {errorText}
          </p>
        )}
        {query.hasNextPage && (
          <Button
            type='button'
            variant='outline'
            className='w-full'
            disabled={query.isFetching}
            onClick={() => void query.fetchNextPage()}
          >
            {t('Load more')}
          </Button>
        )}
      </>
    )
  } else if (query.isLoading) {
    content = <LoadingState />
  } else if (errorText) {
    content = (
      <ErrorState
        title={t('Failed to load')}
        description={errorText}
        onRetry={() => void query.refetch()}
      />
    )
  } else if (filtered) {
    content = (
      <EmptyState
        title={t('No matches found')}
        description={t('No saved request matches the filter.')}
      />
    )
  } else if (enabled) {
    content = (
      <EmptyState
        title={t('Waiting for the first request')}
        description={t('The next request of this user will be listed here.')}
      />
    )
  } else {
    content = (
      <EmptyState
        title={t('Nothing saved yet')}
        description={t(
          'Detailed logs are off for this user, so no requests are saved.'
        )}
      />
    )
  }

  return (
    <>
      {(items.length > 0 || filtered || enabled) && (
        <div className='flex flex-wrap items-center gap-2'>
          <Input
            type='search'
            autoComplete='off'
            className='basis-full sm:min-w-40 sm:flex-1 sm:basis-0'
            aria-label={t('Filter by model name')}
            placeholder={t('Filter by model name...')}
            value={modelInput}
            onChange={(event) => setModelInput(event.target.value)}
          />
          <Tabs
            value={status || 'all'}
            onValueChange={(value) => setStatus(value === 'error' ? value : '')}
          >
            <TabsList aria-label={t('Status')}>
              <TabsTrigger value='all' className='px-3'>
                {t('All')}
              </TabsTrigger>
              <TabsTrigger value='error' className='px-3'>
                {t('Failed')}
              </TabsTrigger>
            </TabsList>
          </Tabs>
          <Button
            type='button'
            variant='outline'
            size='icon'
            aria-label={t('Refresh')}
            disabled={query.isFetching}
            onClick={refresh}
          >
            <RefreshCw
              aria-hidden='true'
              className={cn(query.isRefetching && 'animate-spin')}
            />
          </Button>
          {props.canDelete && hasRecords && (
            <Button
              type='button'
              variant='destructive'
              onClick={() => setConfirming(true)}
            >
              <Trash2 aria-hidden='true' />
              {t('Delete saved logs')}
            </Button>
          )}
        </div>
      )}
      {content}
      {selected > 0 && (
        <RequestDetailDialog
          open={selectedOpen}
          onOpenChange={setSelectedOpen}
          source={{ id: selected }}
        />
      )}
      <ConfirmDialog
        open={confirming}
        onOpenChange={(open) => !deletion.isPending && setConfirming(open)}
        title={t('Delete the saved logs of {{username}}?', {
          username: props.user.username,
        })}
        desc={t(
          'All saved requests and answers of this user are deleted for good. The switch stays as it is.'
        )}
        confirmText={t('Delete')}
        destructive
        isLoading={deletion.isPending}
        handleConfirm={() => deletion.mutate()}
      />
    </>
  )
}

function RecordedRequest(props: {
  item: RequestDetailSummary
  onOpen: () => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { item } = props
  const counted = (value: string) => (item.billed ? value : '—')
  const facts = [
    {
      label: t('Duration'),
      value: `${formatNumber(item.duration_ms, locale)} ms`,
    },
    {
      label: t('Input'),
      value: counted(formatNumber(item.prompt_tokens, locale)),
    },
    {
      label: t('Output'),
      value: counted(formatNumber(item.completion_tokens, locale)),
    },
    { label: t('Cost'), value: counted(formatLogQuota(item.quota)) },
    { label: t('API Key'), value: logTokenName(item, t) || '—' },
  ]

  return (
    <li className='hover:bg-muted/50 relative space-y-1 p-3'>
      <div className='flex flex-wrap items-center gap-x-2 gap-y-1'>
        <Button
          type='button'
          variant='link'
          aria-haspopup='dialog'
          // The whole entry opens it.
          className='text-foreground h-auto min-w-0 shrink px-0 py-0 text-left [overflow-wrap:anywhere] whitespace-normal after:absolute after:inset-0'
          onClick={props.onOpen}
        >
          {item.model_name || t('Unknown model')}
        </Button>
        <StatusBadge
          label={String(item.status_code)}
          variant={item.status_code >= 400 ? 'danger' : 'success'}
          copyable={false}
        />
        <span className='text-muted-foreground ml-auto text-xs tabular-nums'>
          {formatTimestampToDate(item.created_at)}
        </span>
      </div>
      <dl className='flex flex-wrap gap-x-4 gap-y-0.5 text-xs'>
        {facts.map((fact) => (
          <div key={fact.label} className='flex min-w-0 gap-1'>
            <dt className='text-muted-foreground shrink-0'>{fact.label}</dt>
            <dd className='min-w-0 [overflow-wrap:anywhere] tabular-nums'>
              {fact.value}
            </dd>
          </div>
        ))}
      </dl>
    </li>
  )
}
