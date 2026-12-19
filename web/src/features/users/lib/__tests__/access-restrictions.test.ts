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

import {
  blocksEveryModel,
  isUserRestricted,
  matchDeniedModel,
  sameAccessRestrictions,
} from '../access-restrictions'

// Shared with the server matcher (model.MatchDeniedModel); copied verbatim
// from the specification's vector table. `expected` is the first matching rule.
const vectors: Array<[number, string[], string, string | null]> = [
  [1, ['claude'], 'claude-3-5-sonnet-20241022', 'claude'],
  [2, ['claude'], 'anthropic/claude-3-opus', 'claude'],
  [3, ['claude'], 'us.anthropic.claude-sonnet-4', 'claude'],
  [4, ['claude'], 'Claude-Opus-4', 'claude'],
  [5, ['CLAUDE'], 'claude-3-haiku', 'CLAUDE'],
  [6, ['claude'], 'gpt-4o', null],
  [7, ['gpt-4o'], 'gpt-4o', 'gpt-4o'],
  [8, ['gpt-4o'], 'gpt-4o-mini', 'gpt-4o'],
  [9, ['gpt-4*'], 'gpt-4o', 'gpt-4*'],
  [10, ['gpt-4*'], 'GPT-4-Turbo', 'gpt-4*'],
  [11, ['gpt-4*'], 'chatgpt-4o-latest', null],
  [12, ['gpt*'], 'openai/gpt-4o', null],
  [13, ['*-thinking'], 'claude-3-7-sonnet-thinking', '*-thinking'],
  [14, ['*-thinking'], 'claude-3-7-sonnet-thinking-high', null],
  [15, ['claude*sonnet*'], 'claude-3-5-sonnet-20241022', 'claude*sonnet*'],
  [16, ['claude*sonnet*'], 'claude-3-opus', null],
  [17, ['gemini-*-pro'], 'gemini-2.5-pro', 'gemini-*-pro'],
  [18, ['gemini-*-pro'], 'gemini-2.5-pro-preview', null],
  [19, ['*/claude*'], 'anthropic/claude-3-opus', '*/claude*'],
  [20, ['a*b'], 'ab', 'a*b'],
  [21, ['a*b'], 'acb', 'a*b'],
  [22, ['a*b'], 'abc', null],
  [23, ['*'], 'gpt-4o', '*'],
  [24, ['**'], 'x', '**'],
  [25, ['*'], '', null],
  [26, ['claude'], '', null],
  [27, [''], 'gpt-4o', null],
  [28, ['', 'gpt'], 'gpt-4o', 'gpt'],
  [29, ['gpt-4*', 'claude'], 'claude-3', 'claude'],
  [30, ['claude', 'claude-3*'], 'claude-3', 'claude'],
  [31, ['gpt-4?'], 'gpt-4o', null],
  [32, ['gpt-4?'], 'gpt-4?', 'gpt-4?'],
  [33, ['[a]'], 'x[a]y', '[a]'],
  [34, ['通义'], '通义千问-max', '通义'],
  [35, ['Ä'], 'ä-model', null],
  [36, ['Qwen*MAX'], 'qwen2.5-max', 'Qwen*MAX'],
  [37, ['*sonnet'], 'claude-3-5-sonnet-20241022', null],
  [38, ['*sonnet*'], 'claude-3-5-sonnet-20241022', '*sonnet*'],
  [39, [], 'gpt-4o', null],
]

describe('matchDeniedModel', () => {
  it.each(vectors)(
    'vector %i: rules %j against %j returns %j',
    (_id, rules, model, expected) => {
      expect(matchDeniedModel(rules, model)).toBe(expected)
    }
  )
})

describe('blocksEveryModel', () => {
  it.each([
    [['*'], true],
    [['claude', '***'], true],
    [['gpt-4*'], false],
    [['*-thinking'], false],
    [[''], false],
    [[], false],
  ])('rules %j block every model: %s', (rules, expected) => {
    expect(blocksEveryModel(rules)).toBe(expected)
  })
})

describe('isUserRestricted', () => {
  it.each([
    [undefined, false],
    [{ denied_groups: [], denied_models: [] }, false],
    [{ denied_groups: ['vip'], denied_models: [] }, true],
    [{ denied_groups: [], denied_models: ['claude'] }, true],
  ])('restrictions %j count as restricted: %s', (restrictions, expected) => {
    expect(isUserRestricted(restrictions)).toBe(expected)
  })
})

describe('sameAccessRestrictions', () => {
  const loaded = { denied_groups: ['vip'], denied_models: ['claude', 'gpt-4*'] }

  it('treats copies with the same entries in the same order as unchanged', () => {
    expect(
      sameAccessRestrictions(loaded, {
        denied_groups: ['vip'],
        denied_models: ['claude', 'gpt-4*'],
      })
    ).toBe(true)
  })

  it.each([
    [{ denied_groups: [], denied_models: ['claude', 'gpt-4*'] }],
    [{ denied_groups: ['vip'], denied_models: ['gpt-4*', 'claude'] }],
    [{ denied_groups: ['vip'], denied_models: ['claude'] }],
  ])('treats %j as a change', (edited) => {
    expect(sameAccessRestrictions(loaded, edited)).toBe(false)
  })
})
