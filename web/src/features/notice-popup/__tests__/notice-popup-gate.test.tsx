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
  QueryClientProvider,
  QueryObserver,
  type QueryClient,
} from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { CanceledError } from 'axios'
import { toast } from 'sonner'
import { afterEach, beforeAll, beforeEach, expect, test, vi } from 'vitest'

import { loadMarkdown } from '@/components/markdown-loader'
import { api } from '@/lib/api'
import { createAppQueryClient } from '@/lib/query-client'
import {
  STATUS_QUERY_KEY,
  STATUS_STORAGE_KEY,
  statusQueryOptions,
} from '@/lib/status-query'
import { useAuthStore, type AuthUser } from '@/stores/auth-store'
import { useNotificationStore } from '@/stores/notification-store'

import { NoticePopupGate } from '../components/notice-popup-gate'
import { NOTICE_POPUP_ACK_STORAGE_KEY } from '../constants'
import { readAckRecord, writeAckRecord } from '../lib/ack-storage'

// The real renderer loader, wrapped so one test can make the chunk fail.
vi.mock('@/components/markdown-loader', async (importOriginal) => {
  const actual =
    await importOriginal<typeof import('@/components/markdown-loader')>()
  return { ...actual, loadMarkdown: vi.fn(actual.loadMarkdown) }
})

const R = 1797616147000
const VERSION = '9f2c4e1a7b3d5c60'
const PUBLISHED_AT = 1797616147
const LIVE_STATUS = {
  system_name: 'Test',
  notice_popup: { revision: R, published_at: PUBLISHED_AT, version: VERSION },
}
const CONTENT = {
  revision: R,
  published_at: PUBLISHED_AT,
  version: VERSION,
  content: '## Gemini Helium\n\nNow available.',
}

type Reply = { data: unknown }

let status: Record<string, unknown>
let statusReply: () => Promise<Reply>
let stateReply: () => Promise<Reply>
let contentReply: () => Promise<Reply>
let selfReply: () => Promise<Reply>
let client: QueryClient
let visibility: DocumentVisibilityState

function account(id: number, seenRevision = 0): AuthUser {
  return {
    id,
    username: `user${id}`,
    role: 1,
    notice_popup_seen_revision: seenRevision,
  }
}

