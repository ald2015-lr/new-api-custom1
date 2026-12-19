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
import type { QueryClient } from '@tanstack/react-query'
import axios from 'axios'
import { t } from 'i18next'

import {
  publishAuthSessionEvent,
  readAuthUserMarker,
  writeAuthUserMarker,
} from '@/lib/auth-session-sync'
import { retryAfterMs } from '@/lib/server-error-message'
import { hasSessionHint } from '@/lib/session-hint'
import {
  useAuthStore,
  type AuthBootstrapState,
  type AuthBundle,
  type AuthUser,
  type LoginSession,
} from '@/stores/auth-store'

export type RefreshOutcome =
  | { kind: 'authenticated'; bundle: AuthBundle }
  | { kind: 'anonymous' }
  | { kind: 'transient_error'; error: unknown; retryAfterMs?: number }
  | { kind: 'out_of_sync'; code?: string }

type TransientRefreshOutcome = Extract<
  RefreshOutcome,
  { kind: 'transient_error' }
>

export interface AuthRefreshHTTPResponse {
  status: number
  data?: unknown
  error?: unknown
  /** The response's `Retry-After` delay in milliseconds, when it sent one. */
  retryAfterMs?: number
}

export interface AuthRefreshRuntime {
  request: (expectedSID?: string) => Promise<AuthRefreshHTTPResponse>
  getExpectedSID: () => string | undefined
  parseBundle: (value: unknown) => AuthBundle | null
  /** Returns false when the bundle was rejected (another user on this session). */
  acceptBundle: (bundle: AuthBundle) => boolean | void
  clear: (synchronizeTabs: boolean, bootstrapState?: AuthBootstrapState) => void
  /** The browser now holds another account than this tab: announce it. */
  onSessionMismatch?: () => void
  markTransient: () => void
  wait: (delay: number) => Promise<void>
  isCurrent?: () => boolean
}

export interface AuthTokenRotation {
  access_token: string
  token_type: string
  access_expires_at: number
  session: LoginSession
}

export class AuthRotationError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'AuthRotationError'
  }
}

/**
 * Thrown by the protected-route guard when the server could not be asked about
 * the session (rate limit, server or network trouble). The Refresh Cookie may
 * still be valid, so this is a retry page, never a sign-out.
 */
export class AuthSessionUnavailableError extends Error {
  constructor(options?: ErrorOptions) {
    super('The login session cannot be restored right now', options)
    this.name = 'AuthSessionUnavailableError'
  }
}

export function isAuthSessionUnavailableError(
  error: unknown
): error is AuthSessionUnavailableError {
  return (
    error instanceof AuthSessionUnavailableError ||
    (error instanceof Error && error.name === 'AuthSessionUnavailableError')
  )
}

const authClient = axios.create({
  baseURL: '',
  withCredentials: true,
  timeout: 30000,
  headers: {
    // no-store forbids storage; no-cache also revalidates any older cached response.
    'Cache-Control': 'no-cache, no-store',
  },
})

const refreshRaceDelays = [80, 200, 500] as const
// sessionStorage: the user id this tab showed before an account change.
const ACCOUNT_CHANGE_NOTICE_KEY = 'new-api:auth-account-changed'
// Set once this page has written that marker and asked for a reload. The
// local sign-out just before re-renders the page; until the reload happens it
// must not consume the marker meant for the reloaded page. The reload can be
// cancelled (a beforeunload prompt): until the page reloads or the user signs
// in here, no refresh may adopt the browser's session, which is the other
// account's.
let accountChangeReloadPending = false
const accountChangeListeners = new Set<() => void>()
let refreshPromise: Promise<RefreshOutcome> | null = null
let authEpoch = 0

// After a temporary refresh failure, `resolveAuthentication` answers with that
// failure for a while instead of asking again: every guard of one navigation
// (and the sign-in page it may lead to) would otherwise spend a request of the
// same rate-limit budget. `Retry-After` sets the pause, within these bounds.
const TRANSIENT_REFRESH_MIN_PAUSE_MS = 5_000
const TRANSIENT_REFRESH_MAX_PAUSE_MS = 60_000
let lastTransientRefresh: TransientRefreshOutcome | null = null
let transientRefreshUntil = 0

function clearTransientRefresh(): void {
  lastTransientRefresh = null
  transientRefreshUntil = 0
}

