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
import type { Row } from '@tanstack/react-table'
import {
  Pencil,
  Trash2,
  Power,
  PowerOff,
  ArrowUp,
  ArrowDown,
  KeyRound,
  ShieldAlert,
  Link2,
  CreditCard,
  ShieldCheck,
  Globe,
  UserCog,
  LockOpen,
  ScrollText,
  Users,
} from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { DataTableRowActionMenu } from '@/components/data-table/core/row-action-menu'
import { Button } from '@/components/ui/button'
import {
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
} from '@/components/ui/dropdown-menu'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import type { AdminUserManageAction } from '@/features/auth/secure-verification'
import { useRequestDetailUser } from '@/features/request-details/hooks/use-request-detail-user'
import { UserSubscriptionsDialog } from '@/features/subscriptions/components/dialogs/user-subscriptions-dialog'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { handleServerError } from '@/lib/handle-server-error'
import { ROLE } from '@/lib/roles'
import { AuthOperationError } from '@/lib/secure-verification'
import { useAuthStore } from '@/stores/auth-store'

import { manageUser, resetUserPasskey, resetUserTwoFA } from '../api'
import {
  USER_STATUS,
  USER_ROLE,
  ERROR_MESSAGES,
  isUserDeleted,
} from '../constants'
import { getUserActionMessage } from '../lib'
import type { User } from '../types'
import { UserBindingDialog } from './dialogs/user-binding-dialog'
import { useUsers } from './users-provider'

const MANAGE_ACTION_TITLES: Record<AdminUserManageAction, string> = {
  disable: 'Verify to disable user',
  enable: 'Verify to enable user',
  promote: 'Verify to promote user',
  demote: 'Verify to demote user',
  set_deputy: 'Verify to set deputy admin',
  set_admin: 'Verify to set full admin',
  unlock_login: 'Verify to unlock login',
}

/** Role changes, with what the confirmation says about them. */
const ROLE_ACTIONS = {
  promote: {
    label: 'Promote',
    effect:
      'The account becomes a full administrator and can manage users, channels and settings.',
  },
  demote: {
    label: 'Demote',
    effect:
      'The account becomes a common user and loses access to administration.',
  },
  set_deputy: {
    label: 'Set as deputy admin',
    effect:
      'The account becomes a deputy admin: an administrator who cannot see recharge information.',
  },
  set_admin: {
    label: 'Set as full admin',
    effect:
      'The account becomes a full administrator, who can also see recharge information.',
  },
} as const
type RoleAction = keyof typeof ROLE_ACTIONS

interface DataTableRowActionsProps {
  row: Row<User>
}

