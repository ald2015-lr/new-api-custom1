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
import { getSuccessRateDotClass } from '@/features/performance-metrics/lib/format'
import type { IdleStatusColor } from '@/features/performance-metrics/types'
import { cn } from '@/lib/utils'

import type { StatusBarTitle, StatusSlot } from '../lib/status-bars'

export type StatusBarsProps = {
  slots: readonly StatusSlot[]
  /** The native title of a bar (createStatusBarTitle). */
  title: StatusBarTitle
  /** The colour of a bar without requests; grey when the server names none. */
  idleColor?: IdleStatusColor
}

/**
 * The bars of a status strip, oldest first, filling the strip the caller
 * lays out (a flex row with a fixed height and gap): each bar takes an equal
 * share of the width and the full height. A bar with requests takes the
 * colour of its success rate. One without is the green of a full success rate
 * or a grey that shows against the card in every theme (`bg-muted` nearly
 * equals the card, so periods without requests looked like missing bars); its
 * title says in both cases that it had no requests.
 */
export function StatusBars(props: StatusBarsProps) {
  const idleClass =
    props.idleColor === 'green'
      ? getSuccessRateDotClass(100)
      : 'bg-muted-foreground/30'
  return props.slots.map((slot) => (
    <span
      key={slot.start}
      aria-hidden
      title={props.title(slot.start, slot.seconds, slot.rate)}
      className={cn(
        'h-full min-w-0 flex-1 rounded-xs',
        slot.rate == null ? idleClass : getSuccessRateDotClass(slot.rate)
      )}
    />
  ))
}
