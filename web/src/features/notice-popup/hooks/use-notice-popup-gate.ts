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
import { focusManager, hashKey, useQueryClient } from '@tanstack/react-query'
import { useRouterState } from '@tanstack/react-router'
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ComponentType,
} from 'react'

import { loadMarkdown } from '@/components/markdown-loader'
import { readBannerNotice } from '@/lib/banner-notice'
import { isServerErrorCancelled } from '@/lib/server-error-message'
import {
  readCachedStatus,
  STATUS_QUERY_KEY,
  statusQueryOptions,
  type StatusData,
} from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'
import type { useNotificationStore } from '@/stores/notification-store'

import {
  acknowledgeNoticePopup,
  getAccountSeenRevision,
  getLiveNotices,
  getNoticePopupContent,
} from '../api'
import type { NoticePopupDialogProps } from '../components/notice-popup-dialog'
import { NOTICE_POPUP_ACK_STORAGE_KEY } from '../constants'
import {
  ackRecordUserRevision,
  isSameAckRecord,
  readAckRecord,
  withUserRevision,
  writeAckRecord,
} from '../lib/ack-storage'
import {
  decideNoticePopup,
  isNoticePopupSuppressed,
  readNoticePopupDescriptor,
} from '../lib/decision'
import type {
  NoticePopupContent,
  NoticePopupDecision,
  NoticePopupDescriptor,
} from '../types'

// How long to wait before asking once more for a text that did not match
// the status (a node that has not picked up the publish yet).
const CONTENT_MISMATCH_RETRY_MS = 3000
// A visible page asks the server which popup is live and which banner shows
// this often, so an open tab sees a change without a reload.
const NOTICE_POPUP_CHECK_INTERVAL_MS = 60_000
// At most one check this often, counted from the start of the last one (the
// page load counts as one: main.tsx has just fetched the status).
const NOTICE_POPUP_CHECK_MIN_GAP_MS = 15_000

const STATUS_QUERY_HASH = hashKey(STATUS_QUERY_KEY)

type NoticePopupState = {
  revision: number
  content: string
  /**
   * Whether the popup shows the System Notice: only then does closing it
   * mark the bell's notice read (an announcement popup leaves the Notice
   * as it was).
   */
  isNotice: boolean
  publishedAt: number
  open: boolean
  /**
   * Counts the openings on this page; the dialog's key, so that every
   * opening (another account on the same revision included) starts locked.
   */
  opening: number
}

type NoticePopupGate = {
  popup: NoticePopupState | null
  Dialog: ComponentType<NoticePopupDialogProps> | null
  acknowledge: () => void
}

function syncKey(userId: number, revision: number): string {
  return `${userId}:${revision}`
}

/**
 * Decides whether the System Notice popup opens on this page, checks once a
 * minute while the page is visible for a newer publish or a changed banner
 * notice, loads the popup without any loading or error UI (nobody asked for
 * it), and records the close for the browser and the signed-in account.
 */
