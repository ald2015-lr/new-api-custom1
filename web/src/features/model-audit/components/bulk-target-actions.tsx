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
import type { Table } from '@tanstack/react-table'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { DataTableBulkActions } from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { bulkUpdateTargets, deleteTarget } from '../api'
import { TARGET_CHANGE_KEYS, useAuditMutation } from '../hooks/use-model-audit'
import { hasPublicAccusation } from '../lib/public-state'
import { type SetupRequest, setupRequestsOf } from '../lib/registration'
import { messageText } from '../lib/server-refusal'
import type { AuditTarget, BulkUpdateRequest, BulkUpdateResult } from '../types'

/**
 * Lifts the floating bar above the page footer: the console's selection bar
 * holds many actions and would otherwise cover the pagination there.
 */
export const BULK_BAR_ABOVE_FOOTER = 'bottom-20'

type BulkTargetActionsProps = {
  table: Table<AuditTarget>
  onQuickCheck: (ids: number[]) => void
  onPrepare: (request: SetupRequest) => void
}

type PendingConfirm = 'quick_off' | 'deep_off' | 'delete' | null

/** The note shown when a change would leave a public accusation in place. */
function AccusationNote(props: { text: string }) {
  return (
    <Alert>
      <AlertDescription>{props.text}</AlertDescription>
    </Alert>
  )
}

/**
 * Actions on the selected site names, or on every name the filters match:
 * quick check now, regular quick checks in or out, deep comparison on or
 * off, baselines and delete. Long selections go to the server in chunks.
 */
