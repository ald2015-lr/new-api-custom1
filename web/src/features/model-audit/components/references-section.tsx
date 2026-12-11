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
import { Plus } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import {
  DataTableRowActionMenu,
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { DropdownMenuItem } from '@/components/ui/dropdown-menu'
import { toIntlLocale } from '@/i18n/languages'

import {
  KEY_SOURCES,
  REFERENCE_ROLES,
  REFERENCE_SOURCES,
  VENDOR_NAMES,
  codeLabel,
  codeVariant,
} from '../constants'
import { useReferences, useTargets } from '../hooks/use-model-audit'
import { formatUsd } from '../lib/format'
import { referenceKeySource } from '../lib/reference-form'
import { type SetupRequest, setupRequestSharingKey } from '../lib/registration'
import type { ModelAuditSectionProps } from '../section-meta'
import type { Reference, RegistrationQueueEntry } from '../types'
import { BaselinesDialog } from './baselines-dialog'
import { QuickSetupDialog } from './quick-setup-dialog'
import { ReferenceDeleteDialog } from './reference-delete-dialog'
import { ReferenceDialog } from './reference-dialog'
import { RegistrationDialog } from './registration-dialog'
import { RegistrationQueue } from './registration-queue'
import { RegistrationsList } from './registrations-list'
import { RunDetailDialog } from './run-detail-dialog'

type EditState = { reference: Reference | null } | null

/** References, their registration and their baselines. */
export function ReferencesSection(props: ModelAuditSectionProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const referencesQuery = useReferences()
  const targetsQuery = useTargets()
  const [editing, setEditing] = useState<EditState>(null)
  const [planning, setPlanning] = useState<Reference | null>(null)
  const [baselinesOf, setBaselinesOf] = useState<Reference | null>(null)
  const [deleting, setDeleting] = useState<Reference | null>(null)
  const [runId, setRunId] = useState<number | null>(null)
  const [setup, setSetup] = useState<SetupRequest | null>(null)

  // A dropped queue entry is planned again through one-click setup with the
  // names that use its model, in their audit group; without such a name,
  // through its reference.
  const estimateAgain = (entry: RegistrationQueueEntry) => {
    const request = setupRequestSharingKey(
      targetsQuery.data ?? [],
      entry.model_key
    )
    if (request) {
      setSetup(request)
      return
    }
    const ref = referencesQuery.data?.find((r) => r.id === entry.reference_id)
    if (ref) setPlanning(ref)
  }

  const columns: StaticDataTableColumn<Reference>[] = [
    {
      id: 'model',
      header: t('Model key'),
      cell: (ref) => <span className='font-mono'>{ref.model_key}</span>,
    },
    {
      id: 'source',
      header: t('Source'),
      cell: (ref) => codeLabel(t, REFERENCE_SOURCES, ref.source_type),
    },
    {
      id: 'vendor',
      header: t('Vendor'),
      cell: (ref) => VENDOR_NAMES[ref.vendor] ?? ref.vendor,
    },
    {
      id: 'upstream',
      header: t('Upstream model'),
      cell: (ref) => ref.params_profile?.upstream_model || '-',
    },
    {
      id: 'role',
      header: t('Role'),
      cell: (ref) => codeLabel(t, REFERENCE_ROLES, ref.role),
    },
    {
      id: 'prices',
      header: t('Price per million tokens (input / output)'),
      cell: (ref) =>
        `${formatUsd(ref.price_input_per_m, locale)} / ${formatUsd(ref.price_output_per_m, locale)}`,
    },
    {
      id: 'enabled',
      header: t('Enabled'),
      cell: (ref) => (
        <StatusBadge
          label={ref.enabled ? t('Enabled') : t('Disabled')}
          variant={ref.enabled ? 'success' : 'neutral'}
          copyable={false}
        />
      ),
    },
    {
      id: 'key',
      header: t('Key'),
      cell: (ref) => {
        const source = referenceKeySource(ref)
        return (
          <StatusBadge
            label={codeLabel(t, KEY_SOURCES, source)}
            variant={codeVariant(KEY_SOURCES, source)}
            copyable={false}
          />
        )
      },
    },
    {
      id: 'actions',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (ref) => (
        <DataTableRowActionMenu
          ariaLabel={t('Actions for {{name}}', { name: ref.model_key })}
        >
          <DropdownMenuItem onClick={() => setEditing({ reference: ref })}>
            {t('Edit')}
          </DropdownMenuItem>
          {ref.role !== 'discriminator' && (
            <DropdownMenuItem onClick={() => setPlanning(ref)}>
              {t('Plan registration')}
            </DropdownMenuItem>
          )}
          <DropdownMenuItem onClick={() => setBaselinesOf(ref)}>
            {t('Baselines')}
          </DropdownMenuItem>
          <DropdownMenuItem
            className='text-destructive focus:text-destructive'
            onClick={() => setDeleting(ref)}
          >
            {t('Delete reference')}
          </DropdownMenuItem>
        </DataTableRowActionMenu>
      ),
    },
  ]

  let table = <LoadingState />
  if (referencesQuery.isError) {
    table = <ErrorState onRetry={() => void referencesQuery.refetch()} />
  } else if (referencesQuery.data) {
    table = (
      <StaticDataTable
        columns={columns}
        data={referencesQuery.data}
        getRowKey={(ref) => ref.id}
        emptyContent={t('No reference yet')}
        className='overflow-x-auto'
      />
    )
  }

  return (
    <div className='space-y-6'>
      <section className='space-y-3'>
        <div className='flex items-center justify-between gap-2'>
          <h2 className='text-base font-semibold'>{t('References')}</h2>
          <Button size='sm' onClick={() => setEditing({ reference: null })}>
            <Plus className='size-4' aria-hidden='true' />
            {t('Create reference')}
          </Button>
        </div>
        {table}
      </section>
      <RegistrationQueue onEstimateAgain={estimateAgain} />
      <RegistrationsList onOpenRun={setRunId} />
      <ReferenceDialog
        open={editing != null}
        onOpenChange={(open) => {
          if (!open) setEditing(null)
        }}
        reference={editing?.reference ?? null}
      />
      <RegistrationDialog
        reference={planning}
        targets={targetsQuery.data ?? []}
        onOpenChange={(open) => {
          if (!open) setPlanning(null)
        }}
      />
      <BaselinesDialog
        reference={baselinesOf}
        onOpenChange={(open) => {
          if (!open) setBaselinesOf(null)
        }}
      />
      <ReferenceDeleteDialog
        reference={deleting}
        onOpenChange={(open) => {
          if (!open) setDeleting(null)
        }}
      />
      <RunDetailDialog
        runId={runId}
        onOpenChange={(open) => {
          if (!open) setRunId(null)
        }}
      />
      {setup && (
        <QuickSetupDialog
          names={setup.names}
          auditGroup={setup.auditGroup}
          onOpenChange={(open) => {
            if (!open) setSetup(null)
          }}
          onOpenSection={props.onOpenSection}
        />
      )}
    </div>
  )
}
