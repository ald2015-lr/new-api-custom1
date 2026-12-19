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
import { act, renderHook } from '@testing-library/react'
import { useEffect } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { useCountdown, type UseCountdownOptions } from '../use-countdown'

let visibility: DocumentVisibilityState = 'visible'

function setVisibility(state: DocumentVisibilityState) {
  visibility = state
  document.dispatchEvent(new Event('visibilitychange'))
}

/** A countdown that starts on mount, like a dialog that opens with it. */
function renderStartedCountdown(options: UseCountdownOptions) {
  return renderHook(
    (props: UseCountdownOptions) => {
      const countdown = useCountdown(props)
      const start = countdown.start
      useEffect(() => {
        start()
      }, [start])
      return countdown
    },
    { initialProps: options }
  )
}

function advanceSeconds(seconds: number) {
  act(() => {
    vi.advanceTimersByTime(seconds * 1000)
  })
}

beforeEach(() => {
  vi.useFakeTimers()
  visibility = 'visible'
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => visibility,
  })
})

afterEach(() => {
  vi.useRealTimers()
  Reflect.deleteProperty(document, 'visibilityState')
})

test('counting down one step per second ends inactive with the seconds reset to the initial value', () => {
  const { result } = renderStartedCountdown({ initialSeconds: 3 })

  expect(result.current.isActive).toBe(true)
  expect(result.current.secondsLeft).toBe(3)
  advanceSeconds(1)
  expect(result.current.secondsLeft).toBe(2)
  advanceSeconds(1)
  expect(result.current.secondsLeft).toBe(1)
  advanceSeconds(1)
  expect(result.current.isActive).toBe(false)
  expect(result.current.secondsLeft).toBe(3)
})

test('with pauseWhenHidden, seconds that pass while the page is hidden do not count', () => {
  const { result } = renderStartedCountdown({
    initialSeconds: 3,
    pauseWhenHidden: true,
  })

  setVisibility('hidden')
  advanceSeconds(5)
  expect(result.current.isActive).toBe(true)
  expect(result.current.secondsLeft).toBe(3)

  setVisibility('visible')
  advanceSeconds(2)
  expect(result.current.secondsLeft).toBe(1)
  advanceSeconds(1)
  expect(result.current.isActive).toBe(false)
})

test('without pauseWhenHidden, seconds that pass while the page is hidden still count', () => {
  const { result } = renderStartedCountdown({ initialSeconds: 3 })

  setVisibility('hidden')
  advanceSeconds(3)

  expect(result.current.isActive).toBe(false)
})

test('onComplete runs exactly once when the countdown reaches zero', () => {
  const onComplete = vi.fn()
  renderStartedCountdown({ initialSeconds: 2, onComplete })

  advanceSeconds(1)
  expect(onComplete).not.toHaveBeenCalled()
  advanceSeconds(1)
  expect(onComplete).toHaveBeenCalledTimes(1)
  advanceSeconds(5)
  expect(onComplete).toHaveBeenCalledTimes(1)
})

test('a new inline onComplete on every render neither restarts the countdown nor is lost', () => {
  const first = vi.fn()
  const latest = vi.fn()
  const { result, rerender } = renderStartedCountdown({
    initialSeconds: 3,
    onComplete: first,
  })

  advanceSeconds(1)
  rerender({ initialSeconds: 3, onComplete: () => undefined })
  rerender({ initialSeconds: 3, onComplete: latest })
  expect(result.current.secondsLeft).toBe(2)
  advanceSeconds(2)

  expect(first).not.toHaveBeenCalled()
  expect(latest).toHaveBeenCalledTimes(1)
})
