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
import { useState } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { DEFAULT_CONFIG, DEFAULT_PARAMETER_ENABLED } from '../../constants'
import { createLoadingAssistantMessage } from '../../lib'
import type { Message } from '../../types'
import { useChatHandler } from '../use-chat-handler'
import { useStreamRequest } from '../use-stream-request'

vi.mock('../use-stream-request', () => ({ useStreamRequest: vi.fn() }))

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
})

test.each(['content', 'reasoning'] as const)(
  'keeps every %s chunk when a later chunk starts with the text before it',
  (type) => {
    let onUpdate: (
      type: 'reasoning' | 'content',
      chunk: string
    ) => void = () => {}
    let onComplete = () => {}
    vi.mocked(useStreamRequest).mockReturnValue({
      sendStreamRequest: async (_payload, update, complete) => {
        onUpdate = update
        onComplete = complete
      },
      stopStream: () => {},
      isStreaming: false,
    })
    const { result } = renderHook(() => {
      const [messages, setMessages] = useState<Message[]>([
        createLoadingAssistantMessage(0),
      ])
      const handler = useChatHandler({
        config: { ...DEFAULT_CONFIG, stream: true },
        parameterEnabled: DEFAULT_PARAMETER_ENABLED,
        onMessageUpdate: setMessages,
      })
      return { messages, sendChat: handler.sendChat }
    })

    act(() => result.current.sendChat(result.current.messages))
    // Two chunks inside one flush interval, then one in the next interval.
    act(() => {
      onUpdate(type, '1')
      onUpdate(type, '10')
      vi.runOnlyPendingTimers()
    })
    act(() => {
      onUpdate(type, '1100')
      vi.runOnlyPendingTimers()
    })
    act(() => onComplete())

    const answer = result.current.messages[0]
    expect(
      type === 'content'
        ? answer.versions[0].content
        : answer.reasoning?.content
    ).toBe('1101100')
  }
)
