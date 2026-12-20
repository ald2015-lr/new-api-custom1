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
import { describe, expect, test } from 'vitest'

import {
  decideNoticePopup,
  isNoticePopupSuppressed,
  readNoticePopupDescriptor,
} from '../lib/decision'
import type { NoticePopupAckRecord, NoticePopupDescriptor } from '../types'

const R = 1797616147000
const OLD = 1797000000000
const descriptor: NoticePopupDescriptor = {
  revision: R,
  publishedAt: 1797616147,
  version: '9f2c4e1a7b3d5c60',
}

function record(
  fields: Partial<Omit<NoticePopupAckRecord, 'v'>> = {}
): NoticePopupAckRecord {
  return { v: 1, browser: 0, pending: 0, users: [], ...fields }
}

describe('readNoticePopupDescriptor', () => {
  test('a complete descriptor in status is read with camel-case fields', () => {
    expect(
      readNoticePopupDescriptor({
        system_name: 'x',
        notice_popup: {
          revision: R,
          published_at: 1797616147,
          version: '9f2c4e1a7b3d5c60',
        },
      })
    ).toEqual(descriptor)
  })

  test.each([
    ['no status', null],
    ['no descriptor', { system_name: 'x' }],
    ['a missing revision', { notice_popup: { published_at: 1, version: 'a' } }],
    [
      'a zero revision',
      { notice_popup: { revision: 0, published_at: 1, version: 'a' } },
    ],
    [
      'a negative revision',
      { notice_popup: { revision: -5, published_at: 1, version: 'a' } },
    ],
    [
      'a fractional revision',
      { notice_popup: { revision: 1.5, published_at: 1, version: 'a' } },
    ],
    [
      'a string revision',
      { notice_popup: { revision: String(R), published_at: 1, version: 'a' } },
    ],
    ['a missing version', { notice_popup: { revision: R, published_at: 1 } }],
    [
      'an empty version',
      { notice_popup: { revision: R, published_at: 1, version: '' } },
    ],
    [
      'a non-numeric publish time',
      { notice_popup: { revision: R, published_at: 'now', version: 'a' } },
    ],
  ])('status with %s has no descriptor', (_, status) => {
    expect(readNoticePopupDescriptor(status)).toBeNull()
  })
})

describe('decideNoticePopup', () => {
  const user = { id: 7, seenRevision: 0 }

  test('D0: without a descriptor nothing happens, even for a new visitor', () => {
    expect(
      decideNoticePopup({
        descriptor: null,
        user: null,
        record: record(),
        suppressed: false,
      })
    ).toEqual({ kind: 'none' })
  })

  test('D1: an anonymous visitor whose browser closed this revision sees nothing', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: null,
        record: record({ browser: R }),
        suppressed: false,
      })
    ).toEqual({ kind: 'none' })
  })

  test('D2: an anonymous visitor on a suppressed route sees nothing yet', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: null,
        record: record(),
        suppressed: true,
      })
    ).toEqual({ kind: 'none' })
  })

  test('D3: an anonymous visitor who has not closed it sees the popup', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: null,
        record: record({ browser: OLD }),
        suppressed: false,
      })
    ).toEqual({ kind: 'show' })
  })

  test('an anonymous visitor with a stale pending close from an older revision sees the popup', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: null,
        record: record({ browser: OLD, pending: OLD }),
        suppressed: false,
      })
    ).toEqual({ kind: 'show' })
  })

  test('D4: an account the server says has seen it adopts the revision for the browser and the account', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: { id: 7, seenRevision: R },
        record: record({ browser: OLD, users: [[3, OLD]] }),
        suppressed: false,
      })
    ).toEqual({
      kind: 'record',
      record: record({
        browser: R,
        users: [
          [3, OLD],
          [7, R],
        ],
      }),
    })
  })

  test('D4: a pending anonymous close of this revision is consumed by the first account', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: { id: 7, seenRevision: R },
        record: record({ browser: R, pending: R }),
        suppressed: true,
      })
    ).toEqual({
      kind: 'record',
      record: record({ browser: R, pending: 0, users: [[7, R]] }),
    })
  })

  test('D4: a record that already says so is not written again', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: { id: 7, seenRevision: R },
        record: record({ browser: R, users: [[7, R]] }),
        suppressed: false,
      })
    ).toEqual({ kind: 'none' })
  })

  test('D5: an account this browser recorded but the server has not syncs silently', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user,
        record: record({ browser: OLD, pending: OLD, users: [[7, R]] }),
        suppressed: true,
      })
    ).toEqual({
      kind: 'sync',
      record: record({ browser: R, pending: OLD, users: [[7, R]] }),
    })
  })

  test('D6: an anonymous close of this revision is handed to the first account that signs in', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user,
        record: record({ browser: R, pending: R, users: [[3, OLD]] }),
        suppressed: false,
      })
    ).toEqual({
      kind: 'sync',
      record: record({
        browser: R,
        pending: 0,
        users: [
          [3, OLD],
          [7, R],
        ],
      }),
    })
  })

  test('D7: a signed-in user who has not seen it gets nothing on a suppressed route', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user,
        record: record(),
        suppressed: true,
      })
    ).toEqual({ kind: 'none' })
  })

  test('D8: a signed-in user who has not seen it sees the popup', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: { id: 7, seenRevision: OLD },
        record: record({ users: [[7, OLD]] }),
        suppressed: false,
      })
    ).toEqual({ kind: 'show' })
  })

  test('account B sees the popup on a browser where account A closed it', () => {
    expect(
      decideNoticePopup({
        descriptor,
        user: { id: 8, seenRevision: 0 },
        record: record({ browser: R, users: [[7, R]] }),
        suppressed: false,
      })
    ).toEqual({ kind: 'show' })
  })
})

describe('isNoticePopupSuppressed', () => {
  test.each([
    '/setup/',
    '/oauth/$provider',
    '/(auth)/oauth',
    '/_authenticated/oauth/plugin/$key/callback',
    '/_authenticated/chat2link',
    '/_authenticated/system-settings',
  ])('a match with route id %s is suppressed', (routeId) => {
    expect(isNoticePopupSuppressed(['__root__', routeId])).toBe(true)
  })

  test.each([
    ['/(auth)/sign-in', ['/(auth)']],
    ['/(auth)/sign-up', ['/(auth)']],
    ['/(auth)/forgot-password', ['/(auth)']],
    ['/(auth)/reset', ['/(auth)']],
    ['/(auth)/user/reset', ['/(auth)']],
    ['/(auth)/otp', ['/(auth)']],
    ['/(errors)/404', []],
    ['/_authenticated/errors/$error', ['/_authenticated']],
    ['/_authenticated/dashboard/', ['/_authenticated']],
    ['/', []],
    ['/pricing/', []],
  ])(
    'a match ending with route id %s is not suppressed',
    (routeId, parents) => {
      expect(isNoticePopupSuppressed(['__root__', ...parents, routeId])).toBe(
        false
      )
    }
  )

  test('the not-found page, matched as the root route alone, is not suppressed', () => {
    expect(isNoticePopupSuppressed(['__root__'])).toBe(false)
  })
})
