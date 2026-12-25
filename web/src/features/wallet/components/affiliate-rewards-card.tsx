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
import type { TFunction } from 'i18next'
import { Share2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { IconBadge } from '@/components/ui/icon-badge'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { formatQuota, formatTimestamp } from '@/lib/format'

import type { SelfBonusSummary, UserWalletData } from '../types'
import { BonusGrantList } from './bonus-grants-card'

interface AffiliateRewardsCardProps {
  user: UserWalletData | null
  affiliateLink: string
  onTransfer: () => void
  complianceConfirmed?: boolean
  loading?: boolean
  /** Expiring invite rewards and invites still waiting for a recharge */
  bonus?: SelfBonusSummary | null
}

/** What the user earns on invited users' recharges; '' while nothing is. */
function getCommissionNotice(
  invite: SelfBonusSummary['invite'] | undefined,
  t: TFunction
): string {
  const sentences: string[] = []
  if (invite && invite.commission_percent > 0) {
    sentences.push(
      t(
        'You get {{percent}}% each time a user you invited tops up, pays for a subscription or uses a redemption code.',
        { percent: invite.commission_percent }
      )
    )
    if (invite.commission_since > 0) {
      sentences.push(
        t('Only users who signed up since {{time}} count.', {
          time: formatTimestamp(invite.commission_since),
        })
      )
    }
    const cap = formatQuota(invite.commission_cap_quota)
    if (invite.commission_cap_quota > 0) {
      switch (invite.commission_cap_scope) {
        case 'invitee':
          sentences.push(
            t('At most {{cap}} in total from each invited user.', { cap })
          )
          break
        case 'inviter':
          sentences.push(t('At most {{cap}} in total.', { cap }))
          break
        default:
          sentences.push(t('At most {{cap}} each time.', { cap }))
      }
    }
  }
  if (invite && invite.commission_earned_quota > 0) {
    sentences.push(
      t('Commissions received so far: {{quota}}.', {
        quota: formatQuota(invite.commission_earned_quota),
      })
    )
  }
  return sentences.join(' ')
}

export function AffiliateRewardsCard({
  user,
  affiliateLink,
  onTransfer,
  complianceConfirmed = true,
  loading,
  bonus,
}: AffiliateRewardsCardProps) {
  const { t } = useTranslation()
  if (loading) {
    return (
      <Card data-card-hover='false' className='bg-muted/20 py-0'>
        <CardContent className='grid gap-4 p-3 sm:p-4 lg:grid-cols-[minmax(220px,1fr)_minmax(220px,0.72fr)_minmax(320px,1.15fr)] lg:items-center'>
          <div>
            <Skeleton className='h-5 w-32' />
            <Skeleton className='mt-2 h-4 w-48' />
          </div>
          <Skeleton className='h-14 rounded-lg' />
          <Skeleton className='h-10 rounded-lg' />
        </CardContent>
      </Card>
    )
  }

  const hasRewards = (user?.aff_quota ?? 0) > 0
  const affGrants = bonus?.aff_grants ?? []
  const pendingInviteCount = bonus?.pending_invites.count ?? 0
  const inviteThreshold = bonus?.invite.threshold_quota ?? 0
  const ownReward = bonus?.own_invite_reward
  let ownRewardNotice = ''
  if (ownReward?.status === 'pending' && ownReward.invitee_quota > 0) {
    ownRewardNotice =
      ownReward.threshold_quota > 0
        ? t(
            'Your invitation bonus of {{quota}} is granted once your total recharge reaches {{threshold}}.',
            {
              quota: formatQuota(ownReward.invitee_quota),
              threshold: formatQuota(ownReward.threshold_quota),
            }
          )
        : t('Your invitation bonus of {{quota}} is pending.', {
            quota: formatQuota(ownReward.invitee_quota),
          })
  }
  let pendingInviteNotice = ''
  if (pendingInviteCount > 0) {
    pendingInviteNotice =
      inviteThreshold > 0
        ? `${t(
            '{{count}} invited users have not reached the recharge threshold yet',
            { count: pendingInviteCount }
          )} ${t(
            'You get the reward for each of them once they have recharged {{threshold}} in total.',
            { threshold: formatQuota(inviteThreshold) }
          )}`
        : t('{{count}} invite rewards are waiting to be granted', {
            count: pendingInviteCount,
          })
  }
  const commissionNotice = complianceConfirmed
    ? getCommissionNotice(bonus?.invite, t)
    : ''
  const hasInviteDetails =
    affGrants.length > 0 ||
    commissionNotice !== '' ||
    pendingInviteNotice !== '' ||
    ownRewardNotice !== ''

  return (
    <Card data-card-hover='false' className='bg-muted/20 py-0'>
      <CardContent className='grid gap-3 p-3 sm:gap-4 sm:p-4 lg:grid-cols-[minmax(200px,1fr)_minmax(180px,0.65fr)_minmax(280px,1fr)] lg:items-center'>
        <div className='flex min-w-0 items-center gap-2.5'>
          <IconBadge tone='chart-3'>
            <Share2 />
          </IconBadge>
          <div className='min-w-0'>
            <h3 className='truncate text-sm font-semibold'>
              {t('Referral Program')}
            </h3>
            <p className='text-muted-foreground line-clamp-1 text-xs'>
              {t(
                'Earn rewards when users join through your referral link. Transfer accumulated rewards to your balance anytime.'
              )}
            </p>
          </div>
        </div>

        <div className='grid grid-cols-3 gap-1.5 text-center'>
          {[
            [t('Pending'), formatQuota(user?.aff_quota ?? 0)],
            [t('Total Earned'), formatQuota(user?.aff_history_quota ?? 0)],
            [t('Invites'), String(user?.aff_count ?? 0)],
          ].map(([label, value]) => (
            <div key={label}>
              <div className='text-muted-foreground truncate text-[10px] font-medium tracking-wider uppercase'>
                {label}
              </div>
              <div className='mt-0.5 truncate text-sm font-semibold tabular-nums'>
                {value}
              </div>
            </div>
          ))}
        </div>

        <div className='flex items-center gap-2'>
          <Input
            value={affiliateLink}
            readOnly
            className='border-muted bg-background/70 h-9 min-w-0 flex-1 font-mono text-xs'
          />
          <CopyButton
            value={affiliateLink}
            variant='outline'
            className='bg-background size-9 shrink-0'
            iconClassName='size-4'
            tooltip={t('Copy referral link')}
            aria-label={t('Copy referral link')}
          />
          {hasRewards && (
            <Button
              onClick={onTransfer}
              disabled={!complianceConfirmed}
              className='h-9 shrink-0 px-3'
              size='sm'
            >
              {t('Transfer to Balance')}
            </Button>
          )}
        </div>
        {!complianceConfirmed ? (
          <p className='text-muted-foreground text-xs lg:col-span-3'>
            {t(
              'Referral reward transfer is disabled until the administrator confirms compliance terms.'
            )}
          </p>
        ) : null}
        {hasInviteDetails && (
          <div className='space-y-3 border-t pt-3 lg:col-span-3'>
            {commissionNotice && (
              <p className='text-muted-foreground text-xs'>
                {commissionNotice}
              </p>
            )}
            {pendingInviteNotice && (
              <p className='text-muted-foreground text-xs'>
                {pendingInviteNotice}
              </p>
            )}
            {ownRewardNotice && (
              <p className='text-muted-foreground text-xs'>{ownRewardNotice}</p>
            )}
            {affGrants.length > 0 && (
              <div className='space-y-2'>
                <h4 className='text-xs font-semibold'>
                  {t('Expiring invite rewards')}
                </h4>
                <BonusGrantList
                  grants={affGrants}
                  totalCount={bonus?.aff_totals.count ?? affGrants.length}
                  use='transfer'
                />
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}