function rememberTransientRefresh(outcome: TransientRefreshOutcome): void {
  const pause = Math.min(
    Math.max(outcome.retryAfterMs ?? 0, TRANSIENT_REFRESH_MIN_PAUSE_MS),
    TRANSIENT_REFRESH_MAX_PAUSE_MS
  )
  lastTransientRefresh = outcome
  transientRefreshUntil = Date.now() + pause
}

function currentTransientRefresh(): TransientRefreshOutcome | null {
  if (lastTransientRefresh && Date.now() < transientRefreshUntil) {
    return lastTransientRefresh
  }
  return null
}

class AuthRefreshSupersededError extends Error {
  constructor() {
    super('Authentication refresh was superseded')
    this.name = 'AuthRefreshSupersededError'
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object'
}

function isAuthUser(value: unknown): value is AuthUser {
  if (!isRecord(value)) return false
  return (
    Number.isInteger(value.id) &&
    Number(value.id) > 0 &&
    typeof value.username === 'string' &&
    typeof value.role === 'number'
  )
}

function isLoginSession(value: unknown): value is LoginSession {
  if (!isRecord(value)) return false
  return (
    typeof value.sid === 'string' &&
    value.sid.length > 0 &&
    typeof value.current === 'boolean' &&
    typeof value.login_method === 'string' &&
    typeof value.ip === 'string' &&
    typeof value.user_agent === 'string' &&
    typeof value.created_at === 'number' &&
    typeof value.last_active_at === 'number' &&
    typeof value.expires_at === 'number'
  )
}

function hasValidTokenFields(value: Record<string, unknown>): boolean {
  return (
    typeof value.access_token === 'string' &&
    value.access_token.length > 0 &&
    typeof value.token_type === 'string' &&
    value.token_type.length > 0 &&
    typeof value.access_expires_at === 'number' &&
    Number.isFinite(value.access_expires_at) &&
    value.access_expires_at > 0
  )
}

export function isAuthBundle(value: unknown): value is AuthBundle {
  if (!isRecord(value)) return false
  return (
    hasValidTokenFields(value) &&
    isAuthUser(value.user) &&
    isLoginSession(value.session)
  )
}

function isAuthTokenRotation(value: unknown): value is AuthTokenRotation {
  return (
    isRecord(value) &&
    hasValidTokenFields(value) &&
    value.token_type === 'Bearer' &&
    isLoginSession(value.session) &&
    value.session.current
  )
}

/**
 * Store a session bundle. Returns false, and signs this tab out locally, when
 * the bundle names another user for the session this tab already holds: one
 * session never changes owner, so that answer cannot be trusted.
 */
export function applyAuthBundle(
  bundle: AuthBundle,
  synchronizeTabs = true
): boolean {
  const current = useAuthStore.getState().auth
  if (
    current.session?.sid === bundle.session.sid &&
    current.user &&
    current.user.id !== bundle.user.id
  ) {
    clearAuthentication(false)
    return false
  }
  const previousSID = current.session?.sid
  authEpoch += 1
  clearTransientRefresh()
  if (accountChangeReloadPending) {
    // Refreshes are refused until the reload, so this is a sign-in the user
    // made in this tab: the account change is settled.
    accountChangeReloadPending = false
    try {
      window.sessionStorage.removeItem(ACCOUNT_CHANGE_NOTICE_KEY)
    } catch {
      // Without storage there is no marker to remove.
    }
  }
  useAuthStore.getState().auth.setBundle(bundle)
  writeAuthUserMarker(bundle.user.id)
  if (synchronizeTabs && previousSID !== bundle.session.sid) {
    publishAuthSessionEvent('authenticated', bundle.session.sid)
  }
  return true
}

export function applyAuthRotation(value: unknown): void {
  if (!isAuthTokenRotation(value)) {
    throw new AuthRotationError('Invalid authentication rotation response')
  }

  const auth = useAuthStore.getState().auth
  if (!auth.user || !auth.session) {
    throw new AuthRotationError('Authentication rotation has no active session')
  }
  if (value.session.sid !== auth.session.sid) {
    throw new AuthRotationError('Authentication rotation session mismatch')
  }

  applyAuthBundle(
    {
      access_token: value.access_token,
      token_type: value.token_type,
      access_expires_at: value.access_expires_at,
      session: value.session,
      user: auth.user,
    },
    false
  )
}

export function clearAuthentication(
  synchronizeTabs = true,
  bootstrapState: AuthBootstrapState = 'complete'
): void {
  const sid = useAuthStore.getState().auth.session?.sid
  authEpoch += 1
  clearTransientRefresh()
  useAuthStore.getState().auth.reset(bootstrapState)
  if (synchronizeTabs && sid) {
    // A genuine sign-out of this browser's session; a local-only clear (an
    // account change seen by this tab) leaves the other account's marker.
    writeAuthUserMarker(null)
    publishAuthSessionEvent('signed_out', sid)
  }
}

/**
 * Remember, for this tab only, which user it showed before the browser's
 * session turned out to belong to another account, then reload. After the
 * reload the root names the account the browser is signed in as. The listeners
 * (the root's account-change dialog) hear of it at once, so a cancelled reload
 * leaves the tab signed out and told why, never switched silently.
 */
export function announceAccountChange(
  previousUserId: number | undefined
): void {
  if (typeof window === 'undefined') return
  try {
    window.sessionStorage.setItem(
      ACCOUNT_CHANGE_NOTICE_KEY,
      previousUserId === undefined ? '' : String(previousUserId)
    )
  } catch {
    // The reload still shows the right account, only without the notice.
  }
  accountChangeReloadPending = true
  for (const listener of accountChangeListeners) {
    try {
      listener()
    } catch {
      // One failing listener must not keep the others or the reload away.
    }
  }
  window.location.reload()
}

/** True from an account change until the page reloads or the user signs in. */
export function isAccountChangePending(): boolean {
  return accountChangeReloadPending
}

export function subscribeAccountChange(listener: () => void): () => void {
  accountChangeListeners.add(listener)
  return () => {
    accountChangeListeners.delete(listener)
  }
}

/**
 * Read and remove the account-change marker. Returns the name to show when the
 * tab now holds another user than before the reload, else null. The page that
 * wrote the marker and is about to reload leaves it for the reloaded page.
 */
export function consumeAccountChangeNotice(
  user: AuthUser | null
): string | null {
  if (typeof window === 'undefined' || accountChangeReloadPending) return null
  let previousUserId: string | null
  try {
    previousUserId = window.sessionStorage.getItem(ACCOUNT_CHANGE_NOTICE_KEY)
    if (previousUserId !== null) {
      window.sessionStorage.removeItem(ACCOUNT_CHANGE_NOTICE_KEY)
    }
  } catch {
    return null
  }
  if (previousUserId === null || !user || String(user.id) === previousUserId) {
    return null
  }
  return user.display_name || user.username
}

/** Clear cached queries whenever the session or the signed-in user changes. */
export function subscribeUserScopedCacheReset(
  queryClient: QueryClient
): () => void {
  return useAuthStore.subscribe((state, previousState) => {
    if (
      state.auth.session?.sid !== previousState.auth.session?.sid ||
      state.auth.user?.id !== previousState.auth.user?.id
    ) {
      queryClient.clear()
    }
  })
}

export function clearAuthenticatedClientState(
  queryClient: QueryClient,
  synchronizeTabs = true
): void {
  queryClient.clear()
  clearAuthentication(synchronizeTabs)
}

function waitForRefreshRace(delay: number): Promise<void> {
  return new Promise((resolve) => globalThis.setTimeout(resolve, delay))
}

export function createRefreshRunner(
  runtime: AuthRefreshRuntime
): () => Promise<RefreshOutcome> {
  const superseded = (): RefreshOutcome => ({
    kind: 'transient_error',
    error: new AuthRefreshSupersededError(),
  })
  const run = async (raceAttempt: number): Promise<RefreshOutcome> => {
    if (runtime.isCurrent && !runtime.isCurrent()) return superseded()
    const response = await runtime.request(runtime.getExpectedSID())
    if (runtime.isCurrent && !runtime.isCurrent()) return superseded()
    const responseData = isRecord(response.data) ? response.data : undefined
    const code =
      typeof responseData?.code === 'string' ? responseData.code : undefined
    const bundle = runtime.parseBundle(responseData?.data)
    if (responseData?.success === true && bundle) {
      if (runtime.acceptBundle(bundle) === false) {
        runtime.onSessionMismatch?.()
        return { kind: 'out_of_sync', code: 'AUTH_BUNDLE_USER_MISMATCH' }
      }
      return { kind: 'authenticated', bundle }
    }

    if (response.status === 409 && code === 'AUTH_REFRESH_RACE') {
      const delay = refreshRaceDelays[raceAttempt]
      if (delay !== undefined) {
        await runtime.wait(delay)
        return run(raceAttempt + 1)
      }
      runtime.clear(false)
      return { kind: 'out_of_sync', code }
    }

    if (response.status === 409 && code === 'AUTH_SESSION_MISMATCH') {
      // The browser's Refresh Cookie now belongs to another session (another
      // tab signed in). Sign this tab out locally, without signing out that
      // session in other tabs, and never adopt it silently: no second refresh
      // without the session id, no replayed request.
      runtime.clear(false)
      runtime.onSessionMismatch?.()
      return { kind: 'out_of_sync', code }
    }

    if (response.status === 401) {
      runtime.clear(true)
      return { kind: 'anonymous' }
    }

    if (!response.status || response.status >= 500 || response.status === 429) {
      runtime.markTransient()
      return {
        kind: 'transient_error',
        error: response.error ?? response.data,
        retryAfterMs: response.retryAfterMs,
      }
    }

    runtime.clear(false)
    return {
      kind: 'out_of_sync',
      code: code ?? 'AUTH_INVALID_REFRESH_RESPONSE',
    }
  }

  return () => run(0)
}

async function requestRefresh(
  expectedSID?: string
): Promise<AuthRefreshHTTPResponse> {
  try {
    const response = await authClient.post(
      '/api/user/auth/refresh',
      undefined,
      {
        headers: expectedSID ? { 'X-Auth-Session': expectedSID } : undefined,
      }
    )
    return { status: response.status, data: response.data }
  } catch (error: unknown) {
    if (!axios.isAxiosError(error)) return { status: 0, error }
    return {
      status: error.response?.status ?? 0,
      data: error.response?.data,
      error,
      retryAfterMs: retryAfterMs(error),
    }
  }
}

function runRefresh(refreshEpoch: number): Promise<RefreshOutcome> {
  const previousUserId = useAuthStore.getState().auth.user?.id
  return createRefreshRunner({
    request: requestRefresh,
    getExpectedSID: () => useAuthStore.getState().auth.session?.sid,
    parseBundle: (value) => (isAuthBundle(value) ? value : null),
    acceptBundle: (bundle) => applyAuthBundle(bundle, false),
    clear: (synchronizeTabs, bootstrapState) =>
      clearAuthentication(synchronizeTabs, bootstrapState),
    onSessionMismatch: () => announceAccountChange(previousUserId),
    markTransient: () => useAuthStore.getState().auth.setBootstrapState('idle'),
    wait: waitForRefreshRace,
    isCurrent: () => authEpoch === refreshEpoch,
  })()
}

async function performRefreshWithBrowserLock(
  refreshEpoch: number
): Promise<RefreshOutcome> {
  try {
    // `return await`: a rejected lock request (e.g. SecurityError in an
    // opaque-origin frame) must reach the catch below as a temporary failure.
    if (typeof navigator === 'undefined' || !navigator.locks) {
      return await runRefresh(refreshEpoch)
    }
    return await navigator.locks.request(
      'new-api:auth-refresh',
      { mode: 'exclusive' },
      () => runRefresh(refreshEpoch)
    )
  } catch (error: unknown) {
    useAuthStore.getState().auth.setBootstrapState('idle')
    return { kind: 'transient_error', error }
  }
}

export function refreshAuthentication(): Promise<RefreshOutcome> {
  if (accountChangeReloadPending) {
    // This tab is signed out and the browser's session is the other
    // account's: a refresh (necessarily without this tab's session id) would
    // adopt it. Callers treat this like the mismatch itself: no replay.
    return Promise.resolve({
      kind: 'out_of_sync',
      code: 'AUTH_SESSION_MISMATCH',
    })
  }
  if (!refreshPromise) {
    const refreshEpoch = authEpoch
    refreshPromise = performRefreshWithBrowserLock(refreshEpoch)
      .then((outcome) => {
        // A newer sign-in or sign-out supersedes this answer; only a failure
        // of the server's own answer pauses further attempts.
        if (
          outcome.kind === 'transient_error' &&
          authEpoch === refreshEpoch &&
          !(outcome.error instanceof AuthRefreshSupersededError)
        ) {
          rememberTransientRefresh(outcome)
        }
        return outcome
      })
      .finally(() => {
        refreshPromise = null
      })
  }
  return refreshPromise
}

function currentValidAuthBundle(): AuthBundle | null {
  const auth = useAuthStore.getState().auth
  if (
    !auth.user ||
    !auth.accessToken ||
    !auth.accessExpiresAt ||
    !auth.session ||
    auth.accessExpiresAt <= Math.floor(Date.now() / 1000)
  ) {
    return null
  }
  return {
    access_token: auth.accessToken,
    token_type: 'Bearer',
    access_expires_at: auth.accessExpiresAt,
    user: auth.user,
    session: auth.session,
  }
}

/**
 * Resolve authentication from memory, or from the server when memory is empty.
 *
 * Use this wherever the answer decides what the user sees: route guards that
 * redirect on the result, and the sign-in page. It contacts the server on a
 * cold cache even when no session hint is present, so a usable Refresh Cookie
 * is always honoured.
 *
 * Shortly after a temporary failure (see `rememberTransientRefresh`) it returns
 * that failure without a request; `retryAuthentication` asks again at once.
 */
export async function resolveAuthentication(): Promise<RefreshOutcome> {
  const bundle = currentValidAuthBundle()
  if (bundle) {
    useAuthStore.getState().auth.setBootstrapState('complete')
    return { kind: 'authenticated', bundle }
  }

  const auth = useAuthStore.getState().auth
  const hasStaleSession = Boolean(auth.user && auth.session)
  if (auth.bootstrapState === 'complete' && !hasStaleSession) {
    return { kind: 'anonymous' }
  }

  const transient = currentTransientRefresh()
  if (transient) return transient

  auth.setBootstrapState('checking')
  return refreshAuthentication()
}

/**
 * Resolve authentication again now, without the pause that follows a
 * temporary failure. For an explicit user action such as a Retry button.
 */
export function retryAuthentication(): Promise<RefreshOutcome> {
  clearTransientRefresh()
  return resolveAuthentication()
}

/**
 * Resolve authentication on the public boot path, skipping a refresh that the
 * server's session hint says would fail.
 *
 * The skip leaves `bootstrapState` at `idle` rather than `complete`: a missing
 * hint is not a server verdict, so it must not be recorded as a finished
 * anonymous check. `resolveAuthentication` therefore still reaches the network
 * later, which is what lets a hintless visitor holding a valid Refresh Cookie
 * recover the moment authentication actually matters.
 */
export async function bootstrapAuthentication(): Promise<RefreshOutcome> {
  if (!currentValidAuthBundle() && !hasSessionHint()) {
    const auth = useAuthStore.getState().auth
    if (!auth.user && !auth.session) {
      return { kind: 'anonymous' }
    }
  }
  return resolveAuthentication()
}

export function getCommonHeaders(): Record<string, string> {
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
  }
  const accessToken = useAuthStore.getState().auth.accessToken
  if (accessToken) {
    headers.Authorization = `Bearer ${accessToken}`
  }
  return headers
}

