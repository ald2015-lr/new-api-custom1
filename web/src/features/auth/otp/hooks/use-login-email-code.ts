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
import { useEffect, useEffectEvent, useRef, useState } from 'react'

import {
  getServerErrorStatus,
  isAnswerMissing,
  isServerErrorCancelled,
  retryAfterMs,
} from '@/lib/server-error-message'
import type { AuthBundle } from '@/stores/auth-store'

import { LOGIN_EMAIL_RESEND_COUNTDOWN, OTP_LENGTH } from '../../constants'
import { useWaitDeadline } from '../../hooks/use-wait-deadline'
import {
  AUTH_FLOW_INVALID,
  EMAIL_ADDRESS_REJECTED,
  EMAIL_ALREADY_TAKEN,
  LOGIN_EMAIL_CHANGED,
  LOGIN_EMAIL_CODE_INVALID,
  LOGIN_EMAIL_REQUIRED,
  LOGIN_LOCKED,
  readAuthGuardRefusal,
} from '../../lib/auth-guard'
import { getLoginEmailOption } from '../../secure-verification/api'
import type { LoginEmailOption } from '../../secure-verification/types'
import {
  sendLoginEmailCode,
  verifyLoginEmailCode,
  type LoginEmailCodeSent,
} from '../api'
import {
  forgetLoginEmailStep,
  saveLoginEmailStep,
  type SavedLoginEmailStep,
} from '../lib/saved-login-email-step'

/** What went wrong last, and with which part of the step. */
export type LoginEmailProblem = {
  part: 'address' | 'send' | 'code'
  error: unknown
  /** The server named a wait, and the failure is over with it. */
  timed?: boolean
}

/** After these the pending sign-in cannot be finished any more. */
function endsLoginFlow(error: unknown): boolean {
  const code = readAuthGuardRefusal(error)?.code
  return (
    code === AUTH_FLOW_INVALID ||
    code === LOGIN_LOCKED ||
    getServerErrorStatus(error) === 401
  )
}

/** The typed address cannot be used; another one can. */
function refusesAddress(error: unknown): boolean {
  const code = readAuthGuardRefusal(error)?.code
  return code === EMAIL_ADDRESS_REJECTED || code === EMAIL_ALREADY_TAKEN
}

/**
 * Seconds until the next mail. The server names the moment; on a device whose
 * clock is wrong it lies anywhere, so only a wait the server can mean counts.
 */
function resendSeconds(sent: LoginEmailCodeSent): number {
  const seconds = sent.resend_at - Date.now() / 1000
  return seconds > 0 && seconds <= LOGIN_EMAIL_RESEND_COUNTDOWN
    ? seconds
    : LOGIN_EMAIL_RESEND_COUNTDOWN
}

interface LoginEmailCodeOptions {
  /** The step as it begins, or as it was before the page was loaded again. */
  start: SavedLoginEmailStep
  onVerified: (bundle: AuthBundle) => Promise<void>
  /** The sign-in has to be started again. */
  onEnded: (error: unknown) => void
}

/**
 * The mailed code of a pending sign-in, and the address of an account that has
 * none or whose own the site refuses.
 */
