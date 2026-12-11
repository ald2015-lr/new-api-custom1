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
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { deleteReference, updateReference } from '../api'
import { REFERENCE_SOURCES, codeLabel } from '../constants'
import {
  REFERENCE_CHANGE_KEYS,
  modelAuditKeys,
  useAuditMutation,
} from '../hooks/use-model-audit'
import { serverRefusal } from '../lib/server-refusal'
import type { Reference } from '../types'

/** The refusals of DELETE /references/:id that name what uses it (spec 4.1). */
const IN_USE_REFUSALS = new Set([
  'Reference {{id}} cannot be deleted: baseline #{{baseline}} is built from it',
  'Reference {{id}} cannot be deleted: run #{{run}} has not finished',
])

type ReferenceDeleteDialogProps = {
  reference: Reference | null
  onOpenChange: (open: boolean) => void
}

/**
 * Deletes a reference. A refusal stays in the dialog with the server's
 * reason; while the reference is in use and enabled, it offers to disable
 * it instead.
 */
export function ReferenceDeleteDialog(props: ReferenceDeleteDialogProps) {
  const { t } = useTranslation()
  const reference = props.reference
  const [refusal, setRefusal] = useState<{
    text: string
    inUse: boolean
  } | null>(null)

  useEffect(() => {
    setRefusal(null)
  }, [reference?.id])

  const remove = useAuditMutation({
    mutationFn: (id: number) => deleteReference(id),
    invalidates: [...REFERENCE_CHANGE_KEYS, modelAuditKeys.baselines],
    successMessage: 'Deleted successfully',
    errorMessage: 'Delete failed',
    toastErrors: false,
  })
  const disable = useAuditMutation({
    mutationFn: (id: number) => updateReference(id, { enabled: false }),
    invalidates: REFERENCE_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const close = () => props.onOpenChange(false)
  const confirmDelete = () => {
    if (!reference) return
    remove.mutate(reference.id, {
      onSuccess: close,
      onError: (error) => {
        const found = serverRefusal(error)
        setRefusal({
          text: found
            ? t(found.key, found.params)
            : getServerErrorMessage(error, t('Delete failed')),
          inUse: found != null && IN_USE_REFUSALS.has(found.key),
        })
      },
    })
  }

  return (
    <ConfirmDialog
      open={reference != null}
      onOpenChange={props.onOpenChange}
      title={t('Delete reference')}
      desc={t(
        'Delete reference {{model}} ({{source}})? Baselines built from it stay in history.',
        {
          model: reference?.model_key ?? '',
          source: codeLabel(t, REFERENCE_SOURCES, reference?.source_type ?? ''),
        }
      )}
      destructive
      confirmText={t('Delete')}
      isLoading={remove.isPending || disable.isPending}
      handleConfirm={confirmDelete}
    >
      {refusal && (
        <Alert variant='destructive'>
          <AlertDescription className='flex flex-wrap items-center gap-2'>
            <span>{refusal.text}</span>
            {refusal.inUse && reference?.enabled && (
              <Button
                type='button'
                size='sm'
                variant='outline'
                disabled={disable.isPending}
                onClick={() =>
                  disable.mutate(reference.id, { onSuccess: close })
                }
              >
                {t('Disable instead')}
              </Button>
            )}
          </AlertDescription>
        </Alert>
      )}
    </ConfirmDialog>
  )
}
