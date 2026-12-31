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

import { useCanViewRequestDetails } from '../hooks/use-request-detail-user'
import type { RequestDetailSource } from '../types'

// Hardly anybody ever opens them, so their code stays out of the pages.
const UserRequestDetailsDialog = lazyWithRetry(() =>
  import('./user-request-details-dialog').then((module) => ({
    default: module.UserRequestDetailsDialog,
  }))
)
const RequestDetailDialog = lazyWithRetry(() =>
  import('./request-detail-dialog').then((module) => ({
    default: module.RequestDetailDialog,
  }))
)

/** The recorded requests of a user. Nothing without the permission. */
export function LazyUserRequestDetailsDialog(props: {
  /** The user whose requests are shown; null while the dialog is closed */
  user: { id: number; username: string } | null
  onClose: () => void
}) {
  const canView = useCanViewRequestDetails()
  // The user stays set while the dialog closes.
  const [shown, setShown] = useState(props.user)
  if (props.user && props.user.id !== shown?.id) setShown(props.user)
  if (!canView || !shown) return null

  return (
    <LazyDialog open={props.user !== null} onLoadError={props.onClose}>
      <UserRequestDetailsDialog
        open={props.user !== null}
        onOpenChange={(open) => {
          if (!open) props.onClose()
        }}
        user={shown}
      />
    </LazyDialog>
  )
}

/** One recorded request. Nothing without the permission. */
export function LazyRequestDetailDialog(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
  source: RequestDetailSource
}) {
  if (!useCanViewRequestDetails()) return null
  return (
    <LazyDialog open={props.open} onLoadError={() => props.onOpenChange(false)}>
      <RequestDetailDialog {...props} />
    </LazyDialog>
  )
}