function badGateway() {
  return Object.assign(new Error('Request failed with status code 502'), {
    isAxiosError: true,
    response: { status: 502, data: {} },
  })
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

async function renderGate(path = '/') {
  client = createAppQueryClient()
  const root = createRootRoute({
    component: () => (
      <>
        <Outlet />
        <NoticePopupGate />
      </>
    ),
  })
  const home = createRoute({
    getParentRoute: () => root,
    path: '/',
    component: () => <main>home</main>,
  })
  // Pathless layout with the id of the app's (auth) group.
  const authLayout = createRoute({ getParentRoute: () => root, id: '(auth)' })
  const signIn = createRoute({
    getParentRoute: () => authLayout,
    path: '/sign-in',
    component: () => <main>sign in</main>,
  })
  const router = createRouter({
    routeTree: root.addChildren([home, authLayout.addChildren([signIn])]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return router
}

function requestsTo(path: string) {
  return vi.mocked(api.get).mock.calls.filter(([url]) => url === path)
}

function popupRequests() {
  return requestsTo('/api/notice/popup')
}

function setVisibility(state: DocumentVisibilityState) {
  visibility = state
  window.dispatchEvent(new Event('visibilitychange'))
}

/** Move to the next once-a-minute check of a visible page. */
async function nextCheck() {
  await act(() => vi.advanceTimersByTimeAsync(60_000))
}

/** The server publishes `revision` (the same text, a new revision). */
function publish(revision: number) {
  status = {
    ...LIVE_STATUS,
    notice_popup: { ...LIVE_STATUS.notice_popup, revision },
  }
  contentReply = async () => ({
    data: { success: true, data: { ...CONTENT, revision } },
  })
}

function findPopup() {
  return screen.findByRole('dialog', { name: 'System Notice' })
}

async function waitForStatus() {
  await waitFor(() =>
    expect(client.getQueryState(STATUS_QUERY_KEY)?.status).toBe('success')
  )
  await act(async () => {})
}

async function unlockAndAcknowledge() {
  act(() => {
    vi.advanceTimersByTime(5000)
  })
  fireEvent.click(screen.getByRole('button', { name: 'I understand' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
}

beforeAll(async () => {
  await import('../components/notice-popup-dialog')
  await import('@/components/ui/markdown')
})

beforeEach(() => {
  // Intervals (the five-second countdown, the once-a-minute check and
  // testing-library's polling) and the clock follow real time but can be
  // skipped ahead.
  vi.useFakeTimers({
    toFake: ['setInterval', 'clearInterval', 'Date'],
    shouldAdvanceTime: true,
  })
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  visibility = 'visible'
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => visibility,
  })
  status = LIVE_STATUS
  statusReply = async () => ({ data: { success: true, data: status } })
  // The check answers what the status would say now.
  stateReply = async () => ({
    data: {
      success: true,
      data: status.notice_popup ?? null,
      banner: status.banner,
    },
  })
  contentReply = async () => ({ data: { success: true, data: CONTENT } })
  // The server's copy of the signed-in account, unchanged by default.
  selfReply = async () => ({
    data: { success: true, data: useAuthStore.getState().auth.user },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/status') return statusReply()
    if (url === '/api/notice/popup/state') return stateReply()
    if (url === '/api/notice/popup') return contentReply()
    if (url === '/api/user/self') return selfReply()
    throw new Error(`Unexpected GET ${url}`)
  })
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { recorded: true } },
  })
})

afterEach(() => {
  client.clear()
  useAuthStore.getState().auth.reset()
  useNotificationStore.setState({
    lastReadNotice: '',
    readAnnouncementKeys: [],
    closedUntilDate: null,
  })
  localStorage.clear()
  Reflect.deleteProperty(document, 'visibilityState')
  vi.useRealTimers()
})

test('an anonymous visitor gets the popup only once its text has loaded', async () => {
  const content = deferred<Reply>()
  contentReply = () => content.promise

  await renderGate()
  await waitFor(() => expect(popupRequests()).toHaveLength(1))
  expect(screen.queryByRole('dialog')).toBeNull()
  content.resolve({ data: { success: true, data: CONTENT } })

  expect(await findPopup()).toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: /^I understand \(\ds\)$/ })
  ).toBeDisabled()
  expect(popupRequests()[0][1]).toMatchObject({
    params: { r: R, v: VERSION },
  })
})

test('an anonymous close records the revision in the browser without a server call', async () => {
  await renderGate()
  await findPopup()

  await unlockAndAcknowledge()

  expect(readAckRecord()).toMatchObject({ browser: R, pending: R })
  expect(api.post).not.toHaveBeenCalled()
  expect(useNotificationStore.getState().lastReadNotice).toBe(
    CONTENT.content.trim()
  )
})

test('closing a popup published from an announcement leaves the notice read state of the bell alone', async () => {
  useNotificationStore.setState({ lastReadNotice: 'Maintenance notice' })
  contentReply = async () => ({
    data: { success: true, data: { ...CONTENT, source: 'announcement' } },
  })
  await renderGate()
  await findPopup()

  await unlockAndAcknowledge()

  expect(readAckRecord()).toMatchObject({ browser: R, pending: R })
  expect(useNotificationStore.getState().lastReadNotice).toBe(
    'Maintenance notice'
  )
})

test('a signed-in close is recorded on the account', async () => {
  useAuthStore.getState().auth.setUser(account(7))
  await renderGate()
  await findPopup()

  await unlockAndAcknowledge()

  await waitFor(() =>
    expect(useAuthStore.getState().auth.user?.notice_popup_seen_revision).toBe(
      R
    )
  )
  expect(api.post).toHaveBeenCalledTimes(1)
  expect(api.post).toHaveBeenCalledWith(
    '/api/user/notice_popup/ack',
    { revision: R },
    { skipErrorHandler: true }
  )
  expect(readAckRecord()).toMatchObject({
    browser: R,
    pending: 0,
    users: [[7, R]],
  })
})

