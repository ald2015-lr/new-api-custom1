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
import { Plus } from 'lucide-react'
import { useEffect, useMemo } from 'react'
import { useFieldArray, useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { DateTimePicker } from '@/components/datetime-picker'
import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { getLocalTimeZoneLabel } from '@/lib/time'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { TopupPromotionOfferFields } from './topup-promotion-offer-fields'
import {
  TOPUP_PROMOTION_LIMITS,
  createTopupPromotionFormSchema,
  newTopupPromotionOffer,
  toTopupPromotionFormValues,
  toTopupPromotionSetting,
  type TopupPromotionFormValues,
  type TopupPromotionSetting,
} from './topup-promotions'

const TOPUP_PROMOTION_FORM_ID = 'topup-promotion-form'

type TopupPromotionDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** The promotion being edited, or null when adding one */
  promotion: TopupPromotionSetting | null
  onSave: (promotion: TopupPromotionSetting) => void
}

export function TopupPromotionDialog(props: TopupPromotionDialogProps) {
  const { t } = useTranslation()
  const isEditMode = props.promotion !== null
  const tokens = useSystemConfigStore(
    (state) => state.config.currency.quotaDisplayType === 'TOKENS'
  )
  const quotaPerUnit = useSystemConfigStore(
    (state) => state.config.currency.quotaPerUnit
  )
  const schema = useMemo(
    () => createTopupPromotionFormSchema({ tokens, quotaPerUnit }),
    [tokens, quotaPerUnit]
  )

  const form = useForm<TopupPromotionFormValues>({
    resolver: zodResolver(schema),
    defaultValues: toTopupPromotionFormValues(null),
  })
  const offers = useFieldArray({ control: form.control, name: 'offers' })

  useEffect(() => {
    if (!props.open) return
    form.reset(toTopupPromotionFormValues(props.promotion))
  }, [form, props.open, props.promotion])

  const handleSubmit = (values: TopupPromotionFormValues) => {
    props.onSave(toTopupPromotionSetting(values, props.promotion?.id ?? ''))
    props.onOpenChange(false)
  }

  const offersError = form.formState.errors.offers?.root?.message

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={isEditMode ? t('Edit promotion') : t('Add promotion')}
      description={t(
        'Amounts use the top-up amount unit. Users get the one offer worth the most to them.'
      )}
      contentClassName='sm:max-w-3xl'
      bodyClassName='space-y-4'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={TOPUP_PROMOTION_FORM_ID}>
            {isEditMode ? t('Update') : t('Add')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id={TOPUP_PROMOTION_FORM_ID}
          onSubmit={form.handleSubmit(handleSubmit)}
          // The schema checks every field and says what is wrong; native
          // range and step checks would block the submit without saying it.
          noValidate
          className='space-y-4'
        >
          <FormField
            control={form.control}
            name='name'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Promotion name')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    maxLength={TOPUP_PROMOTION_LIMITS.nameLength}
                    placeholder={t('e.g. Double 12')}
                  />
                </FormControl>
                <FormDescription>{t('Shown to users')}</FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='enabled'
            render={({ field }) => (
              <FormItem className='flex items-center justify-between gap-4 rounded-lg border p-3'>
                <div className='space-y-0.5'>
                  <FormLabel>{t('Enabled')}</FormLabel>
                  <FormDescription>
                    {t('A disabled promotion is kept but gives no offers.')}
                  </FormDescription>
                </div>
                <FormControl>
                  <Switch
                    checked={field.value}
                    onCheckedChange={field.onChange}
                  />
                </FormControl>
              </FormItem>
            )}
          />

          <div className='grid gap-4 sm:grid-cols-2'>
            <FormField
              control={form.control}
              name='startsAt'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Starts at')}</FormLabel>
                  <FormControl>
                    <DateTimePicker
                      label={t('Starts at')}
                      value={field.value ?? undefined}
                      onChange={(date) => field.onChange(date ?? null)}
                      placeholder={t('No start time')}
                    />
                  </FormControl>
                  <FormDescription>
                    {t('Time zone: {{zone}}', {
                      zone: getLocalTimeZoneLabel(field.value ?? undefined),
                    })}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
            <FormField
              control={form.control}
              name='endsAt'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Ends at')}</FormLabel>
                  <FormControl>
                    <DateTimePicker
                      label={t('Ends at')}
                      value={field.value ?? undefined}
                      onChange={(date) => field.onChange(date ?? null)}
                      placeholder={t('No end time')}
                    />
                  </FormControl>
                  <FormDescription>
                    {t('Time zone: {{zone}}', {
                      zone: getLocalTimeZoneLabel(field.value ?? undefined),
                    })}
                  </FormDescription>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>

          <section aria-label={t('Offers')} className='space-y-3'>
            <div className='flex flex-wrap items-center justify-between gap-2'>
              <h4 className='text-sm font-medium'>{t('Offers')}</h4>
              <Button
                type='button'
                size='sm'
                variant='outline'
                disabled={
                  offers.fields.length >=
                  TOPUP_PROMOTION_LIMITS.offersPerActivity
                }
                onClick={() => offers.append(newTopupPromotionOffer())}
              >
                <Plus data-icon='inline-start' />
                {t('Add offer')}
              </Button>
            </div>
            {offersError && (
              <p className='text-destructive text-sm'>{t(offersError)}</p>
            )}
            {offers.fields.map((offer, index) => (
              <TopupPromotionOfferFields
                key={offer.id}
                control={form.control}
                index={index}
                canRemove={offers.fields.length > 1}
                onRemove={() => offers.remove(index)}
              />
            ))}
          </section>
        </form>
      </Form>
    </Dialog>
  )
}
