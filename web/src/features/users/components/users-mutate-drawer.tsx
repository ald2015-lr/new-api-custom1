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
import { zodResolver } from '@hookform/resolvers/zod'
import { useQuery } from '@tanstack/react-query'
import { Globe, Pencil } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  SideDrawerSection,
  sideDrawerContentClassName,
  sideDrawerFooterClassName,
  sideDrawerFormClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { PasswordInput } from '@/components/password-input'
import { PasswordStrength } from '@/components/password-strength'
import { PermissionMatrix } from '@/components/permission-matrix'
import { Button } from '@/components/ui/button'
import { Combobox } from '@/components/ui/combobox'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Textarea } from '@/components/ui/textarea'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  EMPTY_PERMISSION_CATALOG,
  hasPermission,
  type AdminPermissionMatrix,
} from '@/lib/admin-permissions'
import { getCurrencyDisplay, getCurrencyLabel } from '@/lib/currency'
import { formatQuota, parseQuotaFromDollars } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { accountPasswordSchema } from '@/lib/password-policy'
import { ROLE } from '@/lib/roles'
import { AuthOperationError } from '@/lib/secure-verification'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  createUser,
  updateUser,
  getUser,
  getGroups,
  getPermissionCatalog,
} from '../api'
import {
  BINDING_FIELDS,
  DEPUTY_ROLE_VALUE,
  ERROR_MESSAGES,
  SUCCESS_MESSAGES,
} from '../constants'
import {
  userFormSchema,
  type UserFormValues,
  USER_FORM_DEFAULT_VALUES,
  adminPermissionEditorScope,
  normalizeTargetPermissions,
  transformFormDataToPayload,
  transformUserToFormDefaults,
  sameAccessRestrictions,
  UNREADABLE_ACCESS_RESTRICTIONS,
} from '../lib'
import type { User, UserAccessRestrictions } from '../types'
import { UserEmailDialog } from './dialogs/user-email-dialog'
import { LazyUserIpsDialog } from './lazy-user-ips-dialog'
import { UserAccessRestrictionsSection } from './user-access-restrictions-section'
import { UserQuotaDialog } from './user-quota-dialog'
import { useUsers } from './users-provider'

type UsersMutateDrawerProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  currentRow?: User
}