test('an account that closed it on another device gets no popup and no text request', async () => {
  useAuthStore.getState().auth.setUser(account(7, R))

  await renderGate()

  await waitFor(() => expect(readAckRecord().browser).toBe(R))
  expect(readAckRecord().users).toEqual([[7, R]])
  expect(popupRequests()).toHaveLength(0)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a long-open tab does not show a new publish again to an account that closed it on another device', async () => {
  useAuthStore.getState().auth.setUser(account(7, R))
  await renderGate()
  await waitFor(() => expect(readAckRecord().browser).toBe(R))

  // A new publish that this account then closed on its phone, while this
  // tab still holds the revision it signed in with.
  const nextRevision = R + 1
  status = {
    ...LIVE_STATUS,
    notice_popup: { ...LIVE_STATUS.notice_popup, revision: nextRevision },
  }
  contentReply = async () => ({
    data: { success: true, data: { ...CONTENT, revision: nextRevision } },
  })
  selfReply = async () => ({
    data: { success: true, data: account(7, nextRevision) },
  })
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))

  await waitFor(() =>
    expect(readAckRecord().users).toEqual([[7, nextRevision]])
  )
  expect(useAuthStore.getState().auth.user?.notice_popup_seen_revision).toBe(
    nextRevision
  )
  await act(async () => {})
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(api.post).not.toHaveBeenCalled()
})

test('account B gets the popup on a browser where account A closed it', async () => {
  writeAckRecord({ v: 1, browser: R, pending: 0, users: [[7, R]] })
  useAuthStore.getState().auth.setUser(account(8))

  await renderGate()

  expect(await findPopup()).toBeInTheDocument()
})

test('an anonymous close goes to the first account that signs in, and the next account still gets the popup', async () => {
  await renderGate()
  await findPopup()
  await unlockAndAcknowledge()

  act(() => useAuthStore.getState().auth.setUser(account(7)))

  await waitFor(() =>
    expect(useAuthStore.getState().auth.user?.notice_popup_seen_revision).toBe(
      R
    )
  )
  expect(api.post).toHaveBeenCalledTimes(1)
  expect(api.post).toHaveBeenCalledWith(
    '/api/user/notice_popup/ack',
    { revision: R },
    { skipErrorHandler: true }
  )
  expect(readAckRecord()).toMatchObject({ pending: 0, users: [[7, R]] })
  expect(screen.queryByRole('dialog')).toBeNull()

  act(() => useAuthStore.getState().auth.setUser(null))
  act(() => useAuthStore.getState().auth.setUser(account(8)))

  expect(await findPopup()).toBeInTheDocument()
  expect(
    screen.getByRole('button', { name: /^I understand \(\ds\)$/ })
  ).toBeDisabled()
  expect(api.post).toHaveBeenCalledTimes(1)
})

test('a text that does not match the status is asked for once more after 3 seconds, then again at the next check', async () => {
  const statusResponse = deferred<Reply>()
  statusReply = () => statusResponse.promise
  contentReply = async () => ({
    data: { success: true, data: { ...CONTENT, version: 'older' } },
  })
  await renderGate()
  vi.useFakeTimers({
    toFake: [
      'setTimeout',
      'clearTimeout',
      'setInterval',
      'clearInterval',
      'Date',
    ],
  })

  statusResponse.resolve({ data: { success: true, data: status } })
  // vi.waitFor moves fake time 50 ms per check, so the 3 s wait has at
  // least 2950 ms left once the first request is seen.
  await vi.waitFor(() => expect(popupRequests()).toHaveLength(1))
  await act(() => vi.dynamicImportSettled())
  await act(() => vi.advanceTimersByTimeAsync(2900))
  expect(popupRequests()).toHaveLength(1)
  await act(() => vi.advanceTimersByTimeAsync(100))
  expect(popupRequests()).toHaveLength(2)
  await act(() => vi.advanceTimersByTimeAsync(10_000))
  expect(popupRequests()).toHaveLength(2)
  expect(screen.queryByRole('dialog')).toBeNull()

  // The node has caught up. Faking setTimeout dropped the minute timer, so
  // the next check here is the tab being shown again, 15 s after the load.
  contentReply = async () => ({ data: { success: true, data: CONTENT } })
  await act(() => vi.advanceTimersByTimeAsync(5000))
  act(() => setVisibility('visible'))
  await vi.waitFor(() =>
    expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)
  )
  // The answer confirms the status; the load starts again.
  await act(async () => {})
  await act(() => vi.dynamicImportSettled())
  expect(popupRequests()).toHaveLength(2)
  await act(() => vi.advanceTimersByTimeAsync(3000))

  expect(popupRequests()).toHaveLength(3)
  // vi.waitFor moves the fake clock that the dialog's opening waits on.
  await vi.waitFor(() =>
    expect(
      screen.getByRole('dialog', { name: 'System Notice' })
    ).toBeInTheDocument()
  )
})

