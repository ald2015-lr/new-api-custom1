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
import type { TFunction } from 'i18next'
import { Gift, Info, Plus } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable, StaticRowActions } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { StatusBadge, type StatusBadgeProps } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  getPromotionOfferLabel,
  getPromotionRangeLabel,
} from '@/features/wallet/lib/promotion'
import { toIntlLocale } from '@/i18n/languages'
import { requireServerSuccess } from '@/lib/server-error-message'
import { formatTimestampWithUtcOffset } from '@/lib/time'

import { getSystemOptions } from '../api'
import { SettingsForm } from '../components/settings-form-layout'
import {
  SettingsPageFormActions,
  useSettingsPageReadOnly,
} from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useResetForm } from '../hooks/use-reset-form'
import { useUpdateOption } from '../hooks/use-update-option'
import { TopupPromotionDialog } from './topup-promotion-dialog'
import {
  TOPUP_PROMOTIONS_KEY,
  TOPUP_PROMOTION_LIMITS,
  getTopupPromotionPhase,
  parseTopupPromotionSettings,
  serializeTopupPromotionSettings,
  type TopupPromotionPhase,
  type TopupPromotionSetting,
} from './topup-promotions'

type TopupPromotionsFormValues = {
  promotions: TopupPromotionSetting[]
}

type TopupPromotionsSectionProps = {
  defaultValues: {
    /** Stored JSON string of `payment_setting.topup_promotions` */
    promotions: string
  }
}

const PHASE_VARIANTS: Record<TopupPromotionPhase, StatusBadgeProps['variant']> =
  {
    not_started: 'info',
    active: 'success',
    ended: 'neutral',
    disabled: 'warning',
  }

function phaseLabel(phase: TopupPromotionPhase, t: TFunction): string {
  switch (phase) {
    case 'not_started':
      return t('Not started')
    case 'active':
      return t('Active', { context: 'promotion' })
    case 'ended':
      return t('Ended')
    default:
      return t('Disabled', { context: 'promotion' })
  }
}

