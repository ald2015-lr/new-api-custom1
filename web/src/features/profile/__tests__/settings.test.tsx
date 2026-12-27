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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import {
  AUTH_RESPONSE_USER_MISMATCH,
  PROFILE_OWNER_MISMATCH,
  PROFILE_OWNER_MISMATCH_MESSAGE,
  subscribeResponseUserMismatch,
} from '@/lib/response-identity'
import { ROLE } from '@/lib/roles'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

import { updateUserSettings } from '../api'
import { ProfileSettingsCard } from '../components/profile-settings-card'
import { SidebarModulesCard } from '../components/sidebar-modules-card'
import { NotificationTab } from '../components/tabs/notification-tab'
import type { UserProfile } from '../types'

const profile: UserProfile = {
  id: 1,
  username: 'alice',
  display_name: 'Alice',
  role: 1,
  group: 'default',
  quota: 1000000,
  used_quota: 0,
  request_count: 0,
  status: 1,
  aff_count: 0,
  aff_quota: 0,
  aff_history_quota: 0,
  created_time: 0,
}
const settings = {
  notify_type: 'webhook',
  quota_warning_threshold: 1200,
  notification_email: '',
  webhook_url: 'https://example.com/notify',
  webhook_secret: 'webhook-secret',
  bark_url: '',
  gotify_url: '',
  gotify_token: '',
  gotify_priority: 5,
  accept_unset_model_ratio_model: true,
  record_ip_log: true,
  upstream_model_update_notify_enabled: true,
}

function bundleFor(id: number): AuthBundle {
  return {
    access_token: `token-${id}`,
    token_type: 'Bearer',
    access_expires_at: Math.floor(Date.now() / 1000) + 600,
    user: { id, username: `user-${id}`, role: 1 },
    session: {
      sid: `session-${id}`,
      current: true,
      login_method: 'password',
      ip: '127.0.0.1',
      user_agent: 'test',
      created_at: 1,
      last_active_at: 1,
      expires_at: 1_900_000_000,
    },
  }
}

beforeEach(() => {
  useAuthStore.getState().auth.setBundle(bundleFor(profile.id))
})

afterEach(() => {
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset('idle')
})

/** The body a PUT sends over the wire: undefined fields are left out. */
function sentBody(put: { mock: { calls: unknown[][] } }): unknown {
  return JSON.parse(JSON.stringify(put.mock.calls[0][1]))
}

