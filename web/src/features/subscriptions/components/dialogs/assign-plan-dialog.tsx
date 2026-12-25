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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { GroupBadge } from '@/components/group-badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { searchUsers } from '@/features/users/api'
import { isUserDeleted } from '@/features/users/constants'
import type { User } from '@/features/users/types'
import {
  getServerMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { createUserSubscription, getUserSubscriptions } from '../../api'
import type { SubscriptionPlan } from '../../types'
import { useSubscriptions } from '../subscriptions-provider'

const ASSIGN_PLAN_KEY = ['subscriptions', 'assign']
const MAX_RESULTS = 20

/** Finds a user and gives them the plan of the current row, without payment. */
export function AssignPlanDialog() {
  const { t } = useTranslation()
  const { open, setOpen, currentRow } = useSubscriptions()

  return (
    <Dialog
      open={open === 'assign'}
      onOpenChange={(next) => !next && setOpen(null)}
      title={t('Assign to a user')}
      description={currentRow?.plan.title}
      contentClassName='sm:max-w-lg'
      contentHeight='auto'
    >
      {currentRow && <AssignPlan plan={currentRow.plan} />}
    </Dialog>
  )
}

function AssignPlan(props: { plan: SubscriptionPlan }) {
  const { t } = useTranslation()
  const [draft, setDraft] = useState('')
  const [keyword, setKeyword] = useState('')
  const [target, setTarget] = useState<User | null>(null)

  const users = useQuery({
    queryKey: ['subscriptions', 'assign-users', keyword],
    queryFn: async () => {
      // Names and emails also match a number. The IDs in ascending order keep
      // the user with that ID on the first page.
      const byId = /^\d+$/.test(keyword)
      const res = await searchUsers({
        keyword,
        page_size: MAX_RESULTS,
        ...(byId && { sort_by: 'id', sort_order: 'asc' }),
      })
      return requireServerSuccess(res).data
    },
    enabled: keyword !== '',
  })

  const handleSearch = (event: FormEvent) => {
    event.preventDefault()
    const next = draft.trim()
    if (next === keyword) void users.refetch()
    else setKeyword(next)
  }

  let emptyText = t('No matching results')
  if (users.isFetching) emptyText = t('Loading...')
  else if (users.isError) emptyText = t('Loading failed')

  return (
    <div className='flex flex-col gap-4'>
      <form className='flex gap-2' onSubmit={handleSearch}>
        <Input
          aria-label={t('Username, email or user ID')}
          placeholder={t('Username, email or user ID')}
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
        />
        <Button type='submit' variant='outline' disabled={!draft.trim()}>
          {t('Search')}
        </Button>
      </form>

      {keyword !== '' && (
        <StaticDataTable
          data={users.data?.items ?? []}
          getRowKey={(user) => user.id}
          emptyClassName='text-muted-foreground py-8'
          emptyContent={emptyText}
          columns={[
            {
              id: 'user',
              header: t('User'),
              cell: (user) => (
                <div>
                  <div className='font-medium'>{user.username}</div>
                  <div className='text-muted-foreground text-sm'>
                    ID: {user.id}
                  </div>
                </div>
              ),
            },
            {
              id: 'group',
              header: t('Group'),
              cell: (user) => <GroupBadge group={user.group} />,
            },
            {
              id: 'actions',
              header: <span className='sr-only'>{t('Actions')}</span>,
              className: 'text-right',
              cellClassName: 'text-right',
              cell: (user) =>
                isUserDeleted(user) ? (
                  <span className='text-muted-foreground'>{t('Deleted')}</span>
                ) : (
                  <Button size='sm' onClick={() => setTarget(user)}>
                    {t('Assign')}
                  </Button>
                ),
            },
          ]}
        />
      )}

      {(users.data?.total ?? 0) > MAX_RESULTS && (
        <p className='text-muted-foreground text-sm'>
          {t(
            'Only the first {{count}} matching users are shown. Enter more of the name or the user ID.',
            { count: MAX_RESULTS }
          )}
        </p>
      )}

      {target && (
        <ConfirmAssign
          key={target.id}
          plan={props.plan}
          user={target}
          onClose={() => setTarget(null)}
        />
      )}
    </div>
  )
}

function ConfirmAssign(props: {
  plan: SubscriptionPlan
  user: User
  onClose: () => void
}) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const names = { plan: props.plan.title, user: props.user.username }

  // The purchase limit does not stop an administrator, so say what the user
  // already has.
  const active = useQuery({
    queryKey: ['subscriptions', 'active-count', props.plan.id, props.user.id],
    queryFn: async () => {
      const res = requireServerSuccess(
        await getUserSubscriptions(props.user.id)
      )
      const now = Date.now() / 1000
      return (res.data ?? []).filter(
        ({ subscription }) =>
          subscription.plan_id === props.plan.id &&
          subscription.status === 'active' &&
          subscription.end_time > now
      ).length
    },
    gcTime: 0,
  })

  const assign = useMutation({
    mutationKey: ASSIGN_PLAN_KEY,
    mutationFn: async () =>
      requireServerSuccess(
        await createUserSubscription(props.user.id, { plan_id: props.plan.id })
      ),
    onSuccess: (res) => {
      toast.success(t('Assigned {{plan}} to {{user}}', names), {
        description: getServerMessage(res.data),
      })
      props.onClose()
    },
  })

  const handleConfirm = () => {
    // The second click of a double click can come before the button is disabled.
    if (queryClient.isMutating({ mutationKey: ASSIGN_PLAN_KEY })) return
    assign.mutate()
  }

  return (
    <ConfirmDialog
      open
      onOpenChange={(next) => !next && !assign.isPending && props.onClose()}
      title={t('Assign {{plan}} to {{user}}?', names)}
      desc={t(
        'The plan starts at once, costs the user nothing and ignores the purchase limit.'
      )}
      confirmText={t('Assign')}
      handleConfirm={handleConfirm}
      disabled={active.isLoading}
      isLoading={assign.isPending}
    >
      {!!active.data && (
        <p className='text-destructive text-sm'>
          {t(
            'This user already has {{count}} active subscriptions of this plan.',
            { count: active.data }
          )}
        </p>
      )}
    </ConfirmDialog>
  )
}
