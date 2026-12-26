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
import axios, {
  CanceledError,
  type AxiosRequestConfig,
  type AxiosResponse,
  type InternalAxiosRequestConfig,
} from 'axios'
import { t } from 'i18next'

import {
  applyAuthRotation,
  clearAuthentication,
  getFreshAuthHeaders,
  refreshAuthentication,
} from '@/lib/auth-session'
import { handleServerError } from '@/lib/handle-server-error'
import {
  isSameAuthUserId,
  readAuthUserId,
  reportResponseUserMismatch,
} from '@/lib/response-identity'
import {
  getServerErrorMessage,
  safeServerErrorMessage,
} from '@/lib/server-error-message'
import { checkServerVersionHeader } from '@/lib/stale-bundle'
import { useAuthStore } from '@/stores/auth-store'

declare module 'axios' {
  export interface AxiosRequestConfig {
    skipBusinessError?: boolean
    skipErrorHandler?: boolean
    disableDuplicate?: boolean
    /**
     * For a GET that changes nothing: without an answer after
     * `SLOW_READ_MS` it is sent once more, and the first answer counts. Leave
     * it out for reads that are slow because they are heavy, and for those
     * the server allows only a few times a minute.
     */
    askAgainWhenSlow?: boolean
    skipAuthRefresh?: boolean
    authRetry?: boolean
    acceptAuthRotation?: boolean
    singleUseAuthorization?: boolean
    /** The signed-in user whose access token the request carried. */
    authUserId?: number
    /** Set on the one cache-busting retry after a response for another user. */
    identityRetry?: boolean
  }
}

export type ApiRequestConfig = AxiosRequestConfig

export const api = axios.create({
  baseURL: '',
  withCredentials: true,
  headers: {
    // no-store forbids storage; no-cache also revalidates any older cached response.
    'Cache-Control': 'no-cache, no-store',
  },
})

/**
 * How long a page's read may stay without an answer before it is sent again.
 * One lost connection, between the browser and the server or behind it, can
 * hold a request for half a minute while a new one is answered at once.
 */
export const SLOW_READ_MS = 3_000

/**
 * Reads under way, which an identical read joins. A change that is answered
 * empties the map: a read that began before may show the state before it.
 */
const inFlightGet = new Map<string, Promise<unknown>>()
const plainGet = api.get.bind(api)

/**
 * Settles with the first answer, or with the last failure when none came. The
 * read is not sent again once its user signed out or changed: that request
 * would go out as somebody else. Aborting config.signal ends both requests.
 */
function getAskingAgain(
  url: string,
  config: ApiRequestConfig
): Promise<AxiosResponse> {
  return new Promise((resolve, reject) => {
    const answered = new AbortController()
    const userId = useAuthStore.getState().auth.user?.id
    let pending = 0
    const ask = async () => {
      pending += 1
      try {
        resolve(await plainGet(url, { ...config, signal: answered.signal }))
        clearTimeout(timer)
        answered.abort()
      } catch (error) {
        pending -= 1
        if (pending > 0) return
        clearTimeout(timer)
        reject(error)
      }
    }
    const giveUp = () => {
      clearTimeout(timer)
      answered.abort()
    }
    const timer = setTimeout(() => {
      // A public read may start before the session is restored.
      const sameUser =
        userId === undefined || userId === useAuthStore.getState().auth.user?.id
      if (sameUser) void ask()
    }, SLOW_READ_MS)
    if (config.signal?.aborted) giveUp()
    config.signal?.addEventListener?.('abort', giveUp, { once: true })
    void ask()
  })
}

function originalGet(url: string, config: ApiRequestConfig) {
  return config.askAgainWhenSlow
    ? getAskingAgain(url, config)
    : plainGet(url, config)
}

api.get = ((url: string, config: ApiRequestConfig = {}) => {
  if (config.disableDuplicate) return originalGet(url, config)

  // JSON.stringify gives '{}' for every URLSearchParams.
  const params =
    config.params instanceof URLSearchParams
      ? config.params.toString()
      : JSON.stringify(config.params ?? {})
  const sessionSID = useAuthStore.getState().auth.session?.sid || 'anonymous'
  const key = `${sessionSID}:${url}?${params}`
  const existingRequest = inFlightGet.get(key)
  if (existingRequest) return existingRequest

  const request = originalGet(url, config).finally(() => {
    if (inFlightGet.get(key) === request) inFlightGet.delete(key)
  })
  inFlightGet.set(key, request)
  return request
}) as typeof api.get

function redirectToSignIn(): void {
  if (
    typeof window !== 'undefined' &&
    window.location.pathname !== '/sign-in'
  ) {
    window.location.replace('/sign-in')
  }
}

/** The request's params plus a random `_nc`, so no cache can answer them. */
function cacheBustingParams(
  params: unknown
): URLSearchParams | Record<string, unknown> {
  const token =
    typeof globalThis.crypto?.randomUUID === 'function'
      ? globalThis.crypto.randomUUID()
      : `${Date.now()}-${Math.random().toString(36).slice(2)}`
  if (params instanceof URLSearchParams) {
    const next = new URLSearchParams(params)
    next.set('_nc', token)
    return next
  }
  return { ...(params as Record<string, unknown> | undefined), _nc: token }
}