describe('user settings saves across profile and security', () => {
  it('disabling IP recording sends the latest complete notification settings', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: { ...profile, setting: JSON.stringify(settings) },
      },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    await updateUserSettings({ record_ip_log: false })
    expect(get).toHaveBeenCalledWith('/api/user/self')
    expect(put).toHaveBeenCalledWith('/api/user/setting', {
      ...settings,
      record_ip_log: false,
    })
  })

  it('saving IP recording for a user with no settings supplies the defaults and leaves unchosen switches unset', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { ...profile, role: ROLE.SUPER_ADMIN } },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    await updateUserSettings({ record_ip_log: true })
    expect(put.mock.calls[0][0]).toBe('/api/user/setting')
    expect(sentBody(put)).toEqual({
      notify_type: 'email',
      quota_warning_threshold: 0,
      notification_email: '',
      webhook_url: '',
      webhook_secret: '',
      bark_url: '',
      gotify_url: '',
      gotify_token: '',
      gotify_priority: 5,
      accept_unset_model_ratio_model: false,
      record_ip_log: true,
      upstream_model_update_notify_enabled: false,
    })
  })

  it('alternating notification and IP saves retains the latest values from each page', async () => {
    let saved = { ...settings }
    vi.spyOn(api, 'get').mockImplementation(async () => ({
      data: {
        success: true,
        data: { ...profile, setting: JSON.stringify(saved) },
      },
    }))
    vi.spyOn(api, 'put').mockImplementation(async (_url, body) => {
      saved = body as typeof settings
      return { data: { success: true } }
    })
    await updateUserSettings({ record_ip_log: false })
    await updateUserSettings({ quota_warning_threshold: 2500 })
    await updateUserSettings({ record_ip_log: true })
    expect(saved).toEqual({
      ...settings,
      quota_warning_threshold: 2500,
      record_ip_log: true,
    })
  })

  it('a rejected profile read prevents the settings write', async () => {
    vi.spyOn(api, 'get').mockRejectedValue(new Error('offline'))
    const put = vi.spyOn(api, 'put')
    await expect(updateUserSettings({ record_ip_log: false })).rejects.toThrow(
      'offline'
    )
    expect(put).not.toHaveBeenCalled()
  })

  it('an unsuccessful profile response prevents the settings write', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: false, message: 'Unavailable' },
    })
    const put = vi.spyOn(api, 'put')
    expect(await updateUserSettings({ record_ip_log: false })).toEqual({
      success: false,
      message: 'Unavailable',
    })
    expect(put).not.toHaveBeenCalled()
  })

  it('an unsuccessful settings write is returned to the caller', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: profile },
    })
    vi.spyOn(api, 'put').mockResolvedValue({
      data: { success: false, message: 'Save failed' },
    })
    expect(await updateUserSettings({ record_ip_log: true })).toEqual({
      success: false,
      message: 'Save failed',
    })
  })

  it('a profile read that belongs to another user prevents the settings write', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: { ...profile, id: 2, setting: JSON.stringify(settings) },
      },
    })
    const put = vi.spyOn(api, 'put')
    await expect(
      updateUserSettings({ record_ip_log: false })
    ).rejects.toMatchObject({ code: AUTH_RESPONSE_USER_MISMATCH })
    expect(put).not.toHaveBeenCalled()
  })

  it('a settings save from a form loaded for another account is refused', async () => {
    const get = vi.spyOn(api, 'get')
    const put = vi.spyOn(api, 'put')
    await expect(
      updateUserSettings({ record_ip_log: false }, { expectedUserId: 2 })
    ).rejects.toMatchObject({ code: PROFILE_OWNER_MISMATCH })
    expect(get).not.toHaveBeenCalled()
    expect(put).not.toHaveBeenCalled()
  })

  it('saving a stale notification form keeps the current IP setting and the notification edits', async () => {
    const onUpdate = vi.fn()
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: {
          ...profile,
          setting: JSON.stringify({ ...settings, record_ip_log: false }),
        },
      },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    render(
      <NotificationTab
        profile={{ ...profile, setting: JSON.stringify(settings) }}
        onUpdate={onUpdate}
        quotaRemindEnabled
        quotaRemindThreshold={1000}
      />
    )
    expect(
      screen.queryByRole('switch', { name: 'Show IP addresses in my logs' })
    ).not.toBeInTheDocument()
    fireEvent.change(
      screen.getByRole('spinbutton', { name: 'Reminder threshold (USD)' }),
      { target: { value: '0.0054' } }
    )
    fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalled())
    expect(put).toHaveBeenCalledWith('/api/user/setting', {
      ...settings,
      quota_warning_threshold: 2700,
      record_ip_log: false,
    })
  })

  it('a failed profile load shows a retry instead of a default notification form whose save would overwrite the stored settings', () => {
    const put = vi.spyOn(api, 'put')
    const onProfileUpdate = vi.fn()
    render(
      <ProfileSettingsCard
        profile={null}
        loading={false}
        onProfileUpdate={onProfileUpdate}
        quotaRemindEnabled
        quotaRemindThreshold={1000}
      />
    )
    expect(screen.getByText('Failed to load settings')).toBeInTheDocument()
    expect(screen.queryByText('Notification Method')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: 'Save Settings' })
    ).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(onProfileUpdate).toHaveBeenCalledTimes(1)
    expect(put).not.toHaveBeenCalled()
  })
})

