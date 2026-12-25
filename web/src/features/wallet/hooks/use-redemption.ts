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
import { isAxiosError, isCancel } from 'axios'
import i18next from 'i18next'
import { useState, useCallback } from 'react'
import { toast } from 'sonner'

import { formatQuota } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import { redeemTopupCode } from '../api'

// ============================================================================
// Redemption Hook
// ============================================================================

/** Time for a phone to come back from a dropped connection. */
const RESEND_DELAY_MS = 2000

/** The request may have reached the server although no answer came back. */
function isAnswerLost(error: unknown): boolean {
  return (
    isAxiosError(error) &&
    !isCancel(error) &&
    (error.response?.status ?? 500) >= 500
  )
}

/**
 * Sends the code, and once more when no answer came. The server credits a code
 * once: the second request waits for the first and gets its outcome.
 */
async function sendCode(key: string) {
  try {
    return await redeemTopupCode({ key })
  } catch (error) {
    if (!isAnswerLost(error)) throw error
    await new Promise((resolve) => setTimeout(resolve, RESEND_DELAY_MS))
    return redeemTopupCode({ key })
  }
}

export function useRedemption() {
  const [redeeming, setRedeeming] = useState(false)

  const redeemCode = useCallback(async (code: string): Promise<boolean> => {
    if (!code || code.trim() === '') {
      toast.error(i18next.t('Please enter a redemption code'))
      return false
    }

    try {
      setRedeeming(true)
      const response = await sendCode(code.trim())

      if (response.success && response.already_redeemed) {
        toast.success(
          i18next.t(
            'You have already redeemed this code: {{quota}} is in your balance',
            { quota: formatQuota(response.already_redeemed) }
          )
        )
        return true
      }
      if (response.success && response.data) {
        toast.success(
          i18next.t('Redemption successful! Added: {{quota}}', {
            quota: formatQuota(response.data),
          })
        )
        return true
      }

      handleServerError(response, i18next.t('Redemption failed'))
      return false
    } catch (error) {
      handleServerError(error, i18next.t('Redemption failed'))
      return false
    } finally {
      setRedeeming(false)
    }
  }, [])

  return {
    redeeming,
    redeemCode,
  }
}