function isReadMethod(config: ApiRequestConfig): boolean {
  const method = (config.method ?? 'get').toLowerCase()
  return method === 'get' || method === 'head'
}

/** Cancels a response or replay that belongs to a user this tab no longer is. */
function accountChanged(config: ApiRequestConfig): CanceledError<unknown> {
  return new CanceledError(
    'The signed-in account changed',
    undefined,
    config as InternalAxiosRequestConfig
  )
}

api.interceptors.response.use(
  (response) => {
    checkServerVersionHeader(response.headers)
    if (!isReadMethod(response.config)) inFlightGet.clear()

    // A response answered for another user (a shared cache replaying it) never
    // reaches the page. The server names a user only for a request that
    // carried that user's token, so a named answer to a request sent without
    // one is always someone else's. Reads get one cache-busting retry; writes
    // are never sent again.
    const echoed = readAuthUserId(response.headers)
    const sentAs = response.config.authUserId
    if (
      echoed !== undefined &&
      (sentAs === undefined || !isSameAuthUserId(echoed, sentAs))
    ) {
      if (!response.config.identityRetry && isReadMethod(response.config)) {
        return api.request({
          ...response.config,
          identityRetry: true,
          params: cacheBustingParams(response.config.params),
        })
      }
      throw reportResponseUserMismatch()
    }
    if (
      sentAs !== undefined &&
      useAuthStore.getState().auth.user?.id !== sentAs
    ) {
      // The tab changed account while this was in flight: drop it silently.
      throw accountChanged(response.config)
    }

    if (response.config.acceptAuthRotation && response.data?.success === true) {
      applyAuthRotation(response.data.data)
    }

    return response
  },
  async (error) => {
    checkServerVersionHeader(error?.response?.headers)

    const config = error?.config as ApiRequestConfig | undefined
    // A change that failed may still be stored, whole or in part.
    if (config && !isReadMethod(config)) inFlightGet.clear()
    const echoed = readAuthUserId(error?.response?.headers)
    if (
      config &&
      echoed !== undefined &&
      (config.authUserId === undefined ||
        !isSameAuthUserId(echoed, config.authUserId))
    ) {
      throw reportResponseUserMismatch()
    }
    const skipErrorHandler = config?.skipErrorHandler
    const status = error?.response?.status

    if (status === 401) {
      if (config && !config.skipAuthRefresh && !config.authRetry) {
        config.authRetry = true
        const outcome = await refreshAuthentication()
        if (outcome.kind === 'authenticated') {
          // Never replay a request as another user than it was sent as; a
          // request sent without a token is replayed only when it is a read.
          const sameUser =
            config.authUserId === undefined
              ? isReadMethod(config)
              : config.authUserId === outcome.bundle.user.id
          if (!sameUser) throw accountChanged(config)
          const token = useAuthStore.getState().auth.accessToken
          if (token) {
            config.headers = {
              ...config.headers,
              Authorization: `Bearer ${token}`,
            }
          }
          return api.request(config)
        }

        if (
          outcome.kind === 'out_of_sync' &&
          (outcome.code === 'AUTH_SESSION_MISMATCH' ||
            outcome.code === 'AUTH_BUNDLE_USER_MISMATCH')
        ) {
          // The tab is reloading to show which account the browser holds now.
          throw accountChanged(config)
        }

        if (outcome.kind === 'anonymous' || outcome.kind === 'out_of_sync') {
          if (!skipErrorHandler) {
            handleServerError({
              message: t('Session expired!'),
              [safeServerErrorMessage]: true,
              cause: error,
            })
          }
          redirectToSignIn()
        }
      } else if (config?.authRetry) {
        clearAuthentication(false)
        if (!skipErrorHandler) {
          handleServerError({
            message: t('Session expired!'),
            [safeServerErrorMessage]: true,
            cause: error,
          })
        }
        redirectToSignIn()
      } else if (!skipErrorHandler) {
        handleServerError({
          message: t('Session expired!'),
          [safeServerErrorMessage]: true,
          cause: error,
        })
      }
    }
    if (axios.isAxiosError(error)) error.message = getServerErrorMessage(error)
    throw error
  }
)

api.interceptors.request.use(async (config) => {
  if (config.singleUseAuthorization || config.headers.has('X-Security-Proof')) {
    // Refresh before spending a proof/flow, never by replaying its request.
    config.skipAuthRefresh = true
    let headers: Record<string, string>
    try {
      headers = await getFreshAuthHeaders()
    } catch (error) {
      throw axios.AxiosError.from(error, undefined, config)
    }
    for (const [name, value] of Object.entries(headers)) {
      config.headers.set(name, value)
    }
    config.authUserId = headers.Authorization
      ? useAuthStore.getState().auth.user?.id
      : undefined
    return config
  }
  const auth = useAuthStore.getState().auth
  if (auth.accessToken) {
    config.headers.Authorization = `Bearer ${auth.accessToken}`
    config.authUserId = auth.user?.id
  } else {
    config.authUserId = undefined
  }
  return config
})
