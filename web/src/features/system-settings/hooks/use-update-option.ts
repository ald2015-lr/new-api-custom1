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
import {
  useMutation,
  useQueryClient,
  type QueryClient,
} from '@tanstack/react-query'
import i18next from 'i18next'
import { toast } from 'sonner'

import {
  handleServerError,
  markServerErrorHandled,
} from '@/lib/handle-server-error'
import {
  getServerErrorSources,
  isAnswerMissing,
  requireServerSuccess,
} from '@/lib/server-error-message'

import {
  publishAnnouncementPopup,
  publishNoticePopup,
  updateEmptyRefundOptions,
  updateInviteAbuseOptions,
  updateInviteCommissionOptions,
  updateModelSquareOptions,
  updatePasskeyDomains,
  updateSystemOption,
  uploadNoticeImage,
} from '../api'
import type {
  MailTest,
  UpdateOptionRequest,
  UpdateOptionResponse,
  UpdatePasskeyDomainsRequest,
} from '../types'

// Configuration keys that require status refresh
const STATUS_RELATED_KEYS = new Set([
  'HeaderNavModules',
  'SidebarModulesAdmin',
  'Notice',
  'console_setting.notice_popup_enabled',
  'console_setting.banner_enabled',
  'console_setting.banner_content',
  'LogConsumeEnabled',
  'log_setting.user_export_enabled',
  'log_setting.max_range_days',
  'QuotaPerUnit',
  'USDExchangeRate',
  'DisplayInCurrencyEnabled',
  'DisplayTokenStatEnabled',
  'general_setting.quota_display_type',
  'general_setting.custom_currency_symbol',
  'general_setting.custom_currency_exchange_rate',
  'oidc.display_name',
  'ServerAddress',
  'passkey.enabled',
  'passkey.rp_id',
  'passkey.legacy_rp_ids',
  'passkey.origins',
  'QuotaRemindEnabled',
  'QuotaRemindThreshold',
  'RegisterCaptchaEnabled',
  'PasswordResetCaptchaEnabled',
  'LoginCaptchaEnabled',
  'PasswordResetEmailLimitEnabled',
  'PasswordResetEmailCooldownSeconds',
  'PasswordResetLinkValidMinutes',
  'EmailQQNumericOnlyEnabled',
  'fingerprint_setting.public_status_enabled',
  // Refunds work only while they are on and have a start time.
  'empty_refund_setting.enabled',
  'empty_refund_setting.start_time',
])

/** Reads /api/status again when one of the saved options shows there. */
function refreshStatusAfterSave(queryClient: QueryClient, savedKeys: string[]) {
  if (!savedKeys.some((key) => STATUS_RELATED_KEYS.has(key))) return
  queryClient.invalidateQueries({ queryKey: ['status'] })
  try {
    window.localStorage.removeItem('status')
  } catch {
    /* Storage may be disabled. */
  }
}

export type SaveRequest = UpdateOptionRequest | UpdateOptionRequest[]

/** Shows a failed save on the page and returns true, or leaves it to a toast. */
export type PresentSaveError = (error: Error, request: SaveRequest) => boolean

/** The test email whose code the refused save is waiting for. */
function requiredMailTest(error: unknown): MailTest | undefined {
  return getServerErrorSources(error).find(
    (source) => source.code === 'MAIL_TEST_CODE_REQUIRED'
  )?.data as MailTest | undefined
}

/**
 * Saves one option, or the options one save of a form changed: with one
 * request, all of them or none. A failure is reported as a toast, unless
 * `presentError` shows it on the page. `confirmMailTest` asks for the code of a
 * test email and saves again with it (see useMailTestedUpdate).
 */
export function useUpdateOption(
  presentError?: PresentSaveError,
  confirmMailTest?: (
    request: SaveRequest,
    test: MailTest
  ) => Promise<UpdateOptionResponse>
) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (request: SaveRequest) => {
      try {
        return requireServerSuccess(await updateSystemOption(request))
      } catch (error) {
        const test = requiredMailTest(error)
        if (!test || !confirmMailTest) throw error
        return confirmMailTest(request, test)
      }
    },
    onSuccess: (data, variables) => {
      if (data.success) {
        // Always refresh system-options
        queryClient.invalidateQueries({ queryKey: ['system-options'] })

        // If updating frontend-display-related config, also refresh status
        refreshStatusAfterSave(
          queryClient,
          (Array.isArray(variables) ? variables : [variables]).map(
            (option) => option.key
          )
        )

        toast.success(i18next.t('Setting updated successfully'))
      } else {
        handleServerError(data, i18next.t('Failed to update setting'))
      }
    },
    onError: (error, request) => {
      if (presentError?.(error, request)) markServerErrorHandled(error)
      else reportSaveError(error)
    },
  })
}

