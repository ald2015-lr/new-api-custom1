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
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'

type PromotionOfferTagsProps = {
  oncePerUser: boolean
  newUsersOnly: boolean
  /** The user already got this once-only offer */
  used?: boolean
}

/** Restriction and usage tags of a top-up promotion offer. */
export function PromotionOfferTags(props: PromotionOfferTagsProps) {
  const { t } = useTranslation()

  return (
    <>
      {props.used && (
        <StatusBadge
          label={t('Already used')}
          variant='warning'
          copyable={false}
        />
      )}
      {props.oncePerUser && (
        <StatusBadge
          label={t('Once per user')}
          variant='neutral'
          copyable={false}
        />
      )}
      {props.newUsersOnly && (
        <StatusBadge
          label={t('New users only')}
          variant='info'
          copyable={false}
        />
      )}
    </>
  )
}
