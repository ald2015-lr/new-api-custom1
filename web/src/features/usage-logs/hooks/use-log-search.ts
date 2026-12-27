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
  hashKey,
  useInfiniteQuery,
  useIsFetching,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query'
import { useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { getAllLogs, getUserLogs } from '../api'
import type { LogsViewAccess } from '../components/usage-logs-provider'
import { DEFAULT_LOGS_DATA } from '../constants'
import {
  buildApiParams,
  fetchLogsByCategory,
  isLogSearchStep,
} from '../lib/utils'
import type { LogCategory, LogSearchStep, LogsPage } from '../types'

type Answer = LogsPage | LogSearchStep
/** Where a step begins; null is the beginning of the page. */
type StepStart = { cursor: string; limit: number } | null
type Answers = InfiniteData<Answer, StepStart>

interface LogSearchOptions {
  logCategory: LogCategory
  viewAccess: LogsViewAccess
  hideRechargeTypes: boolean
  canSeeUserIps: boolean
  pageIndex: number
  pageSize: number
  /** The URL search: it holds every filter. */
  searchParams: Record<string, unknown>
}

/**
 * The answers that make up a page. An older server beside the new ones knows no
 * steps: it answers with the whole page, also when it is asked for the rest.
 */
function answersOfPage(answers: Answer[]): Answer[] {
  const last = answers.at(-1)
  return last && !isLogSearchStep(last) ? [last] : answers
}

function countRows(answers: Answer[]): number {
  return answers.reduce((sum, answer) => sum + answer.items.length, 0)
}

/**
 * What follows the logs of a page: the cursor of the next page, or '' after the
 * last one. It is undefined while the page is not full, and for whole pages.
 */
function endOfPage(answers: Answer[], pageSize: number): string | undefined {
  const last = answers.at(-1)
  if (!last || !isLogSearchStep(last)) return undefined
  if (last.next !== '' && countRows(answers) < pageSize) return undefined
  return last.next
}

/**
 * Whether a page of logs is read. A search that goes further back does not
 * count: nothing keeps the reader from beginning another one meanwhile.
 */
export function useIsReadingLogs(): boolean {
  return (
    useIsFetching({
      queryKey: ['logs'],
      predicate: (query) => !query.state.fetchMeta?.fetchMore,
    }) > 0
  )
}

/** Reads the logs shown, their total and their statistics again. */
export function searchLogsAgain(queryClient: QueryClient) {
  // A page that was searched in steps begins from the newest logs, instead of
  // repeating every step before it shows anything.
  const inSteps = queryClient.getQueryCache().findAll({
    queryKey: ['logs'],
    predicate: (query) =>
      ((query.state.data as Answers | undefined)?.pages?.length ?? 0) > 1,
  })
  void queryClient.resetQueries({
    queryKey: ['logs'],
    predicate: (query) => inSteps.includes(query),
  })
  void queryClient.invalidateQueries({
    queryKey: ['logs'],
    predicate: (query) => !inSteps.includes(query),
  })
  void queryClient.invalidateQueries({ queryKey: ['logs-total'] })
  void queryClient.invalidateQueries({ queryKey: ['usage-logs-stats'] })
}

/**
 * Reads a page of logs. The usage logs are searched back in time, a few seconds
 * per request: the page shows what was found, and the search goes on by itself
 * while that is nothing. Their total is counted apart, so that the page does not
 * wait for it. The other logs, and an older server, answer whole pages.
 */
export function useLogSearch(options: LogSearchOptions) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const {
    logCategory,
    viewAccess,
    hideRechargeTypes,
    canSeeUserIps,
    pageIndex,
    pageSize,
  } = options
  const isAdmin = viewAccess !== 'self'
  const { page: _page, pageSize: _size, ...filters } = options.searchParams
  const searchKey = [
    logCategory,
    viewAccess,
    hideRechargeTypes,
    canSeeUserIps,
    filters,
  ]
  // Where the pages of this search begin: each right after the page before as it
  // was shown, whatever arrived since. A page that was read with another
  // beginning is another page, or the logs in between would be on neither.
  const [opened, setOpened] = useState<{
    search: string
    starts: Record<number, string | undefined>
  }>({ search: '', starts: {} })
  const search = hashKey([...searchKey, pageSize])
  const start = opened.search === search ? opened.starts[pageIndex] : undefined
  const queryKey = ['logs', ...searchKey, pageSize, pageIndex, start, t]

  const query = useInfiniteQuery({
    queryKey,
    initialPageParam: null as StepStart,
    queryFn: async ({ pageParam, signal }): Promise<Answer> => {
      const result = await fetchLogsByCategory({
        logCategory,
        isAdmin,
        page: pageIndex + 1,
        pageSize,
        searchParams: filters,
        hideRechargeTypes,
        canSeeUserIps,
        step: pageParam ?? { cursor: start },
        signal,
      })
      if (!result?.success) {
        throw createServerError(result, t('Failed to load logs'))
      }
      return result.data || DEFAULT_LOGS_DATA
    },
    getNextPageParam: (last, answers) =>
      isLogSearchStep(last) && endOfPage(answers, pageSize) === undefined
        ? { cursor: last.next, limit: pageSize - countRows(answers) }
        : undefined,
    placeholderData: (previousData, previousQuery) => {
      if (
        previousQuery?.queryKey[1] === logCategory &&
        previousQuery.queryKey[2] === viewAccess
      ) {
        return previousData
      }
      return undefined
    },
  })

  const pages = query.data?.pages
  const answers = useMemo(() => answersOfPage(pages ?? []), [pages])
  const logs = useMemo(
    () => answers.flatMap((answer): unknown[] => answer.items),
    [answers]
  )
  const last = answers.at(-1)
  const rows = logs.length
  const { isPlaceholderData, isFetching, isFetchingNextPage, hasNextPage } =
    query
  // The page is not full, and older logs were not searched yet.
  const unfinished = hasNextPage && !isPlaceholderData

  // The first answer of the search that was stopped: a new one starts again.
  const [stoppedAt, setStoppedAt] = useState<Answer | null>(null)
  const stopped = stoppedAt !== null && stoppedAt === answers[0]
  const goesOn = unfinished && rows === 0 && !stopped && !query.isError
  const fetchNextPage = query.fetchNextPage
  useEffect(() => {
    if (goesOn && !isFetching) void fetchNextPage()
  }, [goesOn, isFetching, fetchNextPage])

  const end = isPlaceholderData ? undefined : endOfPage(answers, pageSize)
  useEffect(() => {
    setOpened((before) => {
      const starts = before.search === search ? before.starts : {}
      const next = end || undefined
      return starts[pageIndex + 1] === next && before.search === search
        ? before
        : { search, starts: { ...starts, [pageIndex + 1]: next } }
    })
  }, [search, pageIndex, end])
  const totalQuery = useQuery({
    queryKey: ['logs-total', ...searchKey],
    enabled: end !== undefined && end !== '',
    staleTime: 60 * 1000,
    // The list works without it.
    meta: { errorToast: false, errorPage: false },
    retry: false,
    queryFn: async ({ signal }) => {
      const params = buildApiParams({
        page: 1,
        pageSize: 1,
        searchParams: filters,
        isAdmin,
        hideRechargeTypes,
        canSeeUserIps,
      })
      params.count = 'only'
      const { data } = requireServerSuccess(
        isAdmin
          ? await getAllLogs(params, signal)
          : await getUserLogs(params, signal)
      )
      // Also of an older server, which sends a page with it.
      return data && !isLogSearchStep(data)
        ? { total: data.total, capped: data.total_capped === true }
        : null
    },
  })

  let total: { count: number; capped: boolean; pending: boolean }
  const before = pageIndex * pageSize
  if (last && !isLogSearchStep(last)) {
    total = {
      count: last.total,
      capped: last.total_capped === true,
      pending: false,
    }
  } else if (end === '' && (rows > 0 || pageIndex === 0)) {
    total = { count: before + rows, capped: false, pending: false }
  } else {
    const counted = totalQuery.data
    // This page and the first log of the next are there in any case.
    const least = end ? before + rows + 1 : 0
    total = {
      count: Math.max(counted?.total ?? 0, least, unfinished ? rows : 0),
      capped: !counted || counted.capped || end === '' || unfinished,
      pending: !counted && !totalQuery.isError && !unfinished && end !== '',
    }
  }

  return {
    logs,
    rejectTexts: last?.reject_texts,
    total,
    /** Whether another page follows; undefined when the answer does not say. */
    hasNextPage: end === undefined && !unfinished ? undefined : Boolean(end),
    /** Nothing was read yet, or nothing found and the search goes on. */
    isLoading: query.isLoading || (isFetching && !query.data) || goesOn,
    /** The logs shown are read again, or are those of another page. */
    isRefreshing: isFetching && !isFetchingNextPage,
    /** The logs shown say nothing about the size of this page. */
    isProvisional: !pages || isPlaceholderData || unfinished,
    /** The search of a page that is not full; null when there is none. */
    progress:
      unfinished && last && isLogSearchStep(last)
        ? { searchedTo: last.searched_to, searching: isFetching || goesOn }
        : null,
    goOn: () => {
      setStoppedAt(null)
      void fetchNextPage()
    },
    stop: () => {
      setStoppedAt(answers[0] ?? null)
      void queryClient.cancelQueries({ queryKey, exact: true })
    },
    error: query.isError && !query.data ? query.error : null,
    refetch: () => void query.refetch(),
  }
}