export function UsersMutateDrawer({
  open,
  onOpenChange,
  currentRow,
}: UsersMutateDrawerProps) {
  const { t } = useTranslation()
  const isUpdate = !!currentRow
  const { triggerRefresh, requestVerification } = useUsers()
  const currentUser = useAuthStore((s) => s.auth.user)
  const [isSubmitting, setIsSubmitting] = useState(false)
  const [quotaDialogOpen, setQuotaDialogOpen] = useState(false)
  const [emailDialogOpen, setEmailDialogOpen] = useState(false)
  const [ipsDialogOpen, setIpsDialogOpen] = useState(false)
  // The address saved from here. The row this drawer was opened with keeps the
  // old one: replacing it would load the user again and drop unsaved edits.
  const [savedEmail, setSavedEmail] = useState<string>()
  // Matrix as loaded from the server; an unchanged matrix is not resubmitted so
  // routine edits of an administrator do not require step-up verification.
  const loadedPermissions = useRef<AdminPermissionMatrix | undefined>(undefined)
  // Restrictions as loaded; unchanged ones are not resubmitted, so saving other
  // fields never writes back a value another administrator changed meanwhile.
  const loadedRestrictions = useRef<UserAccessRestrictions | undefined>(
    undefined
  )

  // Fetch groups
  const { data: groupsData, isSuccess: groupsLoaded } = useQuery({
    queryKey: ['groups'],
    queryFn: async () => requireServerSuccess(await getGroups()),
    staleTime: 5 * 60 * 1000,
  })

  const groups = groupsData?.data || []

  // Permission catalog is owned by the backend; fetched once and reused.
  const { data: permissionCatalog = EMPTY_PERMISSION_CATALOG } = useQuery({
    queryKey: ['admin-permission-catalog'],
    queryFn: async () => requireServerSuccess(await getPermissionCatalog()),
    staleTime: 5 * 60 * 1000,
  })

  const form = useForm<UserFormValues>({
    resolver: zodResolver(userFormSchema),
    defaultValues: USER_FORM_DEFAULT_VALUES,
  })

  useEffect(() => {
    if (!open) setSavedEmail(undefined)
  }, [open])

  // Load existing data when updating
  useEffect(() => {
    if (open && isUpdate && currentRow) {
      // For update, fetch fresh data
      getUser(currentRow.id)
        .then((result) => {
          if (result.success && result.data) {
            loadedPermissions.current = result.data.admin_permissions
            loadedRestrictions.current = result.data.access_restrictions
            form.reset(transformUserToFormDefaults(result.data))
          } else {
            handleServerError(result, t('Failed to load'))
          }
        })
        .catch((error) => handleServerError(error, t('Failed to load')))
    } else if (open && !isUpdate) {
      // For create, reset to defaults
      form.reset(USER_FORM_DEFAULT_VALUES)
    }
  }, [open, isUpdate, currentRow, form, t])

  const { meta: currencyMeta } = getCurrencyDisplay()
  const currencyLabel = getCurrencyLabel()
  const tokensOnly = currencyMeta.kind === 'tokens'

  const currentQuotaRaw = form.watch('quota_dollars') || 0
  const selectedRole = form.watch('role')
  const selectedAdminRole = form.watch('admin_role')
  const viewerIsRoot = currentUser?.role === ROLE.SUPER_ADMIN
  const canEditAdminPermissions = viewerIsRoot
  // Only root creates administrators of either kind (the server refuses a
  // role at or above the operator's own).
  const roleOptions = [
    { value: '1', label: t('Common User') },
    ...(currentUser?.role === ROLE.SUPER_ADMIN
      ? [
          { value: '10', label: t('Admin') },
          { value: DEPUTY_ROLE_VALUE, label: t('Deputy Admin') },
        ]
      : []),
  ]
  const targetRole = selectedRole ?? currentRow?.role ?? 0
  const targetIsAdmin = targetRole >= ROLE.ADMIN
  // A deputy admin: chosen in the create form, or on update the kind the
  // freshly loaded user reports, like its role (the list row may be stale).
  const targetIsDeputy =
    targetRole === ROLE.ADMIN && selectedAdminRole === 'deputy'
  const editorAdminRole = targetIsDeputy ? 'deputy' : undefined
  const permissionEditor = adminPermissionEditorScope(
    permissionCatalog,
    editorAdminRole
  )
  // Quota adjustments are recharges (billing:write).
  const canAdjustQuota = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.WRITE
  )
  // A new password lets the operator sign in as the user and read the user's
  // own recharge records, so resetting one needs billing:read (server-enforced).
  const canResetPassword = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.BILLING,
    ADMIN_PERMISSION_ACTIONS.READ
  )
  // Password reset links go to the address, so changing it takes the same
  // permission. The own address is changed with codes on the security page.
  const isOwnAccount = isUpdate && currentUser?.id === currentRow?.id
  const canChangeEmail =
    canResetPassword &&
    !isOwnAccount &&
    (currentUser?.role === ROLE.SUPER_ADMIN ||
      (currentUser?.role ?? 0) > (currentRow?.role ?? 0))
  const email = savedEmail ?? currentRow?.email ?? ''

  const onSubmit = async (data: UserFormValues) => {
    if (!isUpdate || data.password) {
      if (!accountPasswordSchema.safeParse(data.password ?? '').success) {
        form.setError('password', {
          type: 'manual',
          message: t('Password must contain between 8 and 128 characters.'),
        })
        return
      }
    }

    setIsSubmitting(true)
    try {
      const adminRole = data.admin_role
      const payload = transformFormDataToPayload(
        data,
        currentRow?.id,
        permissionCatalog,
        adminRole
      )
      // Compare with the same normalisation (deputies: no recharge resources),
      // or every save of a deputy would look like a permission change.
      if (
        isUpdate &&
        payload.admin_permissions &&
        JSON.stringify(payload.admin_permissions) ===
          JSON.stringify(
            normalizeTargetPermissions(
              loadedPermissions.current,
              permissionCatalog,
              adminRole
            )
          )
      ) {
        delete payload.admin_permissions
      }
      // Restrictions that block every model are resent even when unchanged:
      // that is how the server shows a stored value it could not read, and
      // saving them writes a valid value back.
      if (
        payload.access_restrictions &&
        loadedRestrictions.current &&
        sameAccessRestrictions(
          payload.access_restrictions,
          loadedRestrictions.current
        ) &&
        !sameAccessRestrictions(
          payload.access_restrictions,
          UNREADABLE_ACCESS_RESTRICTIONS
        )
      ) {
        delete payload.access_restrictions
      }
      // Resetting a password, rewriting admin permissions, or creating an
      // administrator changes who can sign in or what they may do.
      let proofToken: string | undefined
      if (isUpdate && currentRow) {
        if (payload.password || payload.admin_permissions) {
          const proof = await requestVerification({
            scope: 'admin.user.update',
            context: { user_id: currentRow.id },
            title: t('Verify to update user credentials'),
            description: t(
              'Confirm your identity before changing the account {{username}}.',
              { username: currentRow.username }
            ),
          })
          if (!proof) return
          proofToken = proof.proof_token
        }
      } else if ((payload.role ?? 0) >= ROLE.ADMIN) {
        const proof = await requestVerification({
          scope: 'admin.user.create',
          context:
            payload.admin_role === 'deputy'
              ? { role: ROLE.ADMIN, admin_role: 'deputy' }
              : { role: payload.role ?? ROLE.ADMIN },
          title: t('Verify to create administrator'),
          description: t(
            'Confirm your identity before creating an administrator account.'
          ),
        })
        if (!proof) return
        proofToken = proof.proof_token
      }
      const result = isUpdate
        ? await updateUser(
            payload as typeof payload & { id: number },
            proofToken
          )
        : await createUser(payload, proofToken)

      if (result.success) {
        toast.success(
          isUpdate
            ? t(SUCCESS_MESSAGES.USER_UPDATED)
            : t(SUCCESS_MESSAGES.USER_CREATED)
        )
        onOpenChange(false)
        triggerRefresh()
      } else {
        handleServerError(result, t(ERROR_MESSAGES.CREATE_FAILED))
      }
    } catch (error) {
      handleServerError(
        AuthOperationError.from(error),
        t(ERROR_MESSAGES.UNEXPECTED)
      )
    } finally {
      setIsSubmitting(false)
    }
  }

  const refreshUserData = async () => {
    if (!currentRow) return
    try {
      const result = requireServerSuccess(await getUser(currentRow.id))
      if (result.success && result.data) {
        loadedPermissions.current = result.data.admin_permissions
        loadedRestrictions.current = result.data.access_restrictions
        form.reset(transformUserToFormDefaults(result.data))
      }
      triggerRefresh()
    } catch (error) {
      handleServerError(error, t('Failed to load'))
    }
  }

  return (
    <>
      <Sheet
        open={open}
        onOpenChange={(v) => {
          // A save that finishes later would close whatever is open by then.
          if (!v && isSubmitting) return
          onOpenChange(v)
          if (!v) {
            form.reset()
          }
        }}
      >
        <SheetContent
          className={sideDrawerContentClassName('sm:max-w-[600px]')}
        >
          <SheetHeader className={sideDrawerHeaderClassName()}>
            <SheetTitle>
              {isUpdate ? t('Update User') : t('Create User')}
            </SheetTitle>
            <SheetDescription>
              {isUpdate
                ? t('Update the user by providing necessary info.')
                : t('Add a new user by providing necessary info.')}
            </SheetDescription>
          </SheetHeader>
          <Form {...form}>
            <form
              id='user-form'
              onSubmit={form.handleSubmit(onSubmit)}
              className={sideDrawerFormClassName()}
            >
              {/* Basic Information */}
              <SideDrawerSection>
                <h3 className='text-sm font-medium'>
                  {t('Basic Information')}
                </h3>

                <FormField
                  control={form.control}
                  name='username'
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t('Username')}</FormLabel>
                      <FormControl>
                        <Input
                          {...field}
                          placeholder={t('Enter username')}
                          disabled={isUpdate}
                        />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />

                {!isUpdate && (
                  <FormField
                    control={form.control}
                    name='role'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('Role')}</FormLabel>
                        <Select
                          items={roleOptions}
                          onValueChange={(value) => {
                            if (value === null) return
                            // A deputy admin is role 10 plus admin_role.
                            if (value === DEPUTY_ROLE_VALUE) {
                              field.onChange(ROLE.ADMIN)
                              form.setValue('admin_role', 'deputy')
                              return
                            }
                            field.onChange(Number.parseInt(value))
                            form.setValue('admin_role', undefined)
                          }}
                          value={
                            field.value === ROLE.ADMIN &&
                            selectedAdminRole === 'deputy'
                              ? DEPUTY_ROLE_VALUE
                              : String(field.value)
                          }
                        >
                          <FormControl>
                            <SelectTrigger>
                              <SelectValue placeholder={t('Select a role')} />
                            </SelectTrigger>
                          </FormControl>
                          <SelectContent alignItemWithTrigger={false}>
                            <SelectGroup>
                              {roleOptions.map((option) => (
                                <SelectItem
                                  key={option.value}
                                  value={option.value}
                                >
                                  {option.label}
                                </SelectItem>
                              ))}
                            </SelectGroup>
                          </SelectContent>
                        </Select>
                        <FormDescription>
                          {t("Set the user's role (cannot be Root)")}
                        </FormDescription>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                )}

                <FormField
                  control={form.control}
                  name='display_name'
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel>{t('Display Name')}</FormLabel>
                      <FormControl>
                        <Input
                          {...field}
                          placeholder={t('Enter display name')}
                        />
                      </FormControl>
                      <FormDescription>
                        {t('Leave empty to use username')}
                      </FormDescription>
                      <FormMessage />
                    </FormItem>
                  )}
                />

                {(!isUpdate || canResetPassword) && (
                  <FormField
                    control={form.control}
                    name='password'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('Password')}</FormLabel>
                        <FormControl
                          describedBy={
                            !isUpdate || field.value
                              ? 'user-password-strength'
                              : undefined
                          }
                        >
                          <PasswordInput
                            {...field}
                            value={field.value ?? ''}
                            autoComplete='new-password'
                            placeholder={
                              isUpdate
                                ? t('Leave empty to keep unchanged')
                                : t('Enter password (8–128 characters)')
                            }
                          />
                        </FormControl>
                        <PasswordStrength
                          id='user-password-strength'
                          value={field.value ?? ''}
                          quietWhenEmpty={isUpdate}
                        />
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                )}
              </SideDrawerSection>

              {/* Group & Quota Settings (Update only) */}
              {isUpdate && (
                <SideDrawerSection>
                  <h3 className='text-sm font-medium'>{t('Group & Quota')}</h3>

                  <FormField
                    control={form.control}
                    name='group'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('Group')}</FormLabel>
                        <FormControl>
                          <Combobox
                            options={groups.map((group) => ({
                              value: group,
                              label: group,
                            }))}
                            onValueChange={field.onChange}
                            value={field.value}
                            className='w-full'
                            placeholder={t('Select a group')}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name='quota_dollars'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>
                          {t('Remaining Quota ({{currency}})', {
                            currency: currencyLabel,
                          })}
                        </FormLabel>
                        <div className='flex gap-2'>
                          <FormControl>
                            <Input
                              value={
                                tokensOnly
                                  ? String(field.value || 0)
                                  : (field.value || 0).toFixed(6)
                              }
                              readOnly
                              className='flex-1'
                            />
                          </FormControl>
                          {canAdjustQuota && (
                            <Button
                              type='button'
                              variant='outline'
                              onClick={() => setQuotaDialogOpen(true)}
                            >
                              <Pencil className='mr-1 h-4 w-4' />
                              {t('Adjust Quota')}
                            </Button>
                          )}
                        </div>
                        <FormDescription>
                          {formatQuota(parseQuotaFromDollars(field.value || 0))}
                        </FormDescription>
                        <FormMessage />
                      </FormItem>
                    )}
                  />

                  <FormField
                    control={form.control}
                    name='remark'
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t('Remark')}</FormLabel>
                        <FormControl>
                          <Textarea
                            {...field}
                            placeholder={t(
                              'Admin notes (only visible to admins)'
                            )}
                            rows={3}
                          />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                </SideDrawerSection>
              )}

              {isUpdate && viewerIsRoot && (
                <SideDrawerSection>
                  <h3 className='text-sm font-medium'>
                    {t('API call addresses')}
                  </h3>
                  <p className='text-muted-foreground text-xs'>
                    {t(
                      'Where the calls of this user came from, to judge whether an API key was stolen. Only root sees this.'
                    )}
                  </p>
                  <Button
                    type='button'
                    variant='outline'
                    className='self-start'
                    onClick={() => setIpsDialogOpen(true)}
                  >
                    <Globe aria-hidden='true' />
                    {t('Show addresses')}
                  </Button>
                </SideDrawerSection>
              )}

              {isUpdate && (
                <UserAccessRestrictionsSection
                  groups={groupsLoaded ? groups : undefined}
                />
              )}

              {canEditAdminPermissions &&
                targetIsAdmin &&
                permissionCatalog.resources.length > 0 && (
                  <SideDrawerSection>
                    <h3 className='text-sm font-medium'>
                      {t('Admin Permissions')}
                    </h3>
                    <p className='text-muted-foreground text-xs'>
                      {t(
                        'Default administrator permissions can be overridden for this user.'
                      )}
                    </p>
                    {targetIsDeputy && (
                      <p className='text-muted-foreground text-xs'>
                        {t(
                          'Deputy admins can never view or manage recharge information.'
                        )}
                      </p>
                    )}
                    <FormField
                      control={form.control}
                      name='admin_permissions'
                      render={({ field }) => {
                        const selected = normalizeTargetPermissions(
                          field.value,
                          permissionCatalog,
                          editorAdminRole
                        )
                        return (
                          <FormItem>
                            <PermissionMatrix
                              resources={permissionEditor.catalog.resources}
                              value={selected}
                              onChange={field.onChange}
                            />
                            <FormMessage />
                          </FormItem>
                        )
                      }}
                    />
                    {currentUser && (
                      <p className='text-muted-foreground text-xs'>
                        {hasPermission(
                          currentUser,
                          ADMIN_PERMISSION_RESOURCES.CHANNEL,
                          ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
                        )
                          ? t(
                              'Your account can edit sensitive channel settings.'
                            )
                          : t(
                              'Your account cannot edit sensitive channel settings.'
                            )}
                      </p>
                    )}
                  </SideDrawerSection>
                )}

              {/* Binding Information (read-only except the email address) */}
              {isUpdate && (
                <SideDrawerSection>
                  <h3 className='text-sm font-medium'>
                    {t('Binding Information')}
                  </h3>
                  <p className='text-muted-foreground text-xs'>
                    {canChangeEmail
                      ? t(
                          'You can change the email address here. The other bindings are read-only; the user manages them in Security & Access.'
                        )
                      : t(
                          'Third-party account bindings (read-only, managed by user in Security & Access)'
                        )}
                  </p>

                  <div className='flex flex-col gap-3'>
                    {BINDING_FIELDS.map(({ key, label }) => (
                      <div key={key}>
                        <Label
                          htmlFor={`user-binding-${key}`}
                          className='text-muted-foreground text-xs'
                        >
                          {t(label)}
                        </Label>
                        <div className='mt-1 flex gap-2'>
                          <Input
                            id={`user-binding-${key}`}
                            value={
                              (key === 'email'
                                ? email
                                : (currentRow?.[
                                    key as keyof User
                                  ] as string)) || '-'
                            }
                            disabled
                            className='flex-1'
                          />
                          {key === 'email' && canChangeEmail && (
                            <Button
                              type='button'
                              variant='outline'
                              aria-label={t('Change email address')}
                              onClick={() => setEmailDialogOpen(true)}
                            >
                              <Pencil className='mr-1 h-4 w-4' />
                              {t('Change')}
                            </Button>
                          )}
                        </div>
                        {key === 'email' && isOwnAccount && (
                          <p className='text-muted-foreground mt-1 text-xs'>
                            {t(
                              'Change your own email address in Security & Access.'
                            )}
                          </p>
                        )}
                      </div>
                    ))}
                  </div>
                </SideDrawerSection>
              )}
            </form>
          </Form>
          <SheetFooter className={sideDrawerFooterClassName()}>
            <SheetClose
              render={<Button variant='outline' disabled={isSubmitting} />}
            >
              {t('Close')}
            </SheetClose>
            <Button form='user-form' type='submit' disabled={isSubmitting}>
              {isSubmitting ? t('Saving...') : t('Save changes')}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      {/* Adjust Quota Dialog */}
      {currentRow && canAdjustQuota && (
        <UserQuotaDialog
          open={quotaDialogOpen}
          onOpenChange={setQuotaDialogOpen}
          userId={currentRow.id}
          currentQuota={parseQuotaFromDollars(currentQuotaRaw || 0)}
          onSuccess={refreshUserData}
        />
      )}

      {currentRow && (
        <LazyUserIpsDialog
          user={ipsDialogOpen ? currentRow : null}
          onClose={() => setIpsDialogOpen(false)}
        />
      )}

      {currentRow && canChangeEmail && (
        <UserEmailDialog
          open={emailDialogOpen}
          onOpenChange={setEmailDialogOpen}
          user={currentRow}
          currentEmail={email}
          onSaved={(saved) => {
            setSavedEmail(saved)
            triggerRefresh()
          }}
        />
      )}
    </>
  )
}
