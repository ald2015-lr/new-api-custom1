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

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ComboboxInput } from '@/components/ui/combobox-input'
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
import { useDebounce } from '@/hooks/use-debounce'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { createTarget, updateTarget } from '../api'
import {
  TARGET_CHANGE_KEYS,
  useAuditMutation,
  useEnabledModels,
} from '../hooks/use-model-audit'
import {
  type ReferencePrefill,
  prefillFromUpstreamId,
} from '../lib/reference-form'
import { serverRefusal } from '../lib/server-refusal'
import { effectiveBaselineKey } from '../lib/status-rows'
import {
  EMPTY_TARGET_FORM,
  type TargetFormValues,
  changedTargetMembers,
  createTargetRequest,
  targetFormSchema,
  targetFormValues,
  targetRefusalField,
} from '../lib/target-form'
import type { AuditTarget, AuditTargetRequest } from '../types'
import type { ConvertibleTarget } from './convert-target-dialog'
import { ReferenceDialog } from './reference-dialog'
import { SuggestionPanel } from './suggestion-panel'
import { TargetScheduleFields } from './target-schedule-fields'

const TARGET_FORM_ID = 'fp-target-form'

type TargetDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** null to add a site name. */
  target: AuditTarget | null
  onConvert: (target: ConvertibleTarget) => void
}

/** Add a site name, or edit the audit settings of one. */
export function TargetDialog(props: TargetDialogProps) {
  const { t } = useTranslation()
  const creating = props.target == null
  const modelsQuery = useEnabledModels()
  const [referencePrefill, setReferencePrefill] =
    useState<ReferencePrefill | null>(null)
  const form = useForm<TargetFormValues>({
    resolver: zodResolver(targetFormSchema),
    defaultValues: EMPTY_TARGET_FORM,
  })

  useEffect(() => {
    if (!props.open) return
    form.reset(
      props.target ? targetFormValues(props.target) : EMPTY_TARGET_FORM
    )
  }, [form, props.open, props.target])

  const save = useAuditMutation({
    mutationFn: (request: AuditTargetRequest) =>
      props.target
        ? updateTarget(props.target.id, request)
        : createTarget(request),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
    toastErrors: false,
  })

  const name = form.watch('name')
  const group = form.watch('auditGroup')
  const debouncedName = useDebounce(name.trim(), 400)
  const debouncedGroup = useDebounce(group.trim(), 400)

  const onSubmit = async (values: TargetFormValues) => {
    const request = props.target
      ? changedTargetMembers(props.target, values)
      : createTargetRequest(values)
    if (props.target && Object.keys(request).length === 0) {
      props.onOpenChange(false)
      return
    }
    try {
      await save.mutateAsync(request)
      props.onOpenChange(false)
    } catch (error) {
      const refusal = serverRefusal(error)
      const message = getServerErrorMessage(error, t('Save failed'))
      let field = refusal ? targetRefusalField(refusal, values) : 'root'
      // The name is read-only while editing, so its errors go to the form.
      if (props.target && field === 'name') field = 'root'
      form.setError(field, { message })
    }
  }

  const options = (modelsQuery.data?.data ?? []).map((model) => ({
    value: model,
    label: model,
  }))
  const rootError = form.formState.errors.root?.message

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={creating ? t('Add site name') : t('Edit site name')}
      contentClassName='sm:max-w-2xl'
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={TARGET_FORM_ID} disabled={save.isPending}>
            {t('Save')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id={TARGET_FORM_ID}
          noValidate
          className='space-y-4'
          onSubmit={(event) => {
            event.stopPropagation()
            void form.handleSubmit(onSubmit)(event)
          }}
        >
          {rootError && (
            <Alert variant='destructive'>
              <AlertDescription>{rootError}</AlertDescription>
            </Alert>
          )}
          {props.target ? (
            <dl className='grid gap-1 text-sm sm:grid-cols-[auto_1fr] sm:gap-x-4'>
              <dt className='text-muted-foreground'>{t('Site name')}</dt>
              <dd className='font-mono'>{props.target.public_name}</dd>
              <dt className='text-muted-foreground'>{t('Model key')}</dt>
              <dd className='font-mono'>{props.target.model_key}</dd>
              <dt className='text-muted-foreground'>{t('Baseline model')}</dt>
              <dd className='font-mono'>
                {effectiveBaselineKey(props.target)}
              </dd>
            </dl>
          ) : (
            <FormField
              control={form.control}
              name='name'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('Site name')}</FormLabel>
                  <FormControl>
                    <ComboboxInput
                      options={options}
                      value={field.value}
                      onValueChange={field.onChange}
                      allowCustomValue
                      placeholder={t('Select or enter a model')}
                      emptyText={t('No matching models')}
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}
          <FormField
            control={form.control}
            name='auditGroup'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Audit group')}</FormLabel>
                <FormControl>
                  <Input {...field} placeholder='default' />
                </FormControl>
                <FormDescription>
                  {t('Empty means the default group')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
          {creating && (
            <div aria-live='polite'>
              <SuggestionPanel
                name={debouncedName}
                auditGroup={debouncedGroup}
                onUseKey={(key) =>
                  form.setValue('baselineModelKey', key, { shouldDirty: true })
                }
                onCreateReference={(id, vendor) =>
                  setReferencePrefill(prefillFromUpstreamId(id, vendor))
                }
                onConvert={props.onConvert}
              />
            </div>
          )}
          <FormField
            control={form.control}
            name='baselineModelKey'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Baseline model key')}</FormLabel>
                <FormControl>
                  <Input {...field} className='font-mono' />
                </FormControl>
                <FormDescription>
                  {t('Empty means the site name itself')}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
          <TargetScheduleFields form={form} creating={creating} />
        </form>
      </Form>
      <ReferenceDialog
        open={referencePrefill != null}
        onOpenChange={(open) => {
          if (!open) setReferencePrefill(null)
        }}
        reference={null}
        prefill={referencePrefill ?? undefined}
      />
    </Dialog>
  )
}