export function useLoginEmailCode(options: LoginEmailCodeOptions) {
  const [start] = useState(options.start)
  // What the server asks for; its answers can change it.
  const [option, setOption] = useState(start.option)
  const [flowToken, setFlowToken] = useState(start.flowToken)
  // The user types the address.
  const binding = option.email_required === true
  const [step, setStep] = useState(start.step)
  const [address, setAddress] = useState(start.address)
  /** Where the code goes: as the server masks it, or as it was typed. */
  const [recipient, setRecipient] = useState(start.recipient)
  /** Whether the mailbox holds a code of this sign-in. */
  const [codeSent, setCodeSent] = useState(start.codeSent)
  const [code, setCode] = useState('')
  // The code of an account with an address is requested at once.
  const sendsFirst = start.step === 'code' && start.codeSent === 'no'
  const [sending, setSending] = useState(sendsFirst)
  const [verifying, setVerifying] = useState(false)
  const [problem, setProblem] = useState<LoginEmailProblem | null>(null)
  const wait = useWaitDeadline(start.nextMailAt)

  const mounted = useRef(true)
  const requesting = useRef(false)
  const verification = useRef<AbortController | null>(null)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      verification.current?.abort()
    }
  }, [])

  // For a reload of the page. A mail that is on its way then may arrive.
  useEffect(() => {
    saveLoginEmailStep({
      ...start,
      flowToken,
      option,
      step: sending ? 'code' : step,
      address,
      recipient: sending && binding ? address : recipient,
      codeSent: sending ? 'maybe' : codeSent,
      nextMailAt: wait.deadline,
    })
  }, [
    start,
    flowToken,
    option,
    step,
    address,
    recipient,
    codeSent,
    sending,
    binding,
    wait.deadline,
  ])
  // Not for anybody who comes to this tab after the page was left.
  useEffect(() => forgetLoginEmailStep, [])

  /** The next code goes to an address that the user has to type. */
  const askForAddress = (next?: LoginEmailOption) => {
    // The first mail to another address need not wait.
    wait.stop()
    setOption(next ?? { ...option, email_required: true })
    setCode('')
    setCodeSent('no')
    setProblem(null)
    setStep('address')
  }

  const refuseSend = (error: unknown, email?: string) => {
    if (endsLoginFlow(error)) {
      options.onEnded(error)
      return
    }
    setSending(false)
    const refusal = readAuthGuardRefusal(error)
    // The per-address request limit names its wait in a header only.
    const seconds = refusal?.waitSeconds || (retryAfterMs(error) ?? 0) / 1000
    if (seconds > 0) wait.start(seconds)
    if (email && refusesAddress(error)) {
      setStep('address')
      setProblem({ part: 'address', error })
      return
    }
    if (refusal?.code === LOGIN_EMAIL_REQUIRED) {
      askForAddress(refusal.emailOption)
    }
    if (isAnswerMissing(error)) {
      // The mail may have left all the same. The code works then.
      setCodeSent('maybe')
      setStep('code')
      if (email) setRecipient(email)
    }
    setProblem({ part: 'send', error, timed: seconds > 0 })
  }

  /** Mails a code: to `email` while an address is being bound. */
  const send = async (email?: string) => {
    if (requesting.current) return
    requesting.current = true
    setSending(true)
    setProblem(null)
    if (email) setAddress(email)
    try {
      const sent = await sendLoginEmailCode(flowToken, email)
      if (!mounted.current) return
      setRecipient(sent.email)
      setCodeSent(sent.unconfirmed ? 'maybe' : 'yes')
      setCode('')
      setStep('code')
      setSending(false)
      wait.start(resendSeconds(sent))
    } catch (error) {
      if (mounted.current) refuseSend(error, email)
    } finally {
      requesting.current = false
    }
  }

  const firstSend = useRef(sendsFirst)
  const sendFirstCode = useEffectEvent(() => {
    if (!firstSend.current) return
    firstSend.current = false
    void send()
  })
  useEffect(() => sendFirstCode(), [])

  const refuseCode = (error: unknown) => {
    const refusal = readAuthGuardRefusal(error)
    if (refusal?.code === LOGIN_EMAIL_REQUIRED) {
      // The code was right already, but that answer got lost.
      askForAddress(refusal.emailOption)
      return
    }
    if (refusesAddress(error) || refusal?.code === LOGIN_EMAIL_CHANGED) {
      // The code is spent and the next one need not wait.
      setCode('')
      setCodeSent('no')
      wait.stop()
      if (refusesAddress(error)) {
        setStep('address')
        setProblem({ part: 'address', error })
        return
      }
      setOption(
        refusal?.emailOption ?? { ...option, email_required: undefined }
      )
      void send()
      return
    }
    if (refusal?.code === LOGIN_EMAIL_CODE_INVALID) setCode('')
    setProblem({ part: 'code', error })
  }

  const verify = async (value: string) => {
    if (requesting.current) return
    requesting.current = true
    const controller = new AbortController()
    verification.current = controller
    setVerifying(true)
    setProblem(null)
    try {
      const result = await verifyLoginEmailCode(
        flowToken,
        value,
        controller.signal
      )
      if (!mounted.current) return
      if ('require_verification' in result) {
        // The site refuses the address the code went to.
        requesting.current = false
        setFlowToken(result.flow_token)
        setVerifying(false)
        askForAddress(getLoginEmailOption(result))
        return
      }
      forgetLoginEmailStep()
      // The step stays busy until the page is left.
      await options.onVerified(result)
    } catch (error) {
      requesting.current = false
      if (!mounted.current || isServerErrorCancelled(error)) return
      if (endsLoginFlow(error)) {
        options.onEnded(error)
        return
      }
      setVerifying(false)
      refuseCode(error)
    }
  }

  return {
    step,
    option,
    binding,
    address,
    recipient,
    codeSent,
    code,
    sending,
    verifying,
    problem,
    wait,
    /** Mails a code to a newly typed address. */
    sendTo: (email: string) => void send(email),
    /** Mails a new code to the same address. */
    resend: () => void send(binding ? recipient : undefined),
    /** The typed code; a complete one is checked at once. */
    enterCode: (value: string) => {
      if (verifying) return
      setCode(value)
      if (value.length === OTP_LENGTH && value !== code) void verify(value)
    },
    /** Checks the typed code again, for example after a lost connection. */
    submitCode: () => {
      if (code.length === OTP_LENGTH) void verify(code)
    },
    changeAddress: () => {
      setProblem(null)
      setStep('address')
    },
    /** Back to the code of the previous address. */
    keepAddress: () => {
      setProblem(null)
      setStep('code')
    },
    cancel: () => verification.current?.abort(),
  }
}

export type LoginEmailCode = ReturnType<typeof useLoginEmailCode>