test('a text request cancelled by a new session is asked for again instead of skipped', async () => {
  const replies = [
    new Promise<Reply>(() => {}),
    Promise.resolve({ data: { success: true, data: CONTENT } }),
  ]
  contentReply = () => replies.shift() ?? replies[0]
  await renderGate()
  await waitFor(() => expect(popupRequests()).toHaveLength(1))

  // What the root layout does when the session changes.
  act(() => {
    client.clear()
    useAuthStore.getState().auth.setUser(account(7))
  })

  expect(await findPopup()).toBeInTheDocument()
  expect(popupRequests()).toHaveLength(2)
})

test('an account re-read cancelled by an account change leaves the popup to the next account', async () => {
  useAuthStore.getState().auth.setUser(account(7))
  const firstSelf = deferred<Reply>()
  const serverCopy = selfReply
  selfReply = () => {
    selfReply = serverCopy
    return firstSelf.promise
  }
  const selfRequests = () =>
    vi.mocked(api.get).mock.calls.filter(([url]) => url === '/api/user/self')
  await renderGate()
  await waitFor(() => expect(selfRequests()).toHaveLength(1))

  // Account 8 signs in on this tab while account 7's re-read is in flight;
  // the root layout clears the cache and the status is fetched again.
  act(() => {
    client.clear()
    useAuthStore.getState().auth.setUser(account(8))
  })
  await waitForStatus()
  // The API client cancels the answer that came for account 7.
  firstSelf.reject(new CanceledError('The signed-in account changed'))

  expect(await findPopup()).toBeInTheDocument()
  expect(selfRequests()).toHaveLength(2)
})

test('a failed text request leaves the popup closed without a toast', async () => {
  const toastError = vi.spyOn(toast, 'error')
  contentReply = async () => {
    throw Object.assign(new Error('Request failed with status code 502'), {
      isAxiosError: true,
      response: { status: 502, data: {} },
    })
  }

  await renderGate()

  await waitFor(() =>
    expect(client.getQueryState(['notice-popup', R, VERSION])?.status).toBe(
      'error'
    )
  )
  await act(async () => {})
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(toastError).not.toHaveBeenCalled()
})

test('a failed account re-read leaves the popup closed without a toast', async () => {
  const toastError = vi.spyOn(toast, 'error')
  useAuthStore.getState().auth.setUser(account(7))
  selfReply = async () => {
    throw Object.assign(new Error('Request failed with status code 502'), {
      isAxiosError: true,
      response: { status: 502, data: {} },
    })
  }

  await renderGate()

  await waitFor(() =>
    expect(
      vi.mocked(api.get).mock.calls.some(([url]) => url === '/api/user/self')
    ).toBe(true)
  )
  await act(async () => {})
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(toastError).not.toHaveBeenCalled()
})

test('a markdown chunk that fails to load leaves the popup closed without a toast or reload', async () => {
  const toastError = vi.spyOn(toast, 'error')
  const reload = vi.fn()
  vi.stubGlobal('location', { ...window.location, reload })
  vi.mocked(loadMarkdown).mockRejectedValueOnce(
    Object.assign(new Error('Loading chunk 35875 failed.'), {
      name: 'ChunkLoadError',
    })
  )

  try {
    await renderGate()

    await waitFor(() => expect(loadMarkdown).toHaveBeenCalledTimes(1))
    await act(async () => {})
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(toastError).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  } finally {
    vi.unstubAllGlobals()
  }
})