export function DataTableRowActions({ row }: DataTableRowActionsProps) {
  const { t } = useTranslation()
  const user = row.original
  const currentUser = useAuthStore((s) => s.auth.user)
  const {
    setOpen,
    setCurrentRow,
    setBatchRequest,
    triggerRefresh,
    requestVerification,
    verificationActive,
  } = useUsers()
  const [resetPasskeyOpen, setResetPasskeyOpen] = useState(false)
  const [resetTwoFAOpen, setResetTwoFAOpen] = useState(false)
  const [roleAction, setRoleAction] = useState<RoleAction | null>(null)
  // The confirmation dialogs below stay open and locked while they run: a
  // recent verification may not open the verification dialog over them.
  const [confirming, setConfirming] = useState(false)
  const [bindingDialogOpen, setBindingDialogOpen] = useState(false)
  const [subscriptionsDialogOpen, setSubscriptionsDialogOpen] = useState(false)

  const handleEdit = () => {
    setCurrentRow(user)
    setOpen('update')
  }

  const handleDelete = () => {
    setCurrentRow(user)
    setOpen('delete')
  }

  const handleShowIps = () => {
    setCurrentRow(user)
    setOpen('ips')
  }

  const handleShowRequestDetails = () => {
    setCurrentRow(user)
    setOpen('request-details')
  }

  const handleManage = async (action: AdminUserManageAction) => {
    try {
      const proof = await requestVerification({
        scope: 'admin.user.manage',
        context: { user_id: user.id, action },
        title: t(MANAGE_ACTION_TITLES[action]),
        description: t(
          'Confirm your identity before changing the account {{username}}.',
          { username: user.username }
        ),
      })
      if (!proof) return
      const result = await manageUser(user.id, action, proof.proof_token)
      if (result.success) {
        toast.success(t(getUserActionMessage(action)))
        triggerRefresh()
      } else {
        handleServerError(result, t('Failed to {{action}} user', { action }))
      }
    } catch (error) {
      handleServerError(
        AuthOperationError.from(error),
        t(ERROR_MESSAGES.UNEXPECTED)
      )
    }
  }

  const handleRoleAction = async () => {
    if (!roleAction) return
    setConfirming(true)
    await handleManage(roleAction)
    setConfirming(false)
    setRoleAction(null)
  }

  const handleResetPasskey = async () => {
    setConfirming(true)
    try {
      const proof = await requestVerification({
        scope: 'admin.user.passkey.reset',
        context: { user_id: user.id },
        title: t('Verify to reset Passkey'),
        description: t(
          'Confirm your identity before changing the account {{username}}.',
          { username: user.username }
        ),
      })
      if (!proof) return
      const result = await resetUserPasskey(user.id, proof.proof_token)
      if (result.success) {
        toast.success(t('Passkey reset successfully'))
        triggerRefresh()
      } else {
        handleServerError(result, t('Failed to reset Passkey'))
      }
    } catch (error) {
      handleServerError(
        AuthOperationError.from(error),
        t(ERROR_MESSAGES.UNEXPECTED)
      )
    } finally {
      setConfirming(false)
      setResetPasskeyOpen(false)
    }
  }

  const handleResetTwoFA = async () => {
    setConfirming(true)
    try {
      const proof = await requestVerification({
        scope: 'admin.user.2fa.disable',
        context: { user_id: user.id },
        title: t('Verify to reset 2FA'),
        description: t(
          'Confirm your identity before changing the account {{username}}.',
          { username: user.username }
        ),
      })
      if (!proof) return
      const result = await resetUserTwoFA(user.id, proof.proof_token)
      if (result.success) {
        toast.success(t('Two-factor authentication reset'))
        triggerRefresh()
      } else {
        handleServerError(result, t('Failed to reset 2FA'))
      }
    } catch (error) {
      handleServerError(
        AuthOperationError.from(error),
        t(ERROR_MESSAGES.UNEXPECTED)
      )
    } finally {
      setConfirming(false)
      setResetTwoFAOpen(false)
    }
  }

  const isDisabled = user.status === USER_STATUS.DISABLED
  const linkedBanCount = user.linked_ban_count ?? 0
  const requestLinkedEnable = () =>
    setBatchRequest({ action: 'enable', users: [user] })
  const isAdmin = user.role >= USER_ROLE.ADMIN
  const isRoot = user.role === USER_ROLE.ROOT
  const isDeputy = user.role === USER_ROLE.ADMIN && user.admin_role === 'deputy'
  // Only root promotes users or creates and converts deputy admins (the
  // server enforces it too).
  const viewerIsRoot = currentUser?.role === ROLE.SUPER_ADMIN
  // Root turns them on for anyone; administrators only read what there is.
  const requestDetailUser = useRequestDetailUser(user.id).data
  const canShowRequestDetails = viewerIsRoot || requestDetailUser !== undefined
  // Root unlocks anyone, itself included; an admin only users below it (the
  // server enforces it too).
  const canUnlockLogin = viewerIsRoot || (currentUser?.role ?? 0) > user.role
  // User subscriptions are recharge information (prices, free plan grants).
  const canManageSubscriptions = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.READ
  )
  // Resetting a passkey or 2FA helps the operator sign in as the user and read
  // the user's own recharge records, so it needs billing:read (server-enforced).
  const canResetCredentials = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.READ
  )

  if (isUserDeleted(user)) {
    return null
  }

  return (
    <div className='-ml-1.5 flex items-center gap-1'>
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              variant='ghost'
              size='icon-sm'
              onClick={handleEdit}
              aria-label={t('Edit')}
            />
          }
        >
          <Pencil />
        </TooltipTrigger>
        <TooltipContent>{t('Edit')}</TooltipContent>
      </Tooltip>

      <DataTableRowActionMenu
        ariaLabel={t('Open menu')}
        contentClassName='w-48'
      >
        {isDisabled ? (
          <DropdownMenuItem
            // With accounts disabled together with this one, the dialog asks
            // whether to enable them as well.
            onClick={() =>
              linkedBanCount > 0
                ? requestLinkedEnable()
                : handleManage('enable')
            }
          >
            {t('Enable')}
            <DropdownMenuShortcut>
              <Power size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        ) : (
          <DropdownMenuItem
            onClick={() => handleManage('disable')}
            disabled={isRoot}
          >
            {t('Disable')}
            <DropdownMenuShortcut>
              <PowerOff size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {!isDisabled && linkedBanCount > 0 && (
          <DropdownMenuItem onClick={requestLinkedEnable}>
            {t('Enable linked users')}
            <DropdownMenuShortcut>
              <Users size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {canUnlockLogin && (
          <DropdownMenuItem onClick={() => handleManage('unlock_login')}>
            {t('Unlock login')}
            <DropdownMenuShortcut>
              <LockOpen size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {isAdmin && !isRoot && (
          <DropdownMenuItem onClick={() => setRoleAction('demote')}>
            {t('Demote')}
            <DropdownMenuShortcut>
              <ArrowDown size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {viewerIsRoot && !isAdmin && (
          <DropdownMenuItem onClick={() => setRoleAction('promote')}>
            {t('Promote')}
            <DropdownMenuShortcut>
              <ArrowUp size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {viewerIsRoot && !isRoot && !isDeputy && (
          <DropdownMenuItem onClick={() => setRoleAction('set_deputy')}>
            {t('Set as deputy admin')}
            <DropdownMenuShortcut>
              <UserCog size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {viewerIsRoot && isDeputy && (
          <DropdownMenuItem onClick={() => setRoleAction('set_admin')}>
            {t('Set as full admin')}
            <DropdownMenuShortcut>
              <ShieldCheck size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {viewerIsRoot && (
          <DropdownMenuItem onClick={handleShowIps}>
            {t('API call addresses')}
            <DropdownMenuShortcut>
              <Globe size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {canShowRequestDetails && (
          <DropdownMenuItem onClick={handleShowRequestDetails}>
            {t('Detailed logs')}
            <DropdownMenuShortcut>
              <ScrollText size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        <DropdownMenuItem
          onSelect={(event) => {
            event.preventDefault()
            setBindingDialogOpen(true)
          }}
        >
          {t('Manage Bindings')}
          <DropdownMenuShortcut>
            <Link2 size={16} />
          </DropdownMenuShortcut>
        </DropdownMenuItem>

        {canManageSubscriptions && (
          <DropdownMenuItem
            onSelect={(event) => {
              event.preventDefault()
              setSubscriptionsDialogOpen(true)
            }}
          >
            {t('Manage Subscriptions')}
            <DropdownMenuShortcut>
              <CreditCard size={16} />
            </DropdownMenuShortcut>
          </DropdownMenuItem>
        )}

        {canResetCredentials && (
          <>
            <DropdownMenuSeparator />

            <DropdownMenuItem
              onSelect={(event) => {
                event.preventDefault()
                setResetPasskeyOpen(true)
              }}
              disabled={isRoot}
            >
              {t('Reset Passkey')}
              <DropdownMenuShortcut>
                <KeyRound size={16} />
              </DropdownMenuShortcut>
            </DropdownMenuItem>

            <DropdownMenuItem
              onSelect={(event) => {
                event.preventDefault()
                setResetTwoFAOpen(true)
              }}
              disabled={isRoot}
            >
              {t('Reset 2FA')}
              <DropdownMenuShortcut>
                <ShieldAlert size={16} />
              </DropdownMenuShortcut>
            </DropdownMenuItem>
          </>
        )}

        <DropdownMenuSeparator />

        <DropdownMenuItem
          onClick={handleDelete}
          className='text-destructive focus:text-destructive'
          disabled={isRoot}
        >
          {t('Delete')}
          <DropdownMenuShortcut>
            <Trash2 size={16} />
          </DropdownMenuShortcut>
        </DropdownMenuItem>
      </DataTableRowActionMenu>

      {roleAction && (
        <ConfirmDialog
          open={!verificationActive}
          onOpenChange={(open) => !open && !confirming && setRoleAction(null)}
          title={t('Change the role of {{username}}?', {
            username: user.username,
          })}
          desc={t(ROLE_ACTIONS[roleAction].effect)}
          confirmText={t(ROLE_ACTIONS[roleAction].label)}
          isLoading={confirming}
          handleConfirm={handleRoleAction}
        />
      )}

      {canResetCredentials && (
        <>
          <ConfirmDialog
            open={resetPasskeyOpen && !verificationActive}
            onOpenChange={(open) => !confirming && setResetPasskeyOpen(open)}
            isLoading={confirming}
            title={t('Reset Passkey')}
            desc={t(
              'Reset Passkey for {{username}}? The user will need to register a new Passkey before using passwordless login.',
              { username: user.username }
            )}
            confirmText={t('Reset Passkey')}
            handleConfirm={handleResetPasskey}
          />

          <ConfirmDialog
            open={resetTwoFAOpen && !verificationActive}
            onOpenChange={(open) => !confirming && setResetTwoFAOpen(open)}
            isLoading={confirming}
            title={t('Reset Two-Factor Authentication')}
            desc={t(
              'Reset 2FA for {{username}}? The user must set up 2FA again to continue using it.',
              { username: user.username }
            )}
            confirmText={t('Reset 2FA')}
            handleConfirm={handleResetTwoFA}
          />
        </>
      )}

      <UserBindingDialog
        open={bindingDialogOpen}
        onOpenChange={setBindingDialogOpen}
        userId={user.id}
        onUnbindSuccess={triggerRefresh}
      />

      {canManageSubscriptions && (
        <UserSubscriptionsDialog
          open={subscriptionsDialogOpen}
          onOpenChange={setSubscriptionsDialogOpen}
          user={{ id: user.id, username: user.username }}
          onSuccess={triggerRefresh}
        />
      )}
    </div>
  )
}