export function useNoticePopupGate(): NoticePopupGate {
  const queryClient = useQueryClient()
  // The status is read from the query cache, which main.tsx fills from the
  // network (never from the localStorage snapshot). Not useQuery: the gate
  // would be the first query observer in the entry chunks, and every first
  // load would download it.
  const subscribeStatus = useCallback(
    (onChange: () => void) =>
      queryClient.getQueryCache().subscribe((event) => {
        if (event.query.queryHash === STATUS_QUERY_HASH) onChange()
      }),
    [queryClient]
  )
  const statusData = useSyncExternalStore(subscribeStatus, () =>
    queryClient.getQueryData<StatusData | null>(STATUS_QUERY_KEY)
  )
  const userId = useAuthStore((s) => s.auth.user?.id ?? null)
  const seenRevision = useAuthStore(
    (s) => s.auth.user?.notice_popup_seen_revision ?? 0
  )
  const suppressed = useRouterState({
    select: (s) => isNoticePopupSuppressed(s.matches.map((m) => m.routeId)),
  })
  const [record, setRecord] = useState(readAckRecord)
  const [popup, setPopup] = useState<NoticePopupState | null>(null)
  const [Dialog, setDialog] =
    useState<ComponentType<NoticePopupDialogProps> | null>(null)
  // Counts loads cancelled by a session or account change; the decision is
  // made again afterwards for whoever is here now.
  const [cancelledLoads, setCancelledLoads] = useState(0)
  // Counts the checks the server answered; a popup that failed to load is
  // tried again after each.
  const [completedChecks, setCompletedChecks] = useState(0)
  // The newest revision this page has gone by: adopted from the status, or
  // closed in another tab. Each publish takes a larger revision, so an older
  // one comes from a node or a tab that has not caught up yet: it never
  // opens here, a check that answers it changes nothing, and closing it does
  // not write over the newer close. Turning the popup off keeps the
  // revision, so turning it on again still opens it.
  const [newest, setNewest] = useState(0)

  const statusDescriptor = useMemo(
    () => readNoticePopupDescriptor(statusData),
    [statusData]
  )
  const descriptor = useMemo(
    () =>
      statusDescriptor && statusDescriptor.revision >= newest
        ? statusDescriptor
        : null,
    [statusDescriptor, newest]
  )
  // While a sign-in is being checked the visitor is not known yet: decide
  // nothing rather than treat a signed-in user as anonymous.
  const authChecking = useAuthStore((s) => s.auth.bootstrapState === 'checking')
  const decision = useMemo(
    () =>
      decideNoticePopup({
        descriptor: authChecking ? null : descriptor,
        user: userId === null ? null : { id: userId, seenRevision },
        record,
        suppressed,
      }),
    [authChecking, descriptor, userId, seenRevision, record, suppressed]
  )

  const mountedRef = useRef(true)
  const recordRef = useRef(record)
  const popupRef = useRef(popup)
  const latestRef = useRef<{
    decision: NoticePopupDecision
    revision: number | undefined
  }>({ decision, revision: descriptor?.revision })
  // The same revision, for the callbacks.
  const newestRef = useRef(newest)
  // Per page load: the revisions being loaded, and the (user, revision)
  // pairs already sent to the server.
  const loadingRef = useRef(new Set<number>())
  const syncedRef = useRef(new Set<string>())
  // Loaded with the popup, so the bell's store stays out of the entry chunk.
  const notificationStoreRef = useRef<typeof useNotificationStore | null>(null)

  useEffect(() => {
    recordRef.current = record
    popupRef.current = popup
    latestRef.current = { decision, revision: descriptor?.revision }
  })

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    if (!descriptor || descriptor.revision <= newestRef.current) return
    newestRef.current = descriptor.revision
    setNewest(descriptor.revision)
  }, [descriptor])

  // What a query observer with refetchOnWindowFocus would do: fetch the
  // status when it is missing or stale on mount (joining the request main.tsx
  // started), whenever the tab is shown again once it is five minutes old,
  // and after the cache was cleared for a new session.
  useEffect(() => {
    const refreshStatus = () => {
      // Never garbage-collected, like a query with an observer: a page with
      // no other status consumer would otherwise lose it, and fetch it
      // again, every half hour.
      queryClient
        .fetchQuery({ ...statusQueryOptions, gcTime: Infinity })
        .catch(() => {
          /* No status, no popup; the query reports its own failure. */
        })
    }
    refreshStatus()
    const unsubscribeCache = queryClient.getQueryCache().subscribe((event) => {
      if (
        event.type === 'removed' &&
        event.query.queryHash === STATUS_QUERY_HASH
      ) {
        // After the clear that removed it has finished.
        queueMicrotask(refreshStatus)
      }
    })
    const unsubscribeFocus = focusManager.subscribe((focused) => {
      if (focused) refreshStatus()
    })
    return () => {
      unsubscribeCache()
      unsubscribeFocus()
    }
  }, [queryClient])

  // Ask the server which popup is live and which banner shows, every minute
  // while the page is visible and as soon as it is shown again. A different
  // answer refetches the status, which stays the one source of both; an
  // answer that confirms the popup retries one that failed to load. No answer
  // (an older server, 429, offline) is silent: the next check asks again.
  useEffect(() => {
    let active = true
    let lastCheckAt = Date.now()
    const check = () => {
      if (document.visibilityState === 'hidden') return
      const now = Date.now()
      // A clock set back counts as time passed, or no check would run until
      // it caught up again.
      if (
        now >= lastCheckAt &&
        now - lastCheckAt < NOTICE_POPUP_CHECK_MIN_GAP_MS
      ) {
        return
      }
      lastCheckAt = now
      getLiveNotices()
        .then(({ popup: live, banner }) => {
          if (!active) return
          const status = queryClient.getQueryData<StatusData | null>(
            STATUS_QUERY_KEY
          )
          const current = readNoticePopupDescriptor(status)
          const changed =
            live === null || current === null
              ? live !== current
              : live.revision !== current.revision ||
                live.version !== current.version ||
                live.publishedAt !== current.publishedAt
          // An older revision comes from a node that has not caught up yet:
          // not a change.
          const behind = live !== null && live.revision < newestRef.current
          if (!changed || behind) setCompletedChecks((n) => n + 1)
          // Until a status has answered, the banner is the last visit's.
          const bannerChanged =
            banner !== readBannerNotice(status ?? readCachedStatus())
          if (behind || (!changed && !bannerChanged)) return
          // Not the status refresh on focus: that one waits five minutes.
          // Silent, like the check: nobody asked for it.
          queryClient
            .fetchQuery({
              ...statusQueryOptions,
              staleTime: 0,
              gcTime: Infinity,
              meta: { ...statusQueryOptions.meta, errorToast: false },
            })
            .finally(() => {
              // A fetch leaves the options it was given on the query, and a
              // later invalidation refetches with them: put the usual ones
              // back so that one's failure still shows its toast.
              queryClient
                .getQueryCache()
                .get<
                  StatusData | null,
                  Error,
                  StatusData | null,
                  typeof STATUS_QUERY_KEY
                >(STATUS_QUERY_HASH)
                ?.setOptions(
                  queryClient.defaultQueryOptions({
                    ...statusQueryOptions,
                    gcTime: Infinity,
                  })
                )
            })
            .catch(() => {
              /* No status, no change; the next check asks again. */
            })
        })
        .catch(() => {
          /* No answer: the next check asks again. */
        })
    }
    const timer = window.setInterval(check, NOTICE_POPUP_CHECK_INTERVAL_MS)
    const unsubscribeFocus = focusManager.subscribe((focused) => {
      if (focused) check()
    })
    return () => {
      active = false
      window.clearInterval(timer)
      unsubscribeFocus()
    }
  }, [queryClient])

  const saveRecord = useCallback(
    (next: NoticePopupDecision & { kind: 'record' | 'sync' }) => {
      if (isSameAckRecord(next.record, recordRef.current)) return
      writeAckRecord(next.record)
      recordRef.current = next.record
      setRecord(next.record)
    },
    []
  )

  // A direct request rather than useMutation: it keeps the mutation observer
  // out of the entry chunk, and there is no pending or error UI to drive.
  const recordAckOnAccount = useCallback(
    (ackUserId: number, revision: number) => {
      syncedRef.current.add(syncKey(ackUserId, revision))
      acknowledgeNoticePopup(revision)
        .then((result) => {
          const auth = useAuthStore.getState().auth
          if (!result.recorded) return
          auth.updateUser(ackUserId, { notice_popup_seen_revision: revision })
        })
        .catch(() => {
          /* Silent: the next page load sends it again. */
        })
    },
    []
  )

  const openPopup = useCallback(
    async (live: NoticePopupDescriptor) => {
      const revision = live.revision
      if (popupRef.current?.open || loadingRef.current.has(revision)) return
      loadingRef.current.add(revision)
      const fetchContent = (staleTime: number) =>
        queryClient.fetchQuery({
          queryKey: ['notice-popup', revision, live.version],
          queryFn: () => getNoticePopupContent(revision, live.version),
          staleTime,
          retry: false,
          meta: { errorToast: false },
        })
      const matchesLive = (content: NoticePopupContent | null) =>
        content !== null &&
        content.revision === revision &&
        content.version === live.version &&
        typeof content.content === 'string' &&
        Number.isFinite(content.published_at)
      // A signed-in tab may hold an older seen revision than the account:
      // ask the server once, only when a popup is about to open.
      const signedIn = useAuthStore.getState().auth.user !== null
      let cancelled = false
      try {
        const [first, dialogModule, , account, notifications] =
          await Promise.all([
            fetchContent(Infinity),
            import('../components/notice-popup-dialog'),
            loadMarkdown(),
            signedIn ? getAccountSeenRevision() : null,
            import('@/stores/notification-store'),
          ])
        const auth = useAuthStore.getState().auth
        if (
          account?.seenRevision === revision &&
          auth.user?.id === account.userId
        ) {
          // Closed on another device: the decision now records it instead.
          auth.updateUser(account.userId, {
            notice_popup_seen_revision: revision,
          })
          return
        }
        let content = first
        if (!matchesLive(content)) {
          await new Promise((resolve) =>
            window.setTimeout(resolve, CONTENT_MISMATCH_RETRY_MS)
          )
          content = await fetchContent(0)
        }
        // Still not this revision's text: the next check tries again.
        if (!content || !matchesLive(content)) return
        const latest = latestRef.current
        if (
          !mountedRef.current ||
          popupRef.current?.open ||
          latest.decision.kind !== 'show' ||
          latest.revision !== revision
        ) {
          return
        }
        const next: NoticePopupState = {
          revision,
          content: content.content,
          isNotice: content.source !== 'announcement',
          publishedAt: content.published_at,
          open: true,
          opening: (popupRef.current?.opening ?? 0) + 1,
        }
        popupRef.current = next
        notificationStoreRef.current = notifications.useNotificationStore
        setDialog(() => dialogModule.default)
        setPopup(next)
      } catch (error) {
        // No toast, no reload: the next check tries again. A request
        // cancelled because the session or the account changed (the query
        // cache was cleared, or the answer came for the previous account) is
        // not a failure: decide again once this load is over.
        cancelled = isServerErrorCancelled(error)
      } finally {
        loadingRef.current.delete(revision)
      }
      if (cancelled && mountedRef.current) setCancelledLoads((n) => n + 1)
    },
    [queryClient]
  )

  useEffect(() => {
    if (decision.kind === 'record') {
      saveRecord(decision)
      return
    }
    if (decision.kind === 'sync') {
      saveRecord(decision)
      if (
        userId !== null &&
        descriptor &&
        !syncedRef.current.has(syncKey(userId, descriptor.revision))
      ) {
        recordAckOnAccount(userId, descriptor.revision)
      }
      return
    }
    if (decision.kind === 'show' && descriptor) {
      void openPopup(descriptor)
    }
  }, [
    decision,
    descriptor,
    userId,
    saveRecord,
    recordAckOnAccount,
    openPopup,
    cancelledLoads,
    completedChecks,
  ])

  // Another tab closed the popup or changed the record.
  useEffect(() => {
    const onStorage = (event: StorageEvent) => {
      if (event.key !== null && event.key !== NOTICE_POPUP_ACK_STORAGE_KEY) {
        return
      }
      const next = readAckRecord()
      // A newer revision closed there: this tab is behind, and must neither
      // open the older one nor write it back.
      if (next.browser > newestRef.current) {
        newestRef.current = next.browser
        setNewest(next.browser)
      }
      recordRef.current = next
      setRecord(next)
      const currentUserId = useAuthStore.getState().auth.user?.id
      const userRevision =
        currentUserId === undefined
          ? 0
          : ackRecordUserRevision(next, currentUserId)
      if (currentUserId !== undefined && userRevision > 0) {
        // That tab already sent it to the server.
        syncedRef.current.add(syncKey(currentUserId, userRevision))
      }
      const current = popupRef.current
      if (!current?.open) return
      const closedThere =
        currentUserId === undefined
          ? next.browser === current.revision
          : userRevision === current.revision
      if (!closedThere) return
      // The notification store does not reload from storage events: without
      // this, the bell here keeps the notice unread, and this tab's next
      // write of that store puts the older value back.
      if (current.isNotice) {
        notificationStoreRef.current?.getState().markNoticeRead(current.content)
      }
      const closed = { ...current, open: false }
      popupRef.current = closed
      setPopup(closed)
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])

  const acknowledge = useCallback(() => {
    const current = popupRef.current
    if (!current?.open) return
    const revision = current.revision
    const ackUserId = useAuthStore.getState().auth.user?.id
    const previous = recordRef.current
    // Replaced while it was open by a revision this browser has already
    // closed (in another tab): recording this one would bring that back.
    const newerClosed =
      revision < newestRef.current && previous.browser > revision
    if (!newerClosed) {
      const next =
        ackUserId === undefined
          ? { ...previous, browser: revision, pending: revision }
          : withUserRevision(
              {
                ...previous,
                browser: revision,
                pending: previous.pending === revision ? 0 : previous.pending,
              },
              ackUserId,
              revision
            )
      writeAckRecord(next)
      recordRef.current = next
      setRecord(next)
    }
    if (current.isNotice) {
      notificationStoreRef.current?.getState().markNoticeRead(current.content)
    }
    const closed = { ...current, open: false }
    popupRef.current = closed
    setPopup(closed)
    if (ackUserId !== undefined) recordAckOnAccount(ackUserId, revision)
  }, [recordAckOnAccount])

  return { popup, Dialog, acknowledge }
}