test('a status snapshot in localStorage does not open the popup when the fetched status has none', async () => {
  localStorage.setItem('status', JSON.stringify(LIVE_STATUS))
  status = { system_name: 'Test' }

  await renderGate()
  await waitForStatus()

  expect(popupRequests()).toHaveLength(0)
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('the popup opens on the sign-in page, and an anonymous close there is consumed by the first sign-in', async () => {
  await renderGate('/sign-in')
  expect(await findPopup()).toBeInTheDocument()
  await unlockAndAcknowledge()
  expect(readAckRecord()).toMatchObject({ browser: R, pending: R })

  act(() => useAuthStore.getState().auth.setUser(account(7)))

  await waitFor(() =>
    expect(api.post).toHaveBeenCalledWith(
      '/api/user/notice_popup/ack',
      { revision: R },
      { skipErrorHandler: true }
    )
  )
  expect(readAckRecord()).toMatchObject({ pending: 0, users: [[7, R]] })
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a close in another tab closes the open popup without another server call and marks the notice read', async () => {
  useAuthStore.getState().auth.setUser(account(7))
  await renderGate()
  await findPopup()

  writeAckRecord({ v: 1, browser: R, pending: 0, users: [[7, R]] })
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: NOTICE_POPUP_ACK_STORAGE_KEY })
    )
  })

  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await act(async () => {})
  expect(api.post).not.toHaveBeenCalled()
  // This tab's bell must not keep the notice unread, nor later write the
  // older value back over the one the other tab saved.
  expect(useNotificationStore.getState().lastReadNotice).toBe(
    CONTENT.content.trim()
  )
})

test('a close in another tab of a popup published from an announcement leaves the notice read state of the bell alone', async () => {
  useNotificationStore.setState({ lastReadNotice: 'Maintenance notice' })
  contentReply = async () => ({
    data: { success: true, data: { ...CONTENT, source: 'announcement' } },
  })
  await renderGate()
  await findPopup()

  writeAckRecord({ v: 1, browser: R, pending: R, users: [] })
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: NOTICE_POPUP_ACK_STORAGE_KEY })
    )
  })

  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(useNotificationStore.getState().lastReadNotice).toBe(
    'Maintenance notice'
  )
})

test('a tab shown again picks up a new publish once its status is older than five minutes', async () => {
  const statusRequests = () =>
    vi.mocked(api.get).mock.calls.filter(([url]) => url === '/api/status')
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()
  status = LIVE_STATUS

  act(() => {
    window.dispatchEvent(new Event('visibilitychange'))
  })
  await act(async () => {})
  expect(statusRequests()).toHaveLength(1)

  act(() => {
    client.setQueryData(
      STATUS_QUERY_KEY,
      client.getQueryData(STATUS_QUERY_KEY),
      { updatedAt: Date.now() - 6 * 60 * 1000 }
    )
  })
  act(() => {
    window.dispatchEvent(new Event('visibilitychange'))
  })

  expect(await findPopup()).toBeInTheDocument()
  expect(statusRequests()).toHaveLength(2)
})

test('the open popup stays open when a refetched status no longer has it', async () => {
  await renderGate()
  await findPopup()

  status = { system_name: 'Test' }
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))

  expect(client.getQueryData(STATUS_QUERY_KEY)).not.toHaveProperty(
    'notice_popup'
  )
  expect(
    screen.getByRole('dialog', { name: 'System Notice' })
  ).toBeInTheDocument()
})

test('loading a page asks for no popup state; a visible page asks once a minute', async () => {
  await renderGate()
  await findPopup()
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(0)

  await nextCheck()
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)
  await nextCheck()

  expect(requestsTo('/api/notice/popup/state')).toHaveLength(2)
  expect(requestsTo('/api/notice/popup/state')[0][1]).toEqual({
    skipErrorHandler: true,
  })
})

test('a new publish opens in a tab left open, at the next check and without a reload', async () => {
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()
  expect(screen.queryByRole('dialog')).toBeNull()

  status = LIVE_STATUS
  await nextCheck()

  expect(await findPopup()).toBeInTheDocument()
  expect(requestsTo('/api/status')).toHaveLength(2)
})