export function TopupPromotionsSection(props: TopupPromotionsSectionProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const queryClient = useQueryClient()
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editingIndex, setEditingIndex] = useState<number | null>(null)
  const [deletingIndex, setDeletingIndex] = useState<number | null>(null)

  const formDefaults = useMemo<TopupPromotionsFormValues>(
    () => ({
      promotions: parseTopupPromotionSettings(props.defaultValues.promotions),
    }),
    [props.defaultValues.promotions]
  )
  const form = useForm<TopupPromotionsFormValues>({
    defaultValues: formDefaults,
  })
  // Picks up option changes made elsewhere. After a save, onSubmit resets the
  // form from the refetched options, which carry the ids the server assigned.
  useResetForm(form, formDefaults)

  const { isDirty, isSubmitting } = form.formState
  const promotions = form.watch('promotions')
  const now = Date.now() / 1000

  const setPromotions = (next: TopupPromotionSetting[]) => {
    form.setValue('promotions', next, { shouldDirty: true })
  }

  const handleSavePromotion = (promotion: TopupPromotionSetting) => {
    if (editingIndex === null) {
      setPromotions([...promotions, promotion])
      return
    }
    setPromotions(
      promotions.map((current, index) =>
        index === editingIndex ? promotion : current
      )
    )
  }

  const handleConfirmDelete = () => {
    setPromotions(promotions.filter((_, index) => index !== deletingIndex))
    setDeletingIndex(null)
  }

  const loadSavedPromotions = async (
    submitted: TopupPromotionsFormValues
  ): Promise<TopupPromotionsFormValues> => {
    try {
      const response = await queryClient.fetchQuery({
        queryKey: ['system-options'],
        queryFn: async () => requireServerSuccess(await getSystemOptions()),
        staleTime: 0,
      })
      const stored = (response.data ?? []).find(
        (option) => option.key === TOPUP_PROMOTIONS_KEY
      )
      return stored
        ? { promotions: parseTopupPromotionSettings(stored.value) }
        : submitted
    } catch {
      // The save itself succeeded; fall back to the submitted values.
      return submitted
    }
  }

  const onSubmit = async (values: TopupPromotionsFormValues) => {
    const value = serializeTopupPromotionSettings(values.promotions)
    if (value === serializeTopupPromotionSettings(formDefaults.promotions)) {
      toast.info(t('No changes to save'))
      return
    }
    try {
      await updateOption.mutateAsync({ key: TOPUP_PROMOTIONS_KEY, value })
    } catch {
      // useUpdateOption already shows the server's reason; keep the edits.
      return
    }
    form.reset(await loadSavedPromotions(values))
  }

  const formatTimeRange = (promotion: TopupPromotionSetting) => {
    // With the browser's UTC offset: the times were entered in its zone.
    const start = formatTimestampWithUtcOffset(promotion.starts_at)
    const end = formatTimestampWithUtcOffset(promotion.ends_at)
    if (promotion.starts_at && promotion.ends_at) {
      return t('{{start}} to {{end}}', { start, end })
    }
    if (promotion.starts_at) return t('From {{time}}', { time: start })
    if (promotion.ends_at) return t('Until {{time}}', { time: end })
    return t('No time limit')
  }

  const deletingName =
    deletingIndex === null ? '' : (promotions[deletingIndex]?.name ?? '')
  const atLimit = promotions.length >= TOPUP_PROMOTION_LIMITS.activities

  return (
    <SettingsSection title={t('Top-up promotions')}>
      <SettingsForm onSubmit={form.handleSubmit(onSubmit)} autoComplete='off'>
        <SettingsPageFormActions
          onSave={form.handleSubmit(onSubmit)}
          isSaving={updateOption.isPending || isSubmitting}
          isSaveDisabled={!isDirty}
          saveLabel='Save promotions'
        />

        <Alert role='note'>
          <Info aria-hidden='true' />
          <AlertDescription>
            <ul className='list-disc space-y-1 pl-4'>
              <li>
                {t(
                  'Amounts use the top-up amount unit, the same as the amount options and amount discounts of the payment gateway.'
                )}
              </li>
              <li>
                {t(
                  'When several offers fit a top-up, including the amount discounts, only the one worth the most to the user applies.'
                )}
              </li>
              <li>
                {t(
                  'Stripe takes bonus offers only, because the server cannot lower what Stripe charges.'
                )}
              </li>
              <li>
                {t(
                  'Editing a promotion keeps who used its once-per-user offers. To run such an offer again for everyone, add a new promotion.'
                )}
              </li>
            </ul>
          </AlertDescription>
        </Alert>

        <div data-settings-form-span='full' className='min-w-0 space-y-3'>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <h4 className='text-sm font-medium'>{t('Promotions')}</h4>
            {!readOnly && (
              <Button
                type='button'
                size='sm'
                disabled={atLimit}
                onClick={() => {
                  setEditingIndex(null)
                  setDialogOpen(true)
                }}
              >
                <Plus data-icon='inline-start' />
                {t('Add promotion')}
              </Button>
            )}
          </div>

          <StaticDataTable
            data={promotions}
            getRowKey={(promotion, index) => promotion.id || `new-${index}`}
            emptyContent={
              <EmptyState
                icon={Gift}
                className='min-h-40'
                title={t('No top-up promotions')}
                description={t(
                  'Add a promotion to give a bonus or a discount on top-ups for a while.'
                )}
              />
            }
            columns={[
              {
                id: 'name',
                header: t('Name'),
                cell: (promotion) => (
                  <span className='font-medium break-words'>
                    {promotion.name}
                  </span>
                ),
              },
              {
                id: 'time',
                header: t('Time'),
                cell: (promotion) => (
                  <span className='text-sm whitespace-nowrap'>
                    {formatTimeRange(promotion)}
                  </span>
                ),
              },
              {
                id: 'status',
                header: t('Status'),
                cell: (promotion) => {
                  const phase = getTopupPromotionPhase(promotion, now)
                  return (
                    <StatusBadge
                      label={phaseLabel(phase, t)}
                      variant={PHASE_VARIANTS[phase]}
                      copyable={false}
                    />
                  )
                },
              },
              {
                id: 'offers',
                header: t('Offers'),
                cell: (promotion) => (
                  <ul className='space-y-0.5 text-sm'>
                    {promotion.offers.map((offer, index) => (
                      <li
                        key={offer.id || `new-${index}`}
                        className='flex flex-wrap items-center gap-x-1.5'
                      >
                        <span>
                          {getPromotionRangeLabel(t, offer, 1, locale)}
                        </span>
                        <span className='text-success font-medium'>
                          {getPromotionOfferLabel(t, offer, 1, locale)}
                        </span>
                        {offer.once_per_user && (
                          <StatusBadge
                            label={t('Once per user')}
                            variant='neutral'
                            copyable={false}
                          />
                        )}
                        {offer.new_users_only && (
                          <StatusBadge
                            label={t('New users only')}
                            variant='info'
                            copyable={false}
                          />
                        )}
                      </li>
                    ))}
                  </ul>
                ),
              },
              ...(readOnly
                ? []
                : [
                    {
                      id: 'actions',
                      header: t('Actions'),
                      className: 'text-right',
                      cellClassName: 'text-right',
                      cell: (
                        _promotion: TopupPromotionSetting,
                        index: number
                      ) => (
                        <StaticRowActions
                          editLabel={t('Edit')}
                          deleteLabel={t('Delete')}
                          menuLabel={t('Open menu')}
                          onEdit={() => {
                            setEditingIndex(index)
                            setDialogOpen(true)
                          }}
                          onDelete={() => setDeletingIndex(index)}
                        />
                      ),
                    },
                  ]),
            ]}
          />
        </div>
      </SettingsForm>

      <TopupPromotionDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        promotion={editingIndex === null ? null : promotions[editingIndex]}
        onSave={handleSavePromotion}
      />

      <ConfirmDialog
        open={deletingIndex !== null}
        onOpenChange={(open) => {
          if (!open) setDeletingIndex(null)
        }}
        title={t('Delete promotion')}
        desc={t(
          'Delete the promotion {{name}}? The change applies after you save. Orders already placed keep their offer.',
          { name: deletingName }
        )}
        confirmText={t('Delete')}
        destructive
        handleConfirm={handleConfirmDelete}
      />
    </SettingsSection>
  )
}
