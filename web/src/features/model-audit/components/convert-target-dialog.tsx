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

import { ConfirmDialog } from '@/components/confirm-dialog'

import { updateTarget } from '../api'
import { TARGET_CHANGE_KEYS, useAuditMutation } from '../hooks/use-model-audit'
import { conversionRequest } from '../lib/target-form'

/** A legacy target: keyed by the real model under another public name. */
export type ConvertibleTarget = {
  id: number
  model_key: string
  public_name: string
}

type ConvertTargetDialogProps = {
  target: ConvertibleTarget | null
  onOpenChange: (open: boolean) => void
}

/**
 * "Switch to per-name keying": the target is keyed by its public name and
 * keeps auditing against the baseline of its old key (spec 3.1.8).
 */
export function ConvertTargetDialog(props: ConvertTargetDialogProps) {
  const { t } = useTranslation()
  const mutation = useAuditMutation({
    mutationFn: (target: ConvertibleTarget) =>
      updateTarget(target.id, conversionRequest(target)),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })
  const target = props.target

  return (
    <ConfirmDialog
      open={target != null}
      onOpenChange={props.onOpenChange}
      title={t('Switch to per-name keying')}
      desc={
        target
          ? t(
              'The status, runs and incidents stay under {{key}}. {{name}} starts a new history. Active runs must finish first.',
              { key: target.model_key, name: target.public_name }
            )
          : ''
      }
      isLoading={mutation.isPending}
      handleConfirm={() => {
        if (!target) return
        mutation.mutate(target, { onSuccess: () => props.onOpenChange(false) })
      }}
    />
  )
}