describe('notifications a user receives', () => {
  function renderNotificationTab(
    role: number,
    setting: Record<string, unknown>,
    quotaRemindEnabled = true
  ) {
    const onUpdate = vi.fn()
    render(
      <NotificationTab
        profile={{ ...profile, role, setting: JSON.stringify(setting) }}
        onUpdate={onUpdate}
        quotaRemindEnabled={quotaRemindEnabled}
        quotaRemindThreshold={1000}
      />
    )
    return onUpdate
  }

  function mockSave(role: number, setting: Record<string, unknown>) {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: { ...profile, role, setting: JSON.stringify(setting) },
      },
    })
    return vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  }

  async function save(onUpdate: () => void) {
    fireEvent.click(screen.getByRole('button', { name: 'Save Settings' }))
    await waitFor(() => expect(onUpdate).toHaveBeenCalled())
  }

  it.each([
    { name: 'user', role: ROLE.USER, channel: undefined },
    { name: 'admin', role: ROLE.ADMIN, channel: false },
    { name: 'root', role: ROLE.SUPER_ADMIN, channel: true },
  ])(
    'a $name who never chose sees the reminder on and the channel switch as $channel',
    (row) => {
      renderNotificationTab(row.role, { notify_type: 'email' })
      expect(
        screen.getByRole('switch', { name: 'Low balance reminder' })
      ).toBeChecked()
      const channel = screen.queryByRole('switch', {
        name: 'Channel notifications',
      })
      const upstream = screen.queryByRole('switch', {
        name: 'Upstream Model Updates',
      })
      if (row.channel === undefined) {
        expect(channel).not.toBeInTheDocument()
        expect(upstream).not.toBeInTheDocument()
        return
      }
      expect(channel?.getAttribute('aria-checked')).toBe(String(row.channel))
      expect(upstream).not.toBeChecked()
    }
  )

  it('a user on a site with reminders off sees one line instead of notification settings', () => {
    renderNotificationTab(ROLE.USER, { notify_type: 'email' }, false)
    expect(
      screen.getByText('No notifications are available to you right now')
    ).toBeInTheDocument()
    expect(screen.queryByText('Notification Method')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('switch', { name: 'Low balance reminder' })
    ).not.toBeInTheDocument()
  })

  it('an admin on a site with reminders off keeps only the administrator notifications', () => {
    renderNotificationTab(ROLE.ADMIN, { notify_type: 'email' }, false)
    expect(
      screen.queryByRole('switch', { name: 'Low balance reminder' })
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('switch', { name: 'Channel notifications' })
    ).toBeInTheDocument()
    expect(screen.getByText('Notification Method')).toBeInTheDocument()
  })

  it('an empty threshold shows the site default and saves as the site default', async () => {
    const put = mockSave(ROLE.USER, { notify_type: 'email' })
    const onUpdate = renderNotificationTab(ROLE.USER, { notify_type: 'email' })
    const threshold = screen.getByRole('spinbutton', {
      name: 'Reminder threshold (USD)',
    })
    expect(threshold).toHaveValue(null)
    expect(threshold).toHaveAttribute('placeholder', '0.002')
    expect(
      screen.getByText('Leave empty to use the site default ($0.002)')
    ).toBeInTheDocument()
    await save(onUpdate)
    expect(sentBody(put)).toMatchObject({ quota_warning_threshold: 0 })
  })

  it('an untouched threshold is saved as stored, in quota units', async () => {
    const setting = { notify_type: 'email', quota_warning_threshold: 1234 }
    const put = mockSave(ROLE.USER, setting)
    const onUpdate = renderNotificationTab(ROLE.USER, setting)
    expect(
      screen.getByRole('spinbutton', { name: 'Reminder threshold (USD)' })
    ).toHaveValue(0.002468)
    await save(onUpdate)
    expect(sentBody(put)).toMatchObject({ quota_warning_threshold: 1234 })
  })

  it('turning the reminder off hides its threshold and saves the switch', async () => {
    const put = mockSave(ROLE.USER, { notify_type: 'email' })
    const onUpdate = renderNotificationTab(ROLE.USER, { notify_type: 'email' })
    fireEvent.click(
      screen.getByRole('switch', { name: 'Low balance reminder' })
    )
    expect(
      screen.queryByRole('spinbutton', { name: 'Reminder threshold (USD)' })
    ).not.toBeInTheDocument()
    await save(onUpdate)
    expect(sentBody(put)).toMatchObject({ quota_warning_enabled: false })
  })

  it('switches root never touched stay unset when it saves', async () => {
    const put = mockSave(ROLE.SUPER_ADMIN, { notify_type: 'email' })
    const onUpdate = renderNotificationTab(ROLE.SUPER_ADMIN, {
      notify_type: 'email',
    })
    await save(onUpdate)
    expect(sentBody(put)).not.toHaveProperty('channel_notify_enabled')
    expect(sentBody(put)).not.toHaveProperty('quota_warning_enabled')
  })

  it('an admin turning channel notifications on saves the switch', async () => {
    const put = mockSave(ROLE.ADMIN, { notify_type: 'email' })
    const onUpdate = renderNotificationTab(ROLE.ADMIN, { notify_type: 'email' })
    fireEvent.click(
      screen.getByRole('switch', { name: 'Channel notifications' })
    )
    await save(onUpdate)
    expect(sentBody(put)).toMatchObject({ channel_notify_enabled: true })
  })
})

