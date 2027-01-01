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
import { useTranslation } from 'react-i18next'

import { StatusBadge, type StatusBadgeProps } from '@/components/status-badge'

import type { TopupPromotionPhase } from './topup-promotions'

const PHASE_VARIANTS: Record<TopupPromotionPhase, StatusBadgeProps['variant']> =
  {
    not_started: 'info',
    active: 'success',
    ended: 'neutral',
    disabled: 'warning',
  }

function phaseLabel(phase: TopupPromotionPhase, t: TFunction): string {
  switch (phase) {
    case 'not_started':
      return t('Not started')
    case 'active':
      return t('Active', { context: 'promotion' })
    case 'ended':
      return t('Ended')
    default:
      return t('Disabled', { context: 'promotion' })
  }
}

/** Says whether an activity runs now. */
export function TopupPhaseBadge(props: { phase: TopupPromotionPhase }) {
  const { t } = useTranslation()
  return (
    <StatusBadge
      label={phaseLabel(props.phase, t)}
      variant={PHASE_VARIANTS[props.phase]}
      copyable={false}
    />
  )
}
