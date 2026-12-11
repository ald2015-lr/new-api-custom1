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
import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { SettingsSwitchField } from '@/features/system-settings/components/settings-form-layout'
import { useSystemOptions } from '@/features/system-settings/hooks/use-system-options'
import { useUpdateOption } from '@/features/system-settings/hooks/use-update-option'

import { OPTION_KEYS, OVERVIEW_WARNINGS, codeLabel } from '../constants'
import { modelAuditKeys } from '../hooks/use-model-audit'
import type { AdminOverview, AuditTarget } from '../types'
import { BudgetCaps } from './budget-caps'

const SWITCH_ID = 'fp-public-status-switch'

type SettingsCardProps = {
  overview: AdminOverview | undefined
  targets: AuditTarget[]
}

/** Audit and public-log state, the user-page switch and the budget caps. */
export function SettingsCard(props: SettingsCardProps) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const optionsQuery = useSystemOptions()
  const updateOption = useUpdateOption()
  const [confirmOpen, setConfirmOpen] = useState(false)

  const options = optionsQuery.data?.data ?? []
  const publicStatus =
    options.find((option) => option.key === OPTION_KEYS.publicStatus)?.value ===
    'true'
  const auditsOn = props.overview?.enabled === true
  const publicLogOn = props.overview?.public_log_enabled === true
  const relayInPublicLog =
    publicLogOn &&
    props.targets.some((target) => target.enabled && target.relay)

  const savePublicStatus = (value: boolean) => {
    updateOption.mutate(
      { key: OPTION_KEYS.publicStatus, value: value ? 'true' : 'false' },
      {
        onSuccess: () => {
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.overview,
          })
          void queryClient.invalidateQueries({
            queryKey: modelAuditKeys.budget,
          })
        },
        onSettled: () => setConfirmOpen(false),
      }
    )
  }

  return (
    <section className='bg-card space-y-3 rounded-lg border p-4'>
      {/* Until the overview is read the state is unknown, not "off". */}
      {props.overview && (
        <ul className='text-sm'>
          <li>{auditsOn ? t('Model audits: on') : t('Model audits: off')}</li>
          <li>
            {publicLogOn
              ? t('Public transparency log: on')
              : t('Public transparency log: off')}
          </li>
        </ul>
      )}
      {publicLogOn && (
        <p className='text-muted-foreground text-sm'>
          {t(
            'The public log names every audited model and its verdicts, whatever the user page shows.'
          )}
        </p>
      )}
      {relayInPublicLog && (
        <Alert variant='destructive'>
          <AlertDescription>
            {codeLabel(t, OVERVIEW_WARNINGS, 'relay_targets_in_public_log')}
          </AlertDescription>
        </Alert>
      )}
      <SettingsSwitchField
        controlId={SWITCH_ID}
        checked={publicStatus}
        // Until the stored value is read the switch could show "off" for a
        // page that is on, so it stays disabled (also when the read failed).
        disabled={updateOption.isPending || !optionsQuery.data}
        onCheckedChange={(checked) => {
          if (checked) {
            setConfirmOpen(true)
            return
          }
          savePublicStatus(false)
        }}
        label={t('Show the model status page to users')}
        description={t(
          'Users see the page only while model audits are enabled. Root always sees it.'
        )}
      />
      {!auditsOn && props.overview && (
        <p className='text-muted-foreground text-sm'>
          {t('Audits are off: users cannot see the page.')}
        </p>
      )}
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t('Turn on the model status page for users?')}
        desc={t(
          'Signed-in users will see the status of every audited model they can use. Their sidebar shows the entry within a few minutes or after they reload.'
        )}
        isLoading={updateOption.isPending}
        handleConfirm={() => savePublicStatus(true)}
        finalFocus={() => document.querySelector<HTMLElement>(`#${SWITCH_ID}`)}
      />
      <BudgetCaps />
    </section>
  )
}