export function BulkTargetActions(props: BulkTargetActionsProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [confirm, setConfirm] = useState<PendingConfirm>(null)
  // The last bulk change, when part of it was refused.
  const [incomplete, setIncomplete] = useState<BulkUpdateResult | null>(null)
  const table = props.table
  const selected = table
    .getFilteredSelectedRowModel()
    .rows.map((row) => row.original)
  const matching = table.getFilteredRowModel().rows
  const ids = selected.map((target) => target.id)
  const accused = selected.some(hasPublicAccusation)
  const pending = selected.filter(
    (target) => target.pending_enable && !target.enabled
  )
  const loggedDeep = selected.filter(
    (target) => target.enabled && target.logged_state
  ).length
  const clearSelection = () => table.resetRowSelection()

  const update = useAuditMutation({
    mutationFn: (body: BulkUpdateRequest) => bulkUpdateTargets(body),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  // Bulk delete: no bulk endpoint, so one request per name, in order; the
  // first refusal stops the rest. The count deleted so far is shown while it
  // runs and named in the failure toast.
  const deletedRef = useRef(0)
  const [deleted, setDeleted] = useState(0)
  const remove = useAuditMutation({
    mutationFn: async (targets: AuditTarget[]) => {
      deletedRef.current = 0
      setDeleted(0)
      for (const target of targets) {
        await deleteTarget(target.id)
        deletedRef.current += 1
        setDeleted(deletedRef.current)
      }
      return { success: true }
    },
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Deleted successfully',
    errorMessage: 'Delete failed',
    // Some names may be gone already: refresh, and say how many.
    refreshOnError: true,
    toastErrors: false,
  })
  const run = (body: Omit<BulkUpdateRequest, 'ids'>) =>
    update.mutate(
      { ids, ...body },
      {
        onSuccess: ({ data }) => {
          clearSelection()
          setConfirm(null)
          if (data?.failed.length || data?.annotation_failed.length) {
            setIncomplete(data)
          }
        },
      }
    )
  const busy = update.isPending || remove.isPending
  const accusationNote = t(
    'Some selected names currently show a public mismatch or pending review. They stay on the user page until the result is cleared; only deleting the name removes it.'
  )

  return (
    <>
      <DataTableBulkActions
        table={table}
        entityName={t('Site name')}
        className={BULK_BAR_ABOVE_FOOTER}
      >
        {selected.length < matching.length && (
          <Button
            type='button'
            size='sm'
            variant='ghost'
            onClick={() =>
              table.setRowSelection(
                Object.fromEntries(matching.map((row) => [row.id, true]))
              )
            }
          >
            {t('Select all {{n}} matching', {
              n: formatNumber(matching.length, locale),
            })}
          </Button>
        )}
        <Button
          type='button'
          size='sm'
          disabled={busy}
          onClick={() => props.onQuickCheck(ids)}
        >
          {t('Quick check now')}
        </Button>
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={busy}
          onClick={() => run({ quick_check: true })}
        >
          {t('Include in regular quick checks')}
        </Button>
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={busy}
          onClick={() =>
            accused ? setConfirm('quick_off') : run({ quick_check: false })
          }
        >
          {t('Remove from regular quick checks')}
        </Button>
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={busy}
          onClick={() => run({ deep: true })}
        >
          {t('Turn on deep comparison')}
        </Button>
        <Button
          type='button'
          size='sm'
          variant='outline'
          disabled={busy}
          onClick={() => setConfirm('deep_off')}
        >
          {t('Turn off deep comparison')}
        </Button>
        {setupRequestsOf(pending).map((request) => (
          <Button
            key={request.auditGroup}
            type='button'
            size='sm'
            variant='outline'
            onClick={() => props.onPrepare(request)}
          >
            {t('Prepare baselines in one click')}
          </Button>
        ))}
        <Button
          type='button'
          size='sm'
          variant='destructive'
          disabled={busy}
          onClick={() => setConfirm('delete')}
        >
          {t('Delete')}
        </Button>
      </DataTableBulkActions>
      <ConfirmDialog
        open={confirm === 'quick_off'}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={t('Remove from regular quick checks')}
        desc={accusationNote}
        isLoading={update.isPending}
        handleConfirm={() => run({ quick_check: false })}
      />
      <ConfirmDialog
        open={confirm === 'deep_off'}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={t('Turn off deep comparison')}
        desc={t(
          'Turn off deep comparison for {{n}} names? {{logged}} of them have a state in the transparency log; a permanent "audits stopped" note is added to each.',
          {
            n: formatNumber(selected.length, locale),
            logged: formatNumber(loggedDeep, locale),
          }
        )}
        destructive
        isLoading={update.isPending}
        handleConfirm={() => run({ deep: false })}
      >
        {accused && <AccusationNote text={accusationNote} />}
      </ConfirmDialog>
      <ConfirmDialog
        open={confirm === 'delete'}
        onOpenChange={(open) => !open && setConfirm(null)}
        title={t('Delete site name')}
        desc={t('Delete {{n}} site names? Their history stays in the log.', {
          n: formatNumber(selected.length, locale),
        })}
        destructive
        confirmText={t('Delete')}
        isLoading={remove.isPending}
        handleConfirm={() => {
          const total = selected.length
          remove.mutate(selected, {
            onSuccess: () => {
              clearSelection()
              setConfirm(null)
            },
            onError: (error) => {
              setConfirm(null)
              handleServerError(error, t('Delete failed'), {
                title: t(
                  'Deleted {{deleted}} of {{n}} site names; the others were not deleted',
                  {
                    deleted: formatNumber(deletedRef.current, locale),
                    n: formatNumber(total, locale),
                  }
                ),
                description: getServerErrorMessage(error, t('Delete failed')),
              })
            },
          })
        }}
      >
        {accused && (
          <AccusationNote
            text={t(
              'Some selected names currently show a public mismatch or pending review; deleting them removes them from the user page.'
            )}
          />
        )}
        {remove.isPending && (
          <p role='status' className='text-muted-foreground text-sm'>
            {t('Deleted {{deleted}} of {{n}}', {
              deleted: formatNumber(deleted, locale),
              n: formatNumber(selected.length, locale),
            })}
          </p>
        )}
      </ConfirmDialog>
      {incomplete && (
        <Dialog
          open
          onOpenChange={(open) => !open && setIncomplete(null)}
          title={t('Some changes were not completed')}
        >
          <ul className='text-destructive list-disc space-y-1 ps-4 text-sm'>
            {incomplete.failed.map((item) => (
              <li key={item.id}>
                <span className='font-mono'>{item.public_name}</span>:{' '}
                {messageText(t, item.error)}
              </li>
            ))}
            {[...new Set(incomplete.annotation_failed)].map((modelKey) => (
              <li key={modelKey}>
                <span className='font-mono'>{modelKey}</span>:{' '}
                {t(
                  'Audits were stopped, but the transparency log annotation failed; add it on the log page'
                )}
              </li>
            ))}
          </ul>
        </Dialog>
      )}
    </>
  )
}
