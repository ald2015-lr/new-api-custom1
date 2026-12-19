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
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { initializeFrontendCache } from '@/lib/frontend-cache'

import { NOTICE_POPUP_ACK_STORAGE_KEY } from '../constants'
import {
  ackRecordUserRevision,
  readAckRecord,
  withUserRevision,
  writeAckRecord,
} from '../lib/ack-storage'
import type { NoticePopupAckRecord } from '../types'

const EMPTY: NoticePopupAckRecord = { v: 1, browser: 0, pending: 0, users: [] }

beforeEach(() => {
  localStorage.clear()
})

afterEach(() => {
  localStorage.clear()
})

describe('readAckRecord', () => {
  test('a written record reads back unchanged', () => {
    const saved: NoticePopupAckRecord = {
      v: 1,
      browser: 5,
      pending: 5,
      users: [[7, 5]],
    }
    writeAckRecord(saved)

    expect(readAckRecord()).toEqual(saved)
  })

  test.each([
    ['missing', null],
    ['malformed', '{"v":1,'],
    ['an array', '[1,2]'],
    ['another version', '{"v":2,"browser":5,"pending":0,"users":[]}'],
    ['a string revision', '{"v":1,"browser":"5","pending":0,"users":[]}'],
    ['broken user pairs', '{"v":1,"browser":5,"pending":0,"users":[[7]]}'],
  ])('a %s stored value reads as an empty record', (_, stored) => {
    if (stored !== null) {
      localStorage.setItem(NOTICE_POPUP_ACK_STORAGE_KEY, stored)
    }

    expect(readAckRecord()).toEqual(EMPTY)
  })

  test('storage that throws on read gives an empty record', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied')
    })

    expect(readAckRecord()).toEqual(EMPTY)
  })
})

describe('writeAckRecord', () => {
  test('storage that throws on write is ignored', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('quota')
    })

    expect(() => writeAckRecord({ ...EMPTY, browser: 5 })).not.toThrow()
  })
})

describe('withUserRevision', () => {
  test('writing an existing user moves it to the end with the new revision', () => {
    const next = withUserRevision(
      {
        ...EMPTY,
        users: [
          [7, 1],
          [8, 1],
        ],
      },
      7,
      2
    )

    expect(next.users).toEqual([
      [8, 1],
      [7, 2],
    ])
    expect(ackRecordUserRevision(next, 7)).toBe(2)
    expect(ackRecordUserRevision(next, 9)).toBe(0)
  })

  test('a 21st user drops the oldest pair', () => {
    const users = Array.from({ length: 20 }, (_, index): [number, number] => [
      index + 1,
      1,
    ])

    const next = withUserRevision({ ...EMPTY, users }, 21, 2)

    expect(next.users).toHaveLength(20)
    expect(next.users[0]).toEqual([2, 1])
    expect(next.users.at(-1)).toEqual([21, 2])
  })
})

test('the record survives the frontend cache reset after a cache version change', () => {
  localStorage.setItem('newapi:default:cache-version', 'older-version')
  localStorage.setItem('some-ui-cache', 'x')
  writeAckRecord({ ...EMPTY, browser: 5, pending: 5 })

  initializeFrontendCache()

  expect(localStorage.getItem('some-ui-cache')).toBeNull()
  expect(readAckRecord()).toEqual({ ...EMPTY, browser: 5, pending: 5 })
})
