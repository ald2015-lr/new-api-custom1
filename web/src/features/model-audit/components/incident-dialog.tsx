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
import { zodResolver } from '@hookform/resolvers/zod'
import { useEffect, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import * as z from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { formatTimestampToDate } from '@/lib/format'

import { addIncidentAction, resolveIncident } from '../api'
import {
  ADMIN_INCIDENT_ACTIONS,
  INCIDENT_ACTIONS,
  INCIDENT_EVENTS,
  codeLabel,
} from '../constants'
import {
  modelAuditKeys,
  useAuditMutation,
  useIncident,
} from '../hooks/use-model-audit'
import type { IncidentActionEntry } from '../types'

const INCIDENT_KEYS = [
  modelAuditKeys.incident,
  modelAuditKeys.incidents,
  modelAuditKeys.modelStatus,
]

const actionSchema = z.object({
  action: z.enum(ADMIN_INCIDENT_ACTIONS),
  note: z
    .string()
    .trim()
    .min(1, 'Enter 1 to 500 characters')
    .refine((note) => [...note].length <= 500, 'Enter 1 to 500 characters'),
})
type ActionValues = z.infer<typeof actionSchema>

const resolveSchema = z.object({
  note: z
    .string()
    .trim()
    .refine((note) => [...note].length <= 500, 'Enter at most 500 characters'),
})
type ResolveValues = z.infer<typeof resolveSchema>

/** A validated submit that waits for root's confirmation. */
type PendingSubmit =
  | { kind: 'action'; values: ActionValues }
  | { kind: 'resolve'; values: ResolveValues }

type IncidentDialogProps = {
  incidentId: number | null
  onOpenChange: (open: boolean) => void
}

/** An incident's events, and root's actions on it. */
export function IncidentDialog(props: IncidentDialogProps) {
  const { t } = useTranslation()
  const query = useIncident(props.incidentId)
  const id = props.incidentId ?? 0
  const actionForm = useForm<ActionValues>({
    resolver: zodResolver(actionSchema),
    defaultValues: { action: 'other', note: '' },
  })
  const resolveForm = useForm<ResolveValues>({
    resolver: zodResolver(resolveSchema),
    defaultValues: { note: '' },
  })
  // Both writes are public log entries that cannot be deleted, and a
  // resolve cannot be undone: each is confirmed first.
  const [pending, setPending] = useState<PendingSubmit | null>(null)

  // Notes are public and cannot be deleted: a note typed for one incident
  // must not stay in the form when another one is opened.
  useEffect(() => {
    actionForm.reset()
    resolveForm.reset()
    setPending(null)
  }, [actionForm, resolveForm, props.incidentId])
  const addAction = useAuditMutation({
    mutationFn: (values: ActionValues) =>
      addIncidentAction(id, values.action, values.note),
    invalidates: INCIDENT_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const resolve = useAuditMutation({
    mutationFn: (values: ResolveValues) => resolveIncident(id, values.note),
    invalidates: INCIDENT_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const incident = query.data

  const confirmPending = () => {
    if (pending?.kind === 'action') {
      addAction.mutate(pending.values, {
        onSuccess: () => actionForm.reset(),
        onSettled: () => setPending(null),
      })
    } else if (pending?.kind === 'resolve') {
      resolve.mutate(pending.values, { onSettled: () => setPending(null) })
    }
  }

  const columns: StaticDataTableColumn<IncidentActionEntry>[] = [
    {
      id: 'at',
      header: t('Time'),
      cell: (entry) => formatTimestampToDate(entry.at),
    },
    {
      id: 'event',
      header: t('Incident event'),
      cell: (entry) => codeLabel(t, INCIDENT_EVENTS, entry.kind),
    },
    {
      id: 'action',
      header: t('Incident action'),
      cell: (entry) =>
        entry.action ? codeLabel(t, INCIDENT_ACTIONS, entry.action) : '-',
    },
    { id: 'note', header: t('Note'), cell: (entry) => entry.note || '-' },
  ]

  let content = <LoadingState />
  if (query.isError) {
    content = <ErrorState onRetry={() => void query.refetch()} />
  } else if (incident) {
    content = (
      <div className='space-y-4'>
        <StaticDataTable
          columns={columns}
          data={incident.actions ?? []}
          getRowKey={(entry, index) => `${entry.at}-${index}`}
          className='overflow-x-auto'
        />
        <Alert>
          <AlertDescription>
            {t(
              'Notes are published in the transparency log and cannot be deleted. Do not name a channel or an upstream host.'
            )}
          </AlertDescription>
        </Alert>
        <Form {...actionForm}>
          <form
            noValidate
            className='space-y-3'
            onSubmit={(event) => {
              event.stopPropagation()
              void actionForm.handleSubmit((values) =>
                setPending({ kind: 'action', values })
              )(event)
            }}
          >
            <h3 className='text-sm font-semibold'>{t('Add action')}</h3>
            <FormField
              control={actionForm.control}
              name='action'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Incident action')}</FormLabel>
                  <FormControl>
                    <NativeSelect className='w-full' {...field}>
                      {ADMIN_INCIDENT_ACTIONS.map((action) => (
                        <NativeSelectOption key={action} value={action}>
                          {codeLabel(t, INCIDENT_ACTIONS, action)}
                        </NativeSelectOption>
                      ))}
                    </NativeSelect>
                  </FormControl>
                </FormItem>
              )}
            />
            <FormField
              control={actionForm.control}
              name='note'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Note')}</FormLabel>
                  <FormControl>
                    <Textarea {...field} rows={2} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
            <Button type='submit' size='sm' disabled={addAction.isPending}>
              {t('Add action')}
            </Button>
          </form>
        </Form>
        {incident.resolved_at === 0 && (
          <Form {...resolveForm}>
            <form
              noValidate
              className='space-y-3'
              onSubmit={(event) => {
                event.stopPropagation()
                void resolveForm.handleSubmit((values) =>
                  setPending({ kind: 'resolve', values })
                )(event)
              }}
            >
              <h3 className='text-sm font-semibold'>{t('Resolve incident')}</h3>
              <FormField
                control={resolveForm.control}
                name='note'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Note')}</FormLabel>
                    <FormControl>
                      <Textarea {...field} rows={2} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
              <Button
                type='submit'
                size='sm'
                variant='outline'
                disabled={resolve.isPending}
              >
                {t('Resolve incident')}
              </Button>
            </form>
          </Form>
        )}
      </div>
    )
  }

  return (
    <Dialog
      open={props.incidentId != null}
      onOpenChange={props.onOpenChange}
      title={t('Incident {{id}}', { id })}
      description={incident?.model_key}
      contentClassName='sm:max-w-3xl'
    >
      {content}
      <ConfirmDialog
        open={pending != null}
        onOpenChange={(open) => {
          if (!open) setPending(null)
        }}
        title={
          pending?.kind === 'resolve'
            ? t('Resolve this incident?')
            : t('Add this action to the incident?')
        }
        desc={
          pending?.kind === 'resolve'
            ? t(
                'Resolving cannot be undone. The note is published in the transparency log and cannot be deleted.'
              )
            : t(
                'The action and its note are published in the transparency log and cannot be deleted.'
              )
        }
        confirmText={
          pending?.kind === 'resolve' ? t('Resolve incident') : t('Add action')
        }
        isLoading={addAction.isPending || resolve.isPending}
        handleConfirm={confirmPending}
      />
    </Dialog>
  )
}