export async function getFreshAuthHeaders(): Promise<Record<string, string>> {
  const auth = useAuthStore.getState().auth
  const refreshBefore = Math.floor(Date.now() / 1000) + 60
  if (
    auth.accessToken &&
    auth.accessExpiresAt &&
    auth.accessExpiresAt > refreshBefore
  ) {
    return getCommonHeaders()
  }

  const outcome = await refreshAuthentication()
  if (outcome.kind === 'authenticated') {
    return getCommonHeaders()
  }

  const current = useAuthStore.getState().auth
  if (
    current.accessToken &&
    current.accessExpiresAt &&
    current.accessExpiresAt > Math.floor(Date.now() / 1000)
  ) {
    return getCommonHeaders()
  }

  if (outcome.kind === 'transient_error') {
    throw new Error(t('Request failed'), { cause: outcome.error })
  }
  if (
    outcome.kind === 'out_of_sync' &&
    (outcome.code === 'AUTH_SESSION_MISMATCH' ||
      outcome.code === 'AUTH_BUNDLE_USER_MISMATCH')
  ) {
    // The tab is reloading to name the new account; no toast before that.
    throw new axios.CanceledError('The signed-in account changed')
  }
  throw new Error(t('Session expired!'))
}

/**
 * Check the session when a tab comes back (visible again, or restored from
 * the back/forward cache) and the browser has signed in as another user, or
 * signed out, since this tab last looked. No request when nothing changed.
 */
export async function checkSessionAfterResume(): Promise<RefreshOutcome | null> {
  const auth = useAuthStore.getState().auth
  if (!auth.user || !auth.session) return null
  const marker = readAuthUserMarker()
  if (marker === null || marker === String(auth.user.id)) return null
  // A mismatch reloads with the account-change notice; a 401 is 'anonymous'.
  return refreshAuthentication()
}