/** A request without an answer may have been carried out all the same. */
function reportSaveError(error: Error) {
  handleServerError(
    error,
    i18next.t('Failed to update setting'),
    isAnswerMissing(error)
      ? {
          title: i18next.t(
            'The server did not answer. It is not known whether the settings were saved; you can safely save them again.'
          ),
        }
      : undefined
  )
}

type OptionValues = Record<string, UpdateOptionRequest['value']>

/** Saves a group of options with one request, all of them or none. */
function useUpdateOptionGroup(
  save: (options: OptionValues) => Promise<UpdateOptionResponse>
) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (options: OptionValues) =>
      requireServerSuccess(await save(options)),
    onSuccess: (_response, options) => {
      queryClient.invalidateQueries({ queryKey: ['system-options'] })
      refreshStatusAfterSave(queryClient, Object.keys(options))
      toast.success(i18next.t('Setting updated successfully'))
    },
    onError: reportSaveError,
  })
}

/** Saves the invite abuse rule's changed options together, all or none. */
export function useUpdateInviteAbuseOptions() {
  return useUpdateOptionGroup(updateInviteAbuseOptions)
}

/** Saves the invite commission's changed options together, all or none. */
export function useUpdateInviteCommissionOptions() {
  return useUpdateOptionGroup(updateInviteCommissionOptions)
}

/** Saves the empty response refund's changed options together, all or none. */
export function useUpdateEmptyRefundOptions() {
  return useUpdateOptionGroup(updateEmptyRefundOptions)
}

/** Saves the Model Square display options together, all or none. */
export function useUpdateModelSquareOptions() {
  return useUpdateOptionGroup(updateModelSquareOptions)
}

export function useUpdatePasskeyDomains() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (request: UpdatePasskeyDomainsRequest) => {
      const result = await updatePasskeyDomains(request)
      if (
        result.code === 'PASSKEY_RP_ID_REMOVAL_CONFIRMATION_REQUIRED' &&
        result.data
      ) {
        return result
      }
      return requireServerSuccess(result)
    },
    onSuccess: (result, request) => {
      if (request.preview || !result.success) return
      queryClient.invalidateQueries({ queryKey: ['system-options'] })
      queryClient.invalidateQueries({ queryKey: ['status'] })
      try {
        window.localStorage.removeItem('status')
      } catch {
        /* Storage may be disabled. */
      }
      toast.success(i18next.t('Setting updated successfully'))
    },
    onError: (error: Error) =>
      handleServerError(error, i18next.t('Failed to update setting')),
  })
}

/**
 * Publish the System Notice as a popup. The caller shows the success toast
 * and closes its confirmation; a failure is reported here.
 */
export function usePublishNoticePopup() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (notice: string) =>
      requireServerSuccess(await publishNoticePopup(notice)),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['system-options'] })
      queryClient.invalidateQueries({ queryKey: ['status'] })
      queryClient.invalidateQueries({ queryKey: ['notice'] })
      try {
        window.localStorage.removeItem('status')
      } catch {
        /* Storage may be disabled. */
      }
    },
    onError: (error: Error) =>
      handleServerError(error, i18next.t('Failed to publish popup')),
  })
}

/**
 * Publish a saved announcement as the popup, by its effective id and with the
 * content the page shows. The caller shows the success toast and closes its
 * confirmation; a failure is reported here.
 */
export function usePublishAnnouncementPopup() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (announcement: { id: number; content: string }) =>
      requireServerSuccess(
        await publishAnnouncementPopup(announcement.id, announcement.content)
      ),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['system-options'] })
      queryClient.invalidateQueries({ queryKey: ['status'] })
      try {
        window.localStorage.removeItem('status')
      } catch {
        /* Storage may be disabled. */
      }
    },
    onError: (error: Error) =>
      handleServerError(error, i18next.t('Failed to publish popup')),
  })
}

/** Upload one notice image; the caller reports failures. */
export function useUploadNoticeImage() {
  return useMutation({
    mutationFn: async (blob: Blob) =>
      requireServerSuccess(await uploadNoticeImage(blob)).data,
    meta: { errorToast: false },
  })
}