test('a hidden tab asks nothing, and asks at once when it is shown again', async () => {
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()

  act(() => setVisibility('hidden'))
  await nextCheck()
  await nextCheck()
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(0)
  act(() => setVisibility('visible'))

  await waitFor(() =>
    expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)
  )
})

test('a tab shown again within 15 seconds of the page load or the last check asks nothing', async () => {
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()
  act(() => setVisibility('visible'))
  await act(async () => {})
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(0)
  await nextCheck()
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)

  await act(() => vi.advanceTimersByTimeAsync(10_000))
  act(() => setVisibility('visible'))
  await act(async () => {})
  expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)
  await act(() => vi.advanceTimersByTimeAsync(5000))
  act(() => setVisibility('visible'))

  await waitFor(() =>
    expect(requestsTo('/api/notice/popup/state')).toHaveLength(2)
  )
})

test.each([
  {
    failure: 'text request',
    arrange: () => {
      const serve = contentReply
      contentReply = async () => {
        contentReply = serve
        throw badGateway()
      }
    },
    attempts: () => popupRequests().length,
  },
  {
    failure: 'account re-read',
    arrange: () => {
      useAuthStore.getState().auth.setUser(account(7))
      const serve = selfReply
      selfReply = async () => {
        selfReply = serve
        throw badGateway()
      }
    },
    attempts: () => requestsTo('/api/user/self').length,
  },
  {
    failure: 'markdown chunk',
    arrange: () => {
      vi.mocked(loadMarkdown).mockRejectedValueOnce(
        Object.assign(new Error('Loading chunk 35875 failed.'), {
          name: 'ChunkLoadError',
        })
      )
    },
    attempts: () => vi.mocked(loadMarkdown).mock.calls.length,
  },
])(
  'a popup whose $failure failed opens at the next check',
  async ({ arrange, attempts }) => {
    arrange()
    await renderGate()
    await waitFor(() => expect(attempts()).toBe(1))
    await act(() => vi.dynamicImportSettled())
    expect(screen.queryByRole('dialog')).toBeNull()

    await nextCheck()

    expect(await findPopup()).toBeInTheDocument()
    expect(attempts()).toBe(2)
  }
)

test('a check that finds the popup turned off refetches the status and keeps the open popup open', async () => {
  await renderGate()
  const dialog = await findPopup()

  status = { system_name: 'Test' }
  await nextCheck()

  await waitFor(() =>
    expect(client.getQueryData(STATUS_QUERY_KEY)).not.toHaveProperty(
      'notice_popup'
    )
  )
  expect(requestsTo('/api/status')).toHaveLength(2)
  expect(dialog).toBeInTheDocument()
})

test('a page left open picks up a banner that is set, changed or removed at the next check, and asks for the status only then', async () => {
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()

  let statusRequests = 1
  for (const banner of ['Maintenance tonight', 'Maintenance is over', '']) {
    status = banner ? { system_name: 'Test', banner } : { system_name: 'Test' }
    await nextCheck()
    await waitFor(() =>
      expect(client.getQueryData(STATUS_QUERY_KEY)).toEqual(status)
    )
    statusRequests += 1
    await nextCheck()
    expect(requestsTo('/api/status')).toHaveLength(statusRequests)
  }
})

test('a banner of the last visit that is gone is noticed at the next check when the status had failed', async () => {
  localStorage.setItem(
    STATUS_STORAGE_KEY,
    JSON.stringify({ system_name: 'Test', banner: 'Maintenance tonight' })
  )
  status = { system_name: 'Test' }
  const serve = statusReply
  statusReply = async () => {
    throw badGateway()
  }
  await renderGate()
  await waitFor(() =>
    expect(client.getQueryState(STATUS_QUERY_KEY)?.status).toBe('error')
  )

  statusReply = serve
  await nextCheck()

  await waitFor(() =>
    expect(client.getQueryData(STATUS_QUERY_KEY)).toEqual(status)
  )
})

