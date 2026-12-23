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

import { Badge } from '@/components/ui/badge'
import { cn } from '@/lib/utils'

import type { UsageLog } from '../data/schema'
import { getClientTaskText, getToolUseText } from '../lib/format'
import type { LogOtherData } from '../types'

/**
 * What a log's request was for when it was not a plain question, as a small
 * pill beside the log type: a round of tool calls, or a request the client sent
 * by itself. Nothing for any other log.
 */
export function RequestTag(props: {
  log: UsageLog
  other: LogOtherData | null | undefined
}) {
  const { t } = useTranslation()
  const clientTask = getClientTaskText(props.log, props.other, t)
  const toolUse = getToolUseText(props.log, props.other, t)
  const label = clientTask?.label ?? toolUse?.label
  if (!label) return null

  return (
    <Badge
      variant='secondary'
      title={clientTask?.reason ?? toolUse?.request ?? label}
      className={cn(
        // Over the text size that the log table sets for its cells.
        'h-auto max-w-full shrink rounded-[calc(var(--radius)*0.375)] border-0 px-1.5 py-0 !text-xs leading-normal whitespace-normal',
        clientTask
          ? 'bg-violet-100 text-violet-700 dark:bg-violet-500/20 dark:text-violet-300'
          : 'bg-sky-100 text-sky-700 dark:bg-sky-500/20 dark:text-sky-300'
      )}
    >
      {label}
    </Badge>
  )
}
