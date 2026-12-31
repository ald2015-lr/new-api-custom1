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
import { useMutation } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { handleServerError } from '@/lib/handle-server-error'
import { createServerError } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { createChannel, updateChannel } from '../api'
import { ERROR_MESSAGES, SUCCESS_MESSAGES } from '../constants'
import {
  transformFormDataToCreatePayload,
  transformFormDataToUpdatePayload,
  type ChannelFormValues,
} from '../lib'
import { newSaveId } from '../lib/confirm-save'
import type { Channel } from '../types'

type UseChannelMutateFormParams = {
  open: boolean
  currentRow?: Channel | null
  isEditing: boolean
  isMultiKeyChannel: boolean
  /** The form as it was loaded from the channel being edited. */
  loadedValues?: () => ChannelFormValues | undefined
  onSuccess: () => void
}

/**
 * Fields that the list, tag edits, reordering and upstream model updates change
 * as well, on this page or another. An edit sends them only when the form
 * changed them: it must not put back what they were when the form was opened.
 */
const SHARED_UPDATE_FIELDS = [
  'name',
  'priority',
  'weight',
  'tag',
  'models',
  'group',
  'model_mapping',
  'param_override',
  'header_override',
  'status_code_mapping',
  'test_model',
  'auto_ban',
  'remark',
  'settings',
] satisfies (keyof Channel)[]

const SENSITIVE_UPDATE_FIELDS = [
  'type',
  'key',
  'base_url',
  'openai_organization',
  'param_override',
  'header_override',
  'setting',
  'settings',
  'other',
] satisfies (keyof Channel)[]

export function useChannelMutateForm(props: UseChannelMutateFormParams) {
  const { t } = useTranslation()
  const currentUser = useAuthStore((s) => s.auth.user)
  const canEditSensitive = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )

  // One new channel keeps its name until it is added, so pressing the button
  // again after a lost answer never adds it twice.
  const createName = useRef('')
  useEffect(() => {
    if (!props.open) createName.current = ''
  }, [props.open])

  return useMutation({
    mutationFn: async (
      data: ChannelFormValues
    ): Promise<{ messageKey: string; channelId?: number }> => {
      if (props.isEditing && props.currentRow) {
        const payload = transformFormDataToUpdatePayload(
          data,
          props.currentRow.id
        )
        if (!data.key?.trim()) {
          delete payload.key
        }
        const loadedValues = props.loadedValues?.()
        if (loadedValues) {
          const loaded = transformFormDataToUpdatePayload(
            loadedValues,
            props.currentRow.id
          )
          for (const field of SHARED_UPDATE_FIELDS) {
            if (payload[field] === loaded[field]) delete payload[field]
          }
        }
        if (!canEditSensitive) {
          for (const field of SENSITIVE_UPDATE_FIELDS) {
            delete payload[field]
          }
        }
        const payloadWithKeyMode =
          canEditSensitive &&
          props.isMultiKeyChannel &&
          data.key?.trim() &&
          data.key_mode
            ? {
                ...payload,
                key_mode: data.key_mode,
              }
            : payload

        const response = await updateChannel(props.currentRow.id, {
          ...payloadWithKeyMode,
          ...(canEditSensitive && props.isMultiKeyChannel
            ? { multi_key_mode: data.multi_key_type }
            : {}),
        })
        if (!response.success) {
          throw createServerError(response, t(ERROR_MESSAGES.UPDATE_FAILED))
        }
        return { messageKey: SUCCESS_MESSAGES.UPDATED }
      }

      const payload = transformFormDataToCreatePayload(data)
      createName.current ||= newSaveId()
      const response = await createChannel(payload, createName)
      if (!response.success) {
        throw createServerError(response, t(ERROR_MESSAGES.CREATE_FAILED))
      }
      createName.current = ''
      if (response.data?.already_added) {
        return {
          messageKey: SUCCESS_MESSAGES.ALREADY_ADDED,
          channelId: response.data.ids?.[0],
        }
      }
      // A login plugin opens its login dialog on the new channel.
      return {
        messageKey: SUCCESS_MESSAGES.CREATED,
        channelId: response.data?.ids?.[0],
      }
    },
    onSuccess: (result) => {
      toast.success(t(result.messageKey))
      props.onSuccess()
    },
    onError: (error: unknown) => {
      handleServerError(error, t(ERROR_MESSAGES.CREATE_FAILED))
    },
  })
}