test('a changed banner does not hold up a popup that is tried again', async () => {
  const serve = contentReply
  contentReply = async () => {
    contentReply = serve
    throw badGateway()
  }
  await renderGate()
  await waitFor(() =>
    expect(client.getQueryState(['notice-popup', R, VERSION])?.status).toBe(
      'error'
    )
  )

  status = { ...LIVE_STATUS, banner: 'Maintenance tonight' }
  await nextCheck()

  expect(await findPopup()).toBeInTheDocument()
})

test('a revision replaced by a newer publish does not open again when a status still describes it', async () => {
  await renderGate()
  await findPopup()
  await unlockAndAcknowledge()
  publish(R + 1)
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))
  await findPopup()
  await unlockAndAcknowledge()
  expect(readAckRecord()).toMatchObject({ browser: R + 1 })

  // A node that has not picked up the newer publish answers the refetch.
  publish(R)
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))
  await act(() => vi.dynamicImportSettled())

  expect(client.getQueryData(STATUS_QUERY_KEY)).toMatchObject({
    notice_popup: { revision: R },
  })
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('a check answered with a replaced revision does not refetch the status', async () => {
  await renderGate()
  await findPopup()
  publish(R + 1)
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))
  await act(async () => {})
  const statusRequests = requestsTo('/api/status').length

  stateReply = async () => ({
    data: { success: true, data: LIVE_STATUS.notice_popup },
  })
  await nextCheck()
  await waitFor(() =>
    expect(requestsTo('/api/notice/popup/state')).toHaveLength(1)
  )
  await act(async () => {})

  expect(requestsTo('/api/status')).toHaveLength(statusRequests)
})

test('a popup turned off and on again still opens for a visitor who has not closed it', async () => {
  const serve = contentReply
  contentReply = async () => {
    contentReply = serve
    throw badGateway()
  }
  await renderGate()
  await waitFor(() =>
    expect(client.getQueryState(['notice-popup', R, VERSION])?.status).toBe(
      'error'
    )
  )

  status = { system_name: 'Test' }
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))
  status = LIVE_STATUS
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))

  expect(await findPopup()).toBeInTheDocument()
})

test('a status refetch after a changed check that fails shows no toast', async () => {
  const toastError = vi.spyOn(toast, 'error')
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()

  stateReply = async () => ({
    data: { success: true, data: LIVE_STATUS.notice_popup },
  })
  statusReply = async () => {
    throw badGateway()
  }
  await nextCheck()

  await waitFor(() =>
    expect(client.getQueryState(STATUS_QUERY_KEY)?.status).toBe('error')
  )
  await act(async () => {})
  expect(requestsTo('/api/status')).toHaveLength(2)
  expect(toastError).not.toHaveBeenCalled()
})

test('a later invalidation of the status that fails still shows its toast after a check refetched it', async () => {
  const toastError = vi.spyOn(toast, 'error')
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()
  // A page using the status, as a settings page does.
  const observer = new QueryObserver(client, statusQueryOptions)
  const unsubscribe = observer.subscribe(() => {})

  // A check sees a publish and refetches the status silently.
  stateReply = async () => ({
    data: { success: true, data: LIVE_STATUS.notice_popup },
  })
  status = LIVE_STATUS
  await nextCheck()
  await waitFor(() => expect(requestsTo('/api/status')).toHaveLength(2))
  await act(async () => {})

  // Then something else (a settings save) invalidates it, and that fails.
  statusReply = async () => {
    throw badGateway()
  }
  await act(async () => {
    await client.invalidateQueries({ queryKey: STATUS_QUERY_KEY })
  })

  await waitFor(() => expect(toastError).toHaveBeenCalled())
  unsubscribe()
})

test('a page whose clock is set back an hour keeps checking once a minute', async () => {
  status = { system_name: 'Test' }
  await renderGate()
  await waitForStatus()

  act(() => {
    vi.setSystemTime(Date.now() - 60 * 60 * 1000)
  })
  await nextCheck()
  await nextCheck()

  expect(requestsTo('/api/notice/popup/state')).toHaveLength(2)
})

