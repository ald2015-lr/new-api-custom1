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
import { useState } from 'react'

import { LazyDialog } from '@/components/lazy-dialog'
import { lazyWithRetry } from '@/lib/lazy-with-retry'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

// Only root ever opens it, so its code stays out of everybody's pages.
const UserIpsDialog = lazyWithRetry(() =>
  import('./dialogs/user-ips-dialog').then((module) => ({
    default: module.UserIpsDialog,
  }))
)

type UserIpsTarget = { id: number; username: string }

interface LazyUserIpsDialogProps {
  /** The user whose addresses are shown; null while the dialog is closed */
  user: UserIpsTarget | null
  onClose: () => void
}

/** The addresses of a user's API calls. Renders nothing for anyone but root. */
export function LazyUserIpsDialog(props: LazyUserIpsDialogProps) {
  const isRoot = useAuthStore(
    (state) => state.auth.user?.role === ROLE.SUPER_ADMIN
  )
  // The user stays set while the dialog closes.
  const [shown, setShown] = useState(props.user)
  if (props.user && props.user.id !== shown?.id) setShown(props.user)
  if (!isRoot || !shown) return null

  return (
    <LazyDialog open={props.user !== null} onLoadError={props.onClose}>
      <UserIpsDialog
        open={props.user !== null}
        onOpenChange={(open) => {
          if (!open) props.onClose()
        }}
        user={shown}
      />
    </LazyDialog>
  )
}
