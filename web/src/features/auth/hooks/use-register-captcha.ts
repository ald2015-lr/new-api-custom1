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
import i18next from 'i18next'
import { useCallback, useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { useStatus } from '@/hooks/use-status'
import { handleServerError } from '@/lib/handle-server-error'
import { AuthOperationError } from '@/lib/secure-verification'
import {
  createServerError,
  getServerErrorStatus,
} from '@/lib/server-error-message'
import { STATUS_QUERY_KEY } from '@/lib/status-query'

import { getRegisterCaptcha } from '../api'
import type { RegisterCaptcha, RegisterCaptchaParams } from '../types'

/** The server answered the request and turned it down. */
function isServerRefusal(outcome: unknown): boolean {
  if (getServerErrorStatus(outcome) !== undefined) return true
  return (
    typeof outcome === 'object' &&
    outcome !== null &&
    (outcome as { success?: unknown }).success === false
  )
}

/**
 * How long the page treats a challenge as valid: a little less than the
 * server's lifetime, which started before the reply arrived, so a submit in
 * the last seconds does not send a challenge the server already dropped.
 */
export function clientCaptchaLifetimeMs(seconds: number): number {
  return Math.max(seconds - 10, seconds / 2) * 1000
}

/** The `/api/status` switch of each page that uses the captcha. */
export type CaptchaStatusKey =
  | 'register_captcha'
  | 'password_reset_captcha'
  | 'login_captcha'

export type RegisterCaptchaOptions = {
  /** The status switch that turns the captcha on; sign-up by default. */
  statusKey?: CaptchaStatusKey
  /**
   * Fetch a challenge as soon as the captcha is on. Off on the sign-in page,
   * which loads one only for a password login (`ensureLoaded`), so visitors
   * who use a passkey or third-party login spend no captcha image.
   */
  autoLoad?: boolean
}

/**
 * The image captcha (6 letters and digits) of the sign-up, sign-in and forgot
 * password pages.
 *
 * A challenge is single use: the server deletes it on every check, right or
 * wrong, so a new one is fetched after each request that carried it. Nothing
 * can be answered or sent while it loads. An expired challenge is only marked
 * as expired; its successor is fetched when the user comes back to the field
 * or submits, so an idle page does not use up the network's captcha budget.
 */
export function useRegisterCaptcha(options: RegisterCaptchaOptions = {}) {
  const { status } = useStatus()
  const queryClient = useQueryClient()
  const statusKey = options.statusKey ?? 'register_captcha'
  const autoLoad = options.autoLoad ?? true
  const enabled = Boolean(status?.[statusKey])
  const [challenge, setChallenge] = useState<RegisterCaptcha | null>(null)
  const [answer, setAnswer] = useState('')
  const [isLoading, setIsLoading] = useState(false)
  const [expired, setExpired] = useState(false)
  // Only the newest request may update the state; older answers are stale.
  const latestRequest = useRef(0)
  // Set while the newest request is out, for calls made before the render
  // that shows it, such as two focus events in a row.
  const loadingRef = useRef(false)
  // Wall-clock expiry, for a timer that fires late in a sleeping tab.
  const expiresAt = useRef(Number.POSITIVE_INFINITY)
  // False once the page is gone: a reply that arrives later must not fetch
  // an image nobody sees, which counts against the network's captcha budget.
  const mounted = useRef(false)
  // The answer input, attached by the captcha field.
  const answerRef = useRef<HTMLInputElement>(null)
  // Where the focus was when the user's focus or submit replaced an expired
  // challenge: the answer takes the focus once the new image is shown.
  const refocusFrom = useRef<Element | null>(null)

  const refresh = useCallback(async () => {
    if (!mounted.current) return
    const request = ++latestRequest.current
    // The shown challenge is spent or stale: it must not be sent again, and
    // an answer typed for its image must not go with the next one.
    setChallenge(null)
    setAnswer('')
    setExpired(false)
    setIsLoading(true)
    loadingRef.current = true
    try {
      const res = await getRegisterCaptcha()
      if (request !== latestRequest.current) return
      if (res?.success && res.data) {
        const seconds = res.data.expires_in
        expiresAt.current =
          seconds > 0
            ? Date.now() + clientCaptchaLifetimeMs(seconds)
            : Number.POSITIVE_INFINITY
        setChallenge(res.data)
        setAnswer('')
        return
      }
      handleServerError(
        createServerError(res, i18next.t('Failed to load the captcha'))
      )
    } catch (error) {
      if (request !== latestRequest.current) return
      handleServerError(
        AuthOperationError.from(error, i18next.t('Failed to load the captcha'))
      )
    } finally {
      if (request === latestRequest.current) {
        setIsLoading(false)
        loadingRef.current = false
      }
    }
  }, [])

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  useEffect(() => {
    if (!enabled) return
    if (autoLoad) void refresh()
    return () => {
      // Ignore a response that arrives after the field went away.
      latestRequest.current += 1
      loadingRef.current = false
    }
  }, [enabled, autoLoad, refresh])

  useEffect(() => {
    const seconds = challenge?.expires_in ?? 0
    if (!enabled || !(seconds > 0)) return
    // Only mark it: fetching here would spend the budget of an idle tab.
    const timer = window.setTimeout(
      () => setExpired(true),
      clientCaptchaLifetimeMs(seconds)
    )
    return () => window.clearTimeout(timer)
  }, [enabled, challenge])

  useEffect(() => {
    const from = refocusFrom.current
    if (!from || isLoading) return
    refocusFrom.current = null
    // The answer, or the button that was pressed, was disabled while the
    // image loaded and lost the focus. Give it to the answer, unless the
    // user went on to another control meanwhile.
    const active = document.activeElement
    if (
      !active ||
      active === from ||
      active === document.body ||
      active.matches(':disabled')
    ) {
      answerRef.current?.focus()
    }
  }, [isLoading, challenge])

  /**
   * Loads a challenge when the captcha is on and none is shown or loading;
   * true when it started one. With `focusAnswer`, the answer takes the focus
   * once the image is shown (the answer itself was focused).
   */
  const ensureLoaded = (focusAnswer = false): boolean => {
    if (!enabled || challenge || loadingRef.current) return false
    if (focusAnswer) {
      refocusFrom.current = document.activeElement ?? document.body
    }
    void refresh()
    return true
  }

  /**
   * Drops the shown challenge and its answer without loading another; the
   * next `ensureLoaded` or `validate` loads one. For a refusal after which
   * no attempt can follow for a while, such as a locked sign-in.
   */
  const discard = () => {
    latestRequest.current += 1
    loadingRef.current = false
    refocusFrom.current = null
    setChallenge(null)
    setAnswer('')
    setExpired(false)
    setIsLoading(false)
  }

  /** Loads a new challenge in place of an expired one; true when it did. */
  const refreshIfExpired = (): boolean => {
    if (!challenge || (!expired && Date.now() < expiresAt.current)) {
      return false
    }
    refocusFrom.current = document.activeElement ?? document.body
    void refresh()
    return true
  }

  const trimmedAnswer = answer.trim()
  const params: RegisterCaptchaParams | undefined =
    enabled && challenge && !expired
      ? { captcha_id: challenge.captcha_id, captcha: trimmedAnswer }
      : undefined

  /**
   * True when the captcha is off or answered; toasts otherwise. An expired
   * challenge is replaced instead of being sent, and a missing one is loaded
   * (a page that loads it lazily, submitted with autofilled fields).
   */
  const validate = (): boolean => {
    if (!enabled) return true
    if (refreshIfExpired()) {
      toast.error(
        i18next.t(
          'The captcha has expired. Please enter the characters of the new one.'
        )
      )
      return false
    }
    if (challenge && trimmedAnswer) return true
    if (!challenge) {
      ensureLoaded()
      // The answer takes the focus once the image is shown.
      refocusFrom.current = document.activeElement ?? document.body
    }
    toast.error(i18next.t('Please complete the captcha.'))
    return false
  }

  /**
   * Call after every request the captcha guards with its response or error,
   * and whether it carried the captcha. Not needed after a request that
   * leaves the page.
   */
  const handleRequestSettled = (outcome: unknown, sentCaptcha: boolean) => {
    // A refusal can come from settings changed since the page read the
    // status (the captcha, email verification or registration switches):
    // read it again, so the page follows the server's current layout.
    if (isServerRefusal(outcome)) {
      void queryClient.invalidateQueries({ queryKey: STATUS_QUERY_KEY })
    }
    // The server spent the challenge it was sent, right or wrong.
    if (sentCaptcha) void refresh()
  }

  return {
    enabled,
    challenge,
    answer,
    setAnswer,
    answerRef,
    isLoading,
    expired,
    // A loading challenge is null, so nothing is ready or sent meanwhile.
    ready: !enabled || Boolean(challenge && trimmedAnswer),
    params,
    refresh,
    refreshIfExpired,
    ensureLoaded,
    discard,
    validate,
    handleRequestSettled,
  }
}

export type RegisterCaptchaState = ReturnType<typeof useRegisterCaptcha>
