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
import assert from 'node:assert/strict'

import { describe, test } from 'vitest'

import { ROLE } from '@/lib/roles'
import type { AuthUser } from '@/stores/auth-store'

import { resolveLogsViewAccess } from '../components/usage-logs-provider'

function viewer(role: number, opsRead?: boolean): AuthUser {
  return {
    id: 2,
    username: 'viewer',
    role,
    permissions:
      opsRead === undefined
        ? undefined
        : { admin_permissions: { ops: { read: opsRead } } },
  }
}

describe('usage log access tier', () => {
  test('keeps users and elevated self views on the self tier', () => {
    assert.equal(resolveLogsViewAccess(viewer(ROLE.USER), 'all'), 'self')
    assert.equal(
      resolveLogsViewAccess(viewer(ROLE.ADMIN, true), 'self'),
      'self'
    )
    assert.equal(
      resolveLogsViewAccess(viewer(ROLE.SUPER_ADMIN), 'self'),
      'self'
    )
  })

  test('distinguishes admin and root while viewing all logs', () => {
    assert.equal(resolveLogsViewAccess(viewer(ROLE.ADMIN), 'all'), 'admin')
    assert.equal(resolveLogsViewAccess(viewer(ROLE.SUPER_ADMIN), 'all'), 'root')
  })

  // The server sends upstream diagnostics (root_info) to ops readers.
  test('gives an admin with ops read the root tier while viewing all logs', () => {
    assert.equal(resolveLogsViewAccess(viewer(ROLE.ADMIN, true), 'all'), 'root')
  })

  test('keeps an admin whose ops read root removed on the admin tier', () => {
    assert.equal(
      resolveLogsViewAccess(viewer(ROLE.ADMIN, false), 'all'),
      'admin'
    )
  })

  test('keeps a common user holding a stale ops cell on the self tier', () => {
    assert.equal(resolveLogsViewAccess(viewer(ROLE.USER, true), 'all'), 'self')
  })

  test('keeps a signed-out viewer on the self tier', () => {
    assert.equal(resolveLogsViewAccess(null, 'all'), 'self')
  })
})