test('a check answered by a node still on an older revision neither refetches the status nor keeps the newer popup from opening', async () => {
  publish(R + 1)
  const serve = contentReply
  contentReply = async () => {
    contentReply = serve
    throw badGateway()
  }
  await renderGate()
  await waitFor(() => expect(popupRequests()).toHaveLength(1))
  await act(() => vi.dynamicImportSettled())
  expect(screen.queryByRole('dialog')).toBeNull()

  // The check, and any status request, reach a node still on R.
  status = LIVE_STATUS
  await nextCheck()

  expect(await findPopup()).toBeInTheDocument()
  expect(requestsTo('/api/status')).toHaveLength(1)
  expect(popupRequests()[1][1]).toMatchObject({ params: { r: R + 1 } })
})

test('a status from a node still on an older revision does not open it, and the newer popup opens at the next check', async () => {
  publish(R + 1)
  const serve = contentReply
  contentReply = async () => {
    contentReply = serve
    throw badGateway()
  }
  await renderGate()
  await waitFor(() => expect(popupRequests()).toHaveLength(1))
  await act(() => vi.dynamicImportSettled())

  // A status refetch (after a sign-in, say) reaches a node still on R.
  status = LIVE_STATUS
  await act(() => client.refetchQueries({ queryKey: STATUS_QUERY_KEY }))
  await act(() => vi.dynamicImportSettled())
  expect(popupRequests()).toHaveLength(1)
  expect(screen.queryByRole('dialog')).toBeNull()

  // Every node has caught up.
  publish(R + 1)
  await nextCheck()

  expect(await findPopup()).toBeInTheDocument()
})

test('a tab still on an older revision does not open it when another tab closes a newer one', async () => {
  writeAckRecord({ v: 1, browser: R, pending: R, users: [] })
  await renderGate()
  await waitForStatus()
  expect(screen.queryByRole('dialog')).toBeNull()

  // A tab that saw the next publish closes it while this one is hidden.
  act(() => setVisibility('hidden'))
  writeAckRecord({ v: 1, browser: R + 1, pending: R + 1, users: [] })
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: NOTICE_POPUP_ACK_STORAGE_KEY })
    )
  })
  await act(() => vi.dynamicImportSettled())

  expect(popupRequests()).toHaveLength(0)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(readAckRecord()).toMatchObject({ browser: R + 1, pending: R + 1 })
})

test('a signed-in tab still on an older revision does not write it back over a newer close from another tab', async () => {
  writeAckRecord({ v: 1, browser: R, pending: 0, users: [[7, R]] })
  useAuthStore.getState().auth.setUser(account(7, R))
  await renderGate()
  await waitForStatus()

  writeAckRecord({ v: 1, browser: R + 1, pending: 0, users: [[7, R + 1]] })
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: NOTICE_POPUP_ACK_STORAGE_KEY })
    )
  })
  await act(async () => {})

  expect(readAckRecord()).toMatchObject({
    browser: R + 1,
    users: [[7, R + 1]],
  })
  expect(screen.queryByRole('dialog')).toBeNull()
})

test('closing a popup after another tab closed a newer one keeps the newer close in the record', async () => {
  await renderGate()
  await findPopup()
  writeAckRecord({ v: 1, browser: R + 1, pending: R + 1, users: [] })
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: NOTICE_POPUP_ACK_STORAGE_KEY })
    )
  })
  expect(
    screen.getByRole('dialog', { name: 'System Notice' })
  ).toBeInTheDocument()

  await unlockAndAcknowledge()

  expect(readAckRecord()).toMatchObject({ browser: R + 1, pending: R + 1 })
})

test('a popup still open when a newer one is published stays open, and closing it opens the newer one', async () => {
  await renderGate()
  const dialog = await findPopup()

  publish(R + 1)
  await nextCheck()
  await waitFor(() =>
    expect(client.getQueryData(STATUS_QUERY_KEY)).toMatchObject({
      notice_popup: { revision: R + 1 },
    })
  )
  expect(dialog).toBeInTheDocument()
  await unlockAndAcknowledge()

  expect(await findPopup()).toBeInTheDocument()
  expect(popupRequests().at(-1)?.[1]).toMatchObject({ params: { r: R + 1 } })
})
