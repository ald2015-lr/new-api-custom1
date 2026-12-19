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
import { useNavigate } from '@tanstack/react-router'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  isAccountChangePending,
  subscribeAccountChange,
} from '@/lib/auth-session'

/**
 * Shown when another tab signed this browser in to a different account. The
 * tab is already signed out and asked to reload; the reload can be cancelled
 * (a page with unsaved changes asks first), so this says what happened and
 * offers the reload again, or the sign-in page. The tab never carries on as
 * the other account without a reload.
 */
export function AccountChangeDialog() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const [open, setOpen] = useState(isAccountChangePending)

  useEffect(() => subscribeAccountChange(() => setOpen(true)), [])

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={(next) => {
        if (next) return
        setOpen(false)
        void navigate({ to: '/sign-in', replace: true })
      }}
      title={t('Signed-in account changed')}
      desc={t(
        'Another tab signed this browser in to a different account, so this tab was signed out. Reload the page to continue with that account.'
      )}
      cancelBtnText={t('Go to sign in')}
      confirmText={t('Reload page')}
      handleConfirm={() => window.location.reload()}
    />
  )
}
