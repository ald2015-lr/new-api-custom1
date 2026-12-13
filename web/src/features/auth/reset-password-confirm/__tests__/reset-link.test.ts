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
import { expect, it } from 'vitest'

import { Route as ResetRoute } from '@/routes/(auth)/reset'
import { Route as UserResetRoute } from '@/routes/(auth)/user/reset'

import {
  readResetLinkFailure,
  resetPasswordSearchSchema,
} from '../lib/reset-link'

it.each([
  ['a text token', { token: 'pr1abc' }, 'pr1abc'],
  [
    'a token the router parsed as a number',
    { token: 1234567890 },
    '1234567890',
  ],
  ['a token with spaces around it', { token: '  pr1abc \n' }, 'pr1abc'],
  ['no token', {}, undefined],
  ['an empty token', { token: '   ' }, undefined],
  ['a null token', { token: null }, undefined],
])('when the link has %s, the page gets %s', (_case, search, token) => {
  expect(resetPasswordSearchSchema.parse(search)).toEqual(
    token === undefined ? {} : { token }
  )
})

it('when an older link also carries the address, the page ignores it', () => {
  expect(
    resetPasswordSearchSchema.parse({ email: 'dana@example.com', token: 'x' })
  ).toEqual({ token: 'x' })
})

it('when the email link or the short /reset address is opened, both pages read the search the same way', () => {
  expect(UserResetRoute.options.validateSearch).toBe(resetPasswordSearchSchema)
  expect(ResetRoute.options.validateSearch).toBe(resetPasswordSearchSchema)
})

it('when the link was used, the failure carries the time it was used', () => {
  expect(
    readResetLinkFailure({
      success: false,
      code: 'PASSWORD_RESET_LINK_USED',
      message: 'used',
      message_key: 'used',
      used_at: 1797177600,
    })
  ).toEqual({
    code: 'PASSWORD_RESET_LINK_USED',
    message: { key: 'used', params: undefined, text: 'used' },
    usedAt: 1797177600,
  })
})

it.each([
  ['a server error', { success: false, code: 'PASSWORD_RESET_SERVER_ERROR' }],
  ['a rate limit', { success: false, message: 'Too many requests' }],
  ['a success', { success: true, data: 'x' }],
])(
  'when the answer is %s, the link is not reported as unusable',
  (_case, reply) => {
    expect(readResetLinkFailure(reply)).toBeNull()
  }
)
