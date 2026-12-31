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
import { describe, expect, it } from 'vitest'

import type { JsonObject, JsonValue } from '../../types'
import { mergeStream } from '../merge-stream'

const stream = (...events: JsonValue[]) =>
  events.map((event) => `data: ${JSON.stringify(event)}\n\n`).join('')

type NamedEvent = JsonObject & { type: string }

const namedStream = (...events: NamedEvent[]) =>
  events
    .map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
    .join('')

const chunk = (delta: JsonValue, finish_reason: string | null = null) => ({
  id: 'chat-1',
  object: 'chat.completion.chunk',
  created: 100,
  model: 'model-a',
  choices: [{ index: 0, delta, finish_reason }],
  usage: null,
})

const call = (index: number, fields: { [key: string]: JsonValue }) => ({
  tool_calls: [{ index, ...fields }],
})

const messageStart = {
  type: 'message_start',
  message: {
    id: 'msg-1',
    type: 'message',
    role: 'assistant',
    model: 'model-b',
    content: [],
    stop_reason: null,
    usage: { input_tokens: 12, output_tokens: 1 },
  },
}

const blockDelta = (index: number, delta: { [key: string]: JsonValue }) => ({
  type: 'content_block_delta',
  index,
  delta,
})

describe('a stream of chat completion chunks', () => {
  it('becomes the whole completion with reasoning, finish reason and usage', () => {
    const text = [
      stream(
        chunk({ role: 'assistant', content: null }),
        chunk({ role: 'assistant', reasoning_content: 'They ask ' }),
        chunk({ reasoning_content: 'for soup.' }),
        chunk({ content: 'Tomato ' }),
        chunk({ content: 'soup' }),
        chunk({}, 'stop'),
        {
          ...chunk({}),
          choices: [],
          usage: { prompt_tokens: 9, completion_tokens: 4 },
        }
      ),
      'data: [DONE]\n\n',
    ].join('')

    expect(mergeStream(text)).toEqual({
      result: {
        id: 'chat-1',
        object: 'chat.completion',
        created: 100,
        model: 'model-a',
        choices: [
          {
            index: 0,
            message: {
              role: 'assistant',
              content: 'Tomato soup',
              reasoning_content: 'They ask for soup.',
            },
            finish_reason: 'stop',
          },
        ],
        usage: { prompt_tokens: 9, completion_tokens: 4 },
      },
    })
  })

  it.each([
    ['an index each', 0, 1],
    // Some providers count no parallel calls.
    ['the same index but their own ids', 0, 0],
  ])('keeps parallel tool calls apart that have %s', (_, first, second) => {
    const merged = mergeStream(
      stream(
        chunk(
          call(first, {
            id: 'call-1',
            type: 'function',
            function: { name: 'weather', arguments: '{"city":' },
          })
        ),
        chunk(call(first, { function: { arguments: '"Porto"}' } })),
        chunk(
          call(second, {
            id: 'call-2',
            type: 'function',
            function: { name: 'clock', arguments: '' },
          })
        ),
        // The name comes again, and is no part of the name.
        chunk(call(second, { function: { name: 'clock', arguments: '{}' } })),
        chunk({}, 'tool_calls')
      )
    )

    expect(merged).toMatchObject({
      result: {
        choices: [
          {
            finish_reason: 'tool_calls',
            message: {
              tool_calls: [
                {
                  id: 'call-1',
                  function: { name: 'weather', arguments: '{"city":"Porto"}' },
                },
                { id: 'call-2', function: { name: 'clock', arguments: '{}' } },
              ],
            },
          },
        ],
      },
    })
  })

  it('keeps several choices and repeated labels as they are', () => {
    const choice = (index: number, content: string) => ({
      ...chunk({}),
      choices: [
        {
          index,
          delta: { content },
          finish_reason: null,
          content_filter_results: { hate: { severity: 'safe' } },
          logprobs: { content: [{ token: content }] },
        },
      ],
    })
    expect(
      mergeStream(
        stream(choice(1, 'B'), choice(0, 'A'), choice(1, 'b'), choice(0, 'a'))
      )
    ).toMatchObject({
      result: {
        choices: [
          { index: 1, message: { content: 'Bb' } },
          {
            index: 0,
            message: { content: 'Aa' },
            content_filter_results: { hate: { severity: 'safe' } },
            logprobs: { content: [{ token: 'A' }, { token: 'a' }] },
          },
        ],
      },
    })
  })

  it('that broke off keeps what came, the error and the torn event', () => {
    const error = { error: { message: 'upstream closed', code: 502 } }
    expect(
      mergeStream(
        `${stream(chunk({ content: 'Toma' }), error)}data: {"id":"chat-1","cho`
      )
    ).toEqual({
      errors: [error, '{"id":"chat-1","cho'],
      result: expect.objectContaining({
        choices: [
          { index: 0, message: { content: 'Toma' }, finish_reason: null },
        ],
      }),
    })
  })

  it('cannot change the prototype of other objects', () => {
    mergeStream(
      `data: {"choices":[{"index":0,"delta":{"__proto__":{"bad":1}}}]}\n\n`.repeat(
        2
      )
    )
    expect({}).not.toHaveProperty('bad')
  })
})

