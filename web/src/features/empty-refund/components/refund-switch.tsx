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

import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import {
  SEGMENTED_SWITCH_CLASS,
  SEGMENTED_SWITCH_ITEM_CLASS,
} from '@/features/task-plugins/components/plugin-kind-switch'

import { RECENT_REFUND_DAYS } from '../constants'

type RefundSwitchProps<T extends string> = {
  label: string
  options: { value: T; label: string }[]
  value: T
  onValueChange: (value: T) => void
}

/** A small switch between a few lists of refunds; one is always chosen. */
export function RefundSwitch<T extends string>(props: RefundSwitchProps<T>) {
  return (
    <ToggleGroup
      value={[props.value]}
      onValueChange={(values) => {
        const next = props.options.find(
          (option) =>
            option.value !== props.value && values.includes(option.value)
        )
        if (next) props.onValueChange(next.value)
      }}
      aria-label={props.label}
      spacing={1}
      className={SEGMENTED_SWITCH_CLASS}
    >
      {props.options.map((option) => (
        <ToggleGroupItem
          key={option.value}
          value={option.value}
          className={SEGMENTED_SWITCH_ITEM_CLASS}
        >
          {option.label}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}

/** The last days, or with undefined all refunds. */
export function RefundPeriodSwitch(props: {
  days: number | undefined
  onDaysChange: (days: number | undefined) => void
}) {
  const { t } = useTranslation()
  return (
    <RefundSwitch
      label={t('Period')}
      options={[
        { value: 'recent', label: t('Last 30 days') },
        { value: 'all', label: t('All-time') },
      ]}
      value={props.days ? 'recent' : 'all'}
      onValueChange={(value) =>
        props.onDaysChange(value === 'recent' ? RECENT_REFUND_DAYS : undefined)
      }
    />
  )
}
