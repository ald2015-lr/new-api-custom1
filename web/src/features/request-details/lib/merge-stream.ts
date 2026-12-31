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
import type { JsonObject, JsonValue } from '../types'

function isJsonObject(value: unknown): value is JsonObject {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/** The value, or the text itself when it is no JSON or was broken off. */
function parseJson(text: string): JsonValue {
  try {
    return JSON.parse(text) as JsonValue
  } catch {
    return text
  }
}

function objectsIn(value: JsonValue | undefined): JsonObject[] {
  return Array.isArray(value) ? value.filter(isJsonObject) : []
}

/** The entry of a list with this index, which is added when it is missing. */
function entryAt(list: JsonObject[], index: JsonValue): JsonObject {
  let entry = list.find((other) => other.index === index)
  if (!entry) {
    entry = { index }
    list.push(entry)
  }
  return entry
}

/** Takes over fields that hold a whole value; an empty one replaces nothing. */
function setFields(target: JsonObject, fields: JsonObject) {
  for (const [key, value] of Object.entries(fields)) {
    const empty = value === null || value === ''
    if (!empty || !Object.hasOwn(target, key)) target[key] = value
  }
}

/** Some providers repeat these in every chunk; they are never sent in parts. */
const WHOLE_FIELDS = new Set(['id', 'type', 'role', 'name', 'format'])

/** Adds the next part of something that is sent in parts. */
function addDelta(
  target: JsonObject,
  delta: { [key: string]: JsonValue | undefined }
) {
  for (const [key, value] of Object.entries(delta)) {
    // Assigning this key would change the prototype of the target.
    if (value === undefined || key === '__proto__') continue
    const current = Object.hasOwn(target, key) ? target[key] : undefined
    if (typeof value === 'string' && typeof current === 'string') {
      if (!WHOLE_FIELDS.has(key)) target[key] = current + value
      else if (current === '') target[key] = value
    } else if (Array.isArray(value) && Array.isArray(current)) {
      for (const item of value) addItem(current, item)
    } else if (isJsonObject(value) && isJsonObject(current)) {
      addDelta(current, value)
    } else if (value !== null || current === undefined) {
      target[key] = value
    }
  }
}

/** Goes on with the entry that has the same index, such as a tool call. */
function addItem(list: JsonValue[], item: JsonValue) {
  if (!isJsonObject(item) || item.index === undefined) {
    list.push(item)
    return
  }
  const begun = objectsIn(list)
    .reverse()
    .find((other) => other.index === item.index)
  // Some providers give every parallel call the index 0, but its own id.
  if (!begun || (begun.id && item.id && begun.id !== item.id)) list.push(item)
  else addDelta(begun, item)
}

function mergeChatChunks(chunks: JsonObject[]): JsonObject {
  const result: JsonObject = {}
  const choices: JsonObject[] = []
  let usage: JsonValue = null
  for (const chunk of chunks) {
    const { choices: some, usage: counted, error: _error, ...fields } = chunk
    setFields(result, fields)
    usage = counted ?? usage
    for (const choice of objectsIn(some)) {
      const { index = 0, delta, text, logprobs, ...rest } = choice
      const merged = entryAt(choices, index)
      addDelta(merged, { message: delta, text, logprobs })
      setFields(merged, rest)
    }
  }
  if (result.object === 'chat.completion.chunk') {
    result.object = 'chat.completion'
  }
  result.choices = choices
  if (usage !== null) result.usage = usage
  return result
}

function mergeGeminiChunks(chunks: JsonObject[]): JsonObject {
  const result: JsonObject = {}
  const candidates: JsonObject[] = []
  for (const { candidates: some, error: _error, ...fields } of chunks) {
    result.candidates = candidates
    setFields(result, fields)
    for (const { index = 0, content, ...rest } of objectsIn(some)) {
      const candidate = entryAt(candidates, index)
      if (isJsonObject(content)) {
        const { parts, ...about } = content
        const merged = isJsonObject(candidate.content) ? candidate.content : {}
        candidate.content = merged
        setFields(merged, about)
        const all = Array.isArray(merged.parts) ? merged.parts : []
        merged.parts = all
        for (const part of objectsIn(parts)) addGeminiPart(all, part)
      }
      setFields(candidate, rest)
    }
  }
  return result
}

/** Text goes on in the last part, unless that was a thought or is signed. */
function addGeminiPart(parts: JsonValue[], part: JsonObject) {
  const last = parts.at(-1)
  if (
    isJsonObject(last) &&
    typeof last.text === 'string' &&
    typeof part.text === 'string' &&
    Boolean(last.thought) === Boolean(part.thought) &&
    last.thoughtSignature === undefined
  ) {
    parts[parts.length - 1] = { ...part, text: last.text + part.text }
  } else {
    parts.push(part)
  }
}

function mergeMessageEvents(events: JsonObject[]): JsonObject {
  const result: JsonObject = {}
  const usage: JsonObject = {}
  const blocks = new Map<JsonValue | undefined, JsonObject>()
  const inputs = new Map<JsonObject, string>()
  for (const event of events) {
    if (event.type === 'message_start' && isJsonObject(event.message)) {
      Object.assign(result, event.message)
      if (isJsonObject(result.usage)) setFields(usage, result.usage)
    } else if (
      event.type === 'content_block_start' &&
      isJsonObject(event.content_block)
    ) {
      blocks.set(event.index, event.content_block)
    } else if (
      event.type === 'content_block_delta' &&
      isJsonObject(event.delta)
    ) {
      const { type: _type, partial_json, citation, ...rest } = event.delta
      const block = blocks.get(event.index) ?? {}
      blocks.set(event.index, block)
      if (typeof partial_json === 'string') {
        inputs.set(block, (inputs.get(block) ?? '') + partial_json)
      }
      addDelta(block, {
        ...rest,
        citations: citation === undefined ? undefined : [citation],
      })
    } else if (event.type === 'message_delta') {
      const { type: _type, delta, usage: counted, ...rest } = event
      setFields(result, rest)
      if (isJsonObject(delta)) setFields(result, delta)
      if (isJsonObject(counted)) setFields(usage, counted)
    }
  }
  // A tool call that was broken off keeps the text it had until then.
  for (const [block, json] of inputs) if (json) block.input = parseJson(json)
  result.content = [...blocks.values()]
  if (Object.keys(usage).length > 0) result.usage = usage
  return result
}

/** Where the text of an event goes: a field of the item, or of a part of it. */
const RESPONSE_DELTAS = new Map<
  JsonValue | undefined,
  { field: string; list?: 'content' | 'summary'; part?: string }
>([
  [
    'response.output_text.delta',
    { list: 'content', part: 'output_text', field: 'text' },
  ],
  [
    'response.refusal.delta',
    { list: 'content', part: 'refusal', field: 'refusal' },
  ],
  [
    'response.reasoning_text.delta',
    { list: 'content', part: 'reasoning_text', field: 'text' },
  ],
  [
    'response.reasoning_summary_text.delta',
    { list: 'summary', part: 'summary_text', field: 'text' },
  ],
  ['response.function_call_arguments.delta', { field: 'arguments' }],
  ['response.mcp_call_arguments.delta', { field: 'arguments' }],
  ['response.custom_tool_call_input.delta', { field: 'input' }],
  ['response.code_interpreter_call_code.delta', { field: 'code' }],
])

function mergeResponseEvents(events: JsonObject[]): JsonObject {
  let response: JsonObject = {}
  const items = new Map<JsonValue | undefined, JsonObject>()
  const parts = new Map<string, JsonObject>()
  for (const event of events) {
    // The last of them, completed or failed, is the whole answer.
    if (isJsonObject(event.response)) response = event.response
    // An item is sent when it begins and again when it is complete.
    if (isJsonObject(event.item)) items.set(event.output_index, event.item)
    const target = RESPONSE_DELTAS.get(event.type)
    if (!target || typeof event.delta !== 'string') continue
    let holder = items.get(event.output_index) ?? {}
    items.set(event.output_index, holder)
    if (target.list && target.part) {
      const index = event.summary_index ?? event.content_index
      const key = `${event.output_index}:${target.list}:${index}`
      const part = parts.get(key) ?? { type: target.part }
      if (!parts.has(key)) {
        parts.set(key, part)
        addDelta(holder, { [target.list]: [part] })
      }
      holder = part
    }
    addDelta(holder, { [target.field]: event.delta })
  }
  const complete = Array.isArray(response.output) && response.output.length > 0
  if (complete || items.size === 0) return response
  return { ...response, output: [...items.values()] }
}

function mergerFor(data: JsonObject) {
  const type = typeof data.type === 'string' ? data.type : ''
  if (type.startsWith('response.')) return mergeResponseEvents
  if (/^(message|content_block)_/.test(type)) return mergeMessageEvents
  if (Array.isArray(data.choices)) return mergeChatChunks
  if (Array.isArray(data.candidates) || data.usageMetadata) {
    return mergeGeminiChunks
  }
  return undefined
}

/** The events of a stream; what is no JSON stays text. */
function parseEvents(text: string): { name: string; data: JsonValue }[] {
  const events = []
  for (const block of text.split(/\r?\n\r?\n/)) {
    let name = ''
    const lines: string[] = []
    for (const line of block.split(/\r?\n/)) {
      if (line.startsWith('event:')) name = line.slice(6).trim()
      else if (line.startsWith('data:')) lines.push(line.slice(5))
      // An error may stand in the stream without being an event.
      else if (!/^(:|id:|retry:)/.test(line)) lines.push(line)
    }
    const data = lines.join('\n').trim()
    if (data && data !== '[DONE]') events.push({ name, data: parseJson(data) })
  }
  return events
}

/**
 * A streamed answer as one object: `result` is what the same request without
 * streaming would have been answered with, as far as it came, and `errors` are
 * the error events, if any. A stream in another format is the list of its
 * events.
 */
export function mergeStream(text: string): JsonValue {
  const events = parseEvents(text)
  const objects = events.map((event) => event.data).filter(isJsonObject)
  const merge = objects.map(mergerFor).find(Boolean)
  if (!merge) {
    return events.map(({ name, data }) => (name ? { event: name, data } : data))
  }
  const result = merge(objects)
  const errors = events
    .map((event) => event.data)
    .filter(
      (data) => !isJsonObject(data) || data.type === 'error' || data.error
    )
  // Before the result, which can be long.
  return errors.length > 0 ? { errors, result } : { result }
}