describe('a stream of message events', () => {
  it('becomes the whole message with thinking, tool input and usage', () => {
    const text = namedStream(
      messageStart,
      { type: 'ping' },
      {
        type: 'content_block_start',
        index: 0,
        content_block: { type: 'thinking', thinking: '', signature: '' },
      },
      blockDelta(0, { type: 'thinking_delta', thinking: 'Two ' }),
      blockDelta(0, { type: 'thinking_delta', thinking: 'cities.' }),
      blockDelta(0, { type: 'signature_delta', signature: 'c2ln' }),
      { type: 'content_block_stop', index: 0 },
      {
        type: 'content_block_start',
        index: 1,
        content_block: { type: 'text', text: '', citations: null },
      },
      blockDelta(1, { type: 'text_delta', text: 'Let me ' }),
      blockDelta(1, { type: 'text_delta', text: 'look.' }),
      blockDelta(1, { type: 'citations_delta', citation: { title: 'Atlas' } }),
      {
        type: 'content_block_start',
        index: 2,
        content_block: { type: 'tool_use', id: 't1', name: 'map', input: {} },
      },
      blockDelta(2, { type: 'input_json_delta', partial_json: '{"city":' }),
      blockDelta(2, { type: 'input_json_delta', partial_json: '"Porto"}' }),
      {
        type: 'message_delta',
        delta: { stop_reason: 'tool_use', stop_sequence: null },
        usage: { output_tokens: 40 },
      },
      { type: 'message_stop' }
    )

    expect(mergeStream(text)).toEqual({
      result: {
        id: 'msg-1',
        type: 'message',
        role: 'assistant',
        model: 'model-b',
        content: [
          { type: 'thinking', thinking: 'Two cities.', signature: 'c2ln' },
          {
            type: 'text',
            text: 'Let me look.',
            citations: [{ title: 'Atlas' }],
          },
          { type: 'tool_use', id: 't1', name: 'map', input: { city: 'Porto' } },
        ],
        stop_reason: 'tool_use',
        stop_sequence: null,
        usage: { input_tokens: 12, output_tokens: 40 },
      },
    })
  })

  it('that broke off keeps the tool input as text and shows the error', () => {
    const error = { type: 'error', error: { type: 'overloaded_error' } }
    expect(
      mergeStream(
        namedStream(
          messageStart,
          {
            type: 'content_block_start',
            index: 0,
            content_block: { type: 'tool_use', name: 'map', input: {} },
          },
          blockDelta(0, { type: 'input_json_delta', partial_json: '{"ci' }),
          error
        )
      )
    ).toMatchObject({
      errors: [error],
      result: {
        content: [{ type: 'tool_use', name: 'map', input: '{"ci' }],
        stop_reason: null,
      },
    })
  })
})

it('a stream of Gemini chunks becomes one answer, thoughts apart from the text', () => {
  const part = (...parts: JsonValue[]) => ({
    candidates: [{ index: 0, content: { role: 'model', parts } }],
    modelVersion: 'model-c',
    usageMetadata: { promptTokenCount: 5 },
  })
  const text = stream(
    part({ text: 'Compare ', thought: true }),
    part({ text: 'both.', thought: true }),
    part({ text: 'Take ' }),
    part({ text: 'the train.', thoughtSignature: 'c2ln' }),
    part(
      { functionCall: { name: 'tickets', args: { to: 'Porto' } } },
      { functionCall: { name: 'weather', args: { city: 'Porto' } } }
    ),
    {
      candidates: [{ index: 0, finishReason: 'STOP' }],
      usageMetadata: { promptTokenCount: 5, candidatesTokenCount: 8 },
    }
    // Google separates its events with CRLF.
  ).replaceAll('\n', '\r\n')

  expect(mergeStream(text)).toEqual({
    result: {
      candidates: [
        {
          index: 0,
          content: {
            role: 'model',
            parts: [
              { text: 'Compare both.', thought: true },
              { text: 'Take the train.', thoughtSignature: 'c2ln' },
              { functionCall: { name: 'tickets', args: { to: 'Porto' } } },
              { functionCall: { name: 'weather', args: { city: 'Porto' } } },
            ],
          },
          finishReason: 'STOP',
        },
      ],
      modelVersion: 'model-c',
      usageMetadata: { promptTokenCount: 5, candidatesTokenCount: 8 },
    },
  })
})

