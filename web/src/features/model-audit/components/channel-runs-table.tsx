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

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { StatusBadge } from '@/components/status-badge'
import { toIntlLocale } from '@/i18n/languages'
import { formatTimestampToDate } from '@/lib/format'

import {
  L1_OUTCOMES,
  PURITY_FLAGS,
  RUN_REASONS,
  RUN_RESULTS,
  RUN_STATUSES,
  RUN_TRIGGERS,
  codeLabel,
  codeVariant,
} from '../constants'
import { formatPValue } from '../lib/format'
import type { ChannelDiagnosis } from '../types'

type ChannelRunsTableProps = {
  runs: ChannelDiagnosis[]
  emptyText: string
}

/** Channel runs: the latest per channel, or those an audit triggered. */
export function ChannelRunsTable(props: ChannelRunsTableProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)

  const columns: StaticDataTableColumn<ChannelDiagnosis>[] = [
    {
      id: 'channel',
      header: t('Channel'),
      cell: (run) => `${run.channel_name} #${run.channel_id}`,
    },
    {
      id: 'trigger',
      header: t('Trigger'),
      cell: (run) => codeLabel(t, RUN_TRIGGERS, run.trigger),
    },
    {
      id: 'status',
      header: t('Status'),
      cell: (run) => (
        <StatusBadge
          label={codeLabel(t, RUN_STATUSES, run.status)}
          variant={codeVariant(RUN_STATUSES, run.status)}
          copyable={false}
        />
      ),
    },
    {
      id: 'result',
      header: t('Result'),
      cell: (run) =>
        run.result ? (
          <StatusBadge
            label={codeLabel(t, RUN_RESULTS, run.result)}
            variant={codeVariant(RUN_RESULTS, run.result)}
            copyable={false}
          />
        ) : (
          '-'
        ),
    },
    {
      id: 'decision',
      header: t('Decision'),
      cell: (run) =>
        run.decision_reason
          ? codeLabel(t, RUN_REASONS, run.decision_reason)
          : '-',
    },
    {
      id: 'p',
      header: 'p_audit · KBF · FC',
      cell: (run) =>
        [run.p_audit, run.kbf_p, run.fc_p]
          .map((p) => formatPValue(p, locale))
          .join(' · '),
    },
    {
      id: 'l1',
      header: 'L1',
      cell: (run) =>
        run.l1_outcome ? codeLabel(t, L1_OUTCOMES, run.l1_outcome) : '-',
    },
    {
      id: 'flags',
      header: t('Purity flags'),
      cell: (run) =>
        (run.purity_flags ?? [])
          .map((flag) => codeLabel(t, PURITY_FLAGS, flag))
          .join(', ') || '-',
    },
    {
      id: 'finished',
      header: t('Finished'),
      cell: (run) => formatTimestampToDate(run.finished_at),
    },
  ]

  return (
    <StaticDataTable
      columns={columns}
      data={props.runs}
      getRowKey={(run) => run.run_id}
      emptyContent={props.emptyText}
      className='overflow-x-auto'
    />
  )
}
