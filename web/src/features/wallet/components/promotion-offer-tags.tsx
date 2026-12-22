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

// Plain text that lines up with the text around it and wraps where a preset
// button is too narrow for it.
const TAG_CLASS_NAME = 'text-xs leading-normal whitespace-normal'

/** Restriction and usage tags of a top-up promotion offer. */
export function PromotionOfferTags(props: PromotionOfferTagsProps) {
  const { t } = useTranslation()

  return (
    <>
      {props.used && (
        <StatusBadge
          type='text'
          variant='warning'
          copyable={false}
          className={TAG_CLASS_NAME}
        >
          {t('Already used')}
        </StatusBadge>
      )}
      {props.oncePerUser && (
        <StatusBadge
          type='text'
          variant='neutral'
          copyable={false}
          className={TAG_CLASS_NAME}
        >
          {t('Once per user')}
        </StatusBadge>
      )}
      {props.newUsersOnly && (
        <StatusBadge
          type='text'
          variant='info'
          copyable={false}
          className={TAG_CLASS_NAME}
        >
          {t('New users only')}
        </StatusBadge>
      )}
    </>
  )
}