describe('a stream of response events', () => {
  const created = {
    type: 'response.created',
    response: { id: 'resp-1', status: 'in_progress', output: [] },
  }
  const parts: NamedEvent[] = [
    {
      type: 'response.output_item.added',
      output_index: 0,
      item: { type: 'reasoning', id: 'r1', summary: [] },
    },
    {
      type: 'response.reasoning_summary_text.delta',
      output_index: 0,
      summary_index: 0,
      delta: 'Looking ',
    },
    {
      type: 'response.reasoning_summary_text.delta',
      output_index: 0,
      summary_index: 0,
      delta: 'it up.',
    },
    {
      type: 'response.output_item.added',
      output_index: 1,
      item: { type: 'message', id: 'm1', content: [] },
    },
    {
      type: 'response.output_text.delta',
      output_index: 1,
      content_index: 0,
      delta: 'One ',
    },
    {
      type: 'response.output_text.delta',
      output_index: 1,
      content_index: 0,
      delta: 'moment',
    },
    {
      type: 'response.output_item.added',
      output_index: 2,
      item: { type: 'function_call', name: 'map', arguments: '' },
    },
    {
      type: 'response.function_call_arguments.delta',
      output_index: 2,
      delta: '{"city":',
    },
    {
      type: 'response.output_item.added',
      output_index: 3,
      item: { type: 'function_call', name: 'clock', arguments: '' },
    },
    {
      type: 'response.output_item.done',
      output_index: 3,
      item: { type: 'function_call', name: 'clock', arguments: '{}' },
    },
  ]
  const collected = [
    {
      type: 'reasoning',
      id: 'r1',
      summary: [{ type: 'summary_text', text: 'Looking it up.' }],
    },
    {
      type: 'message',
      id: 'm1',
      content: [{ type: 'output_text', text: 'One moment' }],
    },
    { type: 'function_call', name: 'map', arguments: '{"city":' },
    { type: 'function_call', name: 'clock', arguments: '{}' },
  ]

  it('is the object of its last event', () => {
    const response = {
      id: 'resp-1',
      status: 'completed',
      output: [{ type: 'message', content: [] }],
      usage: { input_tokens: 3 },
    }
    expect(
      mergeStream(
        namedStream(created, ...parts, { type: 'response.completed', response })
      )
    ).toEqual({ result: response })
  })

  it.each([
    ['that broke off', [], 'in_progress'],
    [
      // Some providers leave it out of the last event.
      'whose last event has no output',
      [
        {
          type: 'response.completed',
          response: { id: 'resp-1', status: 'completed', output: [] },
        },
      ],
      'completed',
    ],
  ])('%s is built from its parts', (_, last, status) => {
    expect(mergeStream(namedStream(created, ...parts, ...last))).toEqual({
      result: { id: 'resp-1', status, output: collected },
    })
  })
})

it.each<[string, string, JsonValue]>([
  [
    'in an unknown format is the list of its events',
    ': keepalive\n\nevent: progress\nid: 1\ndata: {"percent":10}\n\ndata: {"url":"a.png"}\n\n',
    [{ event: 'progress', data: { percent: 10 } }, { url: 'a.png' }],
  ],
  [
    'with nothing but an error shows it',
    'event: error\ndata: {"error":{"message":"no channel"}}\n\n',
    [{ event: 'error', data: { error: { message: 'no channel' } } }],
  ],
  [
    'that is no stream at all is shown too',
    '{"error":{"message":"bad gateway"}}',
    [{ error: { message: 'bad gateway' } }],
  ],
  ['without events is empty', ': keepalive\n\ndata: [DONE]\n\n', []],
])('a stream %s', (_, text, expected) => {
  expect(mergeStream(text)).toEqual(expected)
})
