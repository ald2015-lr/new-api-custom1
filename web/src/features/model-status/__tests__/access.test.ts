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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { createElement, type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { canViewModelStatus, resolveModelStatusAccess } from '../lib/access'

afterEach(() => {
  useAuthStore.getState().auth.reset()
  window.localStorage.clear()
})

function signInAs(role: number) {
  useAuthStore.getState().auth.setUser({ id: 2, username: 'someone', role })
}

/** Answers GET /api/status with `status`; other requests are unexpected. */
function answerStatus(status: Record<string, unknown>) {
  return vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url !== '/api/status') throw new Error(`unexpected request ${url}`)
    return { data: { success: true, data: status } }
  })
}

function newQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } })
}

describe('canViewModelStatus', () => {
  it('allows root while the user page is off', () => {
    expect(
      canViewModelStatus(ROLE.SUPER_ADMIN, {
        fingerprint_public_status_enabled: false,
      })
    ).toBe(true)
  })

  it.each([ROLE.USER, ROLE.ADMIN])(
    'denies role %i while the user page is off',
    (role) => {
      expect(
        canViewModelStatus(role, { fingerprint_public_status_enabled: false })
      ).toBe(false)
    }
  )

  it('allows a user while the user page is on', () => {
    expect(
      canViewModelStatus(ROLE.USER, { fingerprint_public_status_enabled: true })
    ).toBe(true)
  })

  it.each([{}, null, undefined, { fingerprint_public_status_enabled: 'true' }])(
    'denies a user when the status carries no true flag (%j)',
    (status) => {
      expect(canViewModelStatus(ROLE.USER, status)).toBe(false)
    }
  )
})

describe('resolveModelStatusAccess', () => {
  it('lets root in without reading the status', async () => {
    signInAs(ROLE.SUPER_ADMIN)
    const get = answerStatus({ fingerprint_public_status_enabled: false })

    expect(await resolveModelStatusAccess(newQueryClient())).toBe(true)
    expect(get).not.toHaveBeenCalled()
  })

  it('denies a user while the status says the user page is off', async () => {
    signInAs(ROLE.USER)
    answerStatus({ fingerprint_public_status_enabled: false })

    expect(await resolveModelStatusAccess(newQueryClient())).toBe(false)
  })

  it('lets a user in while the status says the user page is on', async () => {
    signInAs(ROLE.USER)
    answerStatus({ fingerprint_public_status_enabled: true })

    expect(await resolveModelStatusAccess(newQueryClient())).toBe(true)
  })

  it('denies a user when the status has no flag', async () => {
    signInAs(ROLE.USER)
    answerStatus({ system_name: 'New API' })

    expect(await resolveModelStatusAccess(newQueryClient())).toBe(false)
  })

  it('denies a user when the status request fails (fails closed)', async () => {
    signInAs(ROLE.USER)
    vi.spyOn(api, 'get').mockRejectedValue(new Error('Network Error'))

    expect(await resolveModelStatusAccess(newQueryClient())).toBe(false)
  })

  it('refreshes an invalidated status before deciding', async () => {
    signInAs(ROLE.USER)
    const client = newQueryClient()
    client.setQueryData(['status'], { fingerprint_public_status_enabled: true })
    await client.invalidateQueries({ queryKey: ['status'] })
    answerStatus({ fingerprint_public_status_enabled: false })

    expect(await resolveModelStatusAccess(client)).toBe(false)
  })
})

describe('saving the user page switch', () => {
  it('makes the guard read the new flag instead of the cached one', async () => {
    signInAs(ROLE.USER)
    const client = newQueryClient()
    const enabled = { fingerprint_public_status_enabled: true }
    client.setQueryData(['status'], enabled)
    window.localStorage.setItem('status', JSON.stringify(enabled))
    vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
    answerStatus({ fingerprint_public_status_enabled: false })
    const { result } = renderHook(() => useUpdateOption(), {
      wrapper: (props: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, props.children),
    })

    await act(() =>
      result.current.mutateAsync({
        key: 'fingerprint_setting.public_status_enabled',
        value: 'false',
      })
    )

    expect(window.localStorage.getItem('status')).toBeNull()
    expect(await resolveModelStatusAccess(client)).toBe(false)
  })
})