describe('sidebar module settings', () => {
  function renderSidebarModulesCard() {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    queryClient.setQueryData(STATUS_QUERY_KEY, { SidebarModulesAdmin: '' })
    render(
      <QueryClientProvider client={queryClient}>
        <SidebarModulesCard />
      </QueryClientProvider>
    )
  }

  function mockProfileRead(id: number, sidebarModules: unknown) {
    return vi.spyOn(api, 'get').mockResolvedValue({
      data: {
        success: true,
        data: {
          ...profile,
          id,
          sidebar_modules: JSON.stringify(sidebarModules),
        },
      },
    })
  }

  it("the sidebar card neither shows nor saves another account's modules", async () => {
    mockProfileRead(2, { console: { enabled: false } })
    const put = vi.spyOn(api, 'put')
    const toastError = vi.spyOn(toast, 'error')
    const mismatch = vi.fn()
    const unsubscribe = subscribeResponseUserMismatch(mismatch)
    try {
      renderSidebarModulesCard()
      await waitFor(() => expect(mismatch).toHaveBeenCalledTimes(1))

      // The refused profile counts as not loaded: the root has already said
      // why, and the card has nothing to show or save.
      expect(
        await screen.findByRole('button', { name: 'Retry' })
      ).toBeInTheDocument()
      expect(screen.queryByRole('switch')).not.toBeInTheDocument()
      expect(
        screen.queryByRole('button', { name: 'Save Changes' })
      ).not.toBeInTheDocument()
      expect(put).not.toHaveBeenCalled()
      expect(toastError).not.toHaveBeenCalledWith(
        PROFILE_OWNER_MISMATCH_MESSAGE
      )
    } finally {
      unsubscribe()
    }
  })

  it('saving modules loaded for a user who is no longer signed in refuses with the ownership message', async () => {
    mockProfileRead(profile.id, { console: { enabled: false } })
    const put = vi.spyOn(api, 'put')
    const toastError = vi.spyOn(toast, 'error')
    renderSidebarModulesCard()
    const save = await screen.findByRole('button', { name: 'Save Changes' })

    useAuthStore.getState().auth.setBundle(bundleFor(2))
    fireEvent.click(save)

    await waitFor(() =>
      expect(toastError).toHaveBeenCalledWith(PROFILE_OWNER_MISMATCH_MESSAGE)
    )
    expect(put).not.toHaveBeenCalled()
  })

  it.each([
    [
      'a failed request',
      () => Promise.reject(new Error('Request failed with status code 502')),
    ],
    [
      'an unsuccessful answer',
      () => Promise.resolve({ data: { success: false, message: 'busy' } }),
    ],
  ])(
    "after %s the sidebar card offers a retry instead of saving, and never claims the data is another account's",
    async (_, firstAnswer) => {
      const get = vi
        .spyOn(api, 'get')
        .mockImplementationOnce(firstAnswer)
        .mockResolvedValue({
          data: {
            success: true,
            data: {
              ...profile,
              sidebar_modules: JSON.stringify({ console: { enabled: false } }),
            },
          },
        })
      const put = vi.spyOn(api, 'put')
      const toastError = vi.spyOn(toast, 'error')
      renderSidebarModulesCard()

      const retry = await screen.findByRole('button', { name: 'Retry' })
      expect(screen.queryByRole('switch')).not.toBeInTheDocument()
      expect(
        screen.queryByRole('button', { name: 'Save Changes' })
      ).not.toBeInTheDocument()

      fireEvent.click(retry)

      await waitFor(() =>
        expect(
          screen
            .getAllByRole('switch')
            .some((control) => control.getAttribute('aria-checked') === 'false')
        ).toBe(true)
      )
      expect(get).toHaveBeenCalledTimes(2)
      expect(put).not.toHaveBeenCalled()
      expect(toastError).not.toHaveBeenCalledWith(
        PROFILE_OWNER_MISMATCH_MESSAGE
      )
    }
  )

  it('saving sidebar modules after the account changed does not write the old user back', async () => {
    const get = mockProfileRead(profile.id, { console: { enabled: false } })
    const nextUser = bundleFor(2).user
    const put = vi.spyOn(api, 'put').mockImplementation(async () => {
      useAuthStore.getState().auth.setBundle(bundleFor(2))
      return { data: { success: true } }
    })
    const toastSuccess = vi.spyOn(toast, 'success')
    renderSidebarModulesCard()
    await waitFor(() => expect(get).toHaveBeenCalledTimes(1))
    await waitFor(() =>
      expect(
        screen
          .getAllByRole('switch')
          .some((control) => control.getAttribute('aria-checked') === 'false')
      ).toBe(true)
    )

    fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }))

    await waitFor(() => expect(toastSuccess).toHaveBeenCalled())
    expect(put).toHaveBeenCalledTimes(1)
    expect(useAuthStore.getState().auth.user).toEqual(nextUser)
  })
})
