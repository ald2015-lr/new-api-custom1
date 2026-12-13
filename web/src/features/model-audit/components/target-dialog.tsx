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

import { updateTarget } from '../api'
import { TARGET_CHANGE_KEYS, useAuditMutation } from '../hooks/use-model-audit'
import {
  type ReferencePrefill,
  prefillFromUpstreamId,
} from '../lib/reference-form'
import { serverRefusal } from '../lib/server-refusal'
import { effectiveBaselineKey } from '../lib/status-rows'
import {
  type TargetFormValues,
  changedTargetMembers,
  targetFormSchema,
  targetFormValues,
  targetRefusalField,
} from '../lib/target-form'
import type { AuditTarget, AuditTargetRequest } from '../types'
import type { ConvertibleTarget } from './convert-target-dialog'
import { ReferenceDialog } from './reference-dialog'
import { SuggestionPanel } from './suggestion-panel'
import {
  TargetCheckSwitches,
  TargetScheduleFields,
} from './target-schedule-fields'

const TARGET_FORM_ID = 'fp-target-form'

type TargetDialogProps = {
  /** The site name to edit; null while closed. */
  target: AuditTarget | null
  onOpenChange: (open: boolean) => void
  onConvert: (target: ConvertibleTarget) => void
}

/**
 * Edits the audit settings of a site name. Names are added with
 * AddSiteNamesDialog; the site name and model key stay as created.
 */
export function TargetDialog(props: TargetDialogProps) {
  const { t } = useTranslation()
  const target = props.target
  const [referencePrefill, setReferencePrefill] =
    useState<ReferencePrefill | null>(null)
  const form = useForm<TargetFormValues>({
    resolver: zodResolver(targetFormSchema),
    defaultValues: target ? targetFormValues(target) : undefined,
  })

  useEffect(() => {
    if (target) form.reset(targetFormValues(target))
  }, [form, target])

  const save = useAuditMutation({
    mutationFn: (request: AuditTargetRequest) =>
      updateTarget(target?.id ?? 0, request),
    invalidates: TARGET_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
    toastErrors: false,
  })

  const group = form.watch('auditGroup') ?? ''
  const deepOn = form.watch('enabled') === true
  const debouncedGroup = useDebounce(group.trim(), 400)

  const onSubmit = async (values: TargetFormValues) => {
    if (!target) return
    const request = changedTargetMembers(target, values)
    if (Object.keys(request).length === 0) {
      props.onOpenChange(false)
      return
    }
    try {
      await save.mutateAsync(request)
      props.onOpenChange(false)
    } catch (error) {
      const refusal = serverRefusal(error)
      const message = getServerErrorMessage(error, t('Save failed'))
      const field = refusal ? targetRefusalField(refusal, values) : 'root'
      // The name is read-only, so its errors go to the form.
      form.setError(field === 'name' ? 'root' : field, { message })
    }
  }

  const rootError = form.formState.errors.root?.message
  const lockedHint = t(
    'Cannot be changed after creation. To change it, delete it and create it again.'
  )

  return (
    <Dialog
      open={target != null}
      onOpenChange={props.onOpenChange}
      title={t('Edit site name')}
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
      {target && (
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
            {target.pending_enable && (
              <Alert>
                <AlertDescription>
                  {t(
                    'Deep comparison of this name waits for its baseline. When the baseline is ready, start it from the overview.'
                  )}
                </AlertDescription>
              </Alert>
            )}
            <dl className='grid gap-1 text-sm sm:grid-cols-[auto_1fr] sm:gap-x-4'>
              <dt className='text-muted-foreground'>{t('Site name')}</dt>
              <dd className='font-mono'>{target.public_name}</dd>
              <dt className='text-muted-foreground'>{t('Model key')}</dt>
              <dd className='font-mono'>{target.model_key}</dd>
              <dt className='text-muted-foreground'>{t('Baseline model')}</dt>
              <dd className='font-mono'>{effectiveBaselineKey(target)}</dd>
            </dl>
            <p className='text-muted-foreground text-xs'>{lockedHint}</p>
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
            <TargetCheckSwitches form={form} />
            {deepOn && (
              <>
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
                <div aria-live='polite'>
                  <SuggestionPanel
                    name={target.public_name}
                    auditGroup={debouncedGroup}
                    editingTargetId={target.id}
                    onUseKey={(key) =>
                      form.setValue('baselineModelKey', key, {
                        shouldDirty: true,
                      })
                    }
                    onCreateReference={(id, vendor) =>
                      setReferencePrefill(prefillFromUpstreamId(id, vendor))
                    }
                    onConvert={props.onConvert}
                  />
                </div>
                <TargetScheduleFields form={form} />
              </>
            )}
          </form>
        </Form>
      )}
      {referencePrefill && (
        <ReferenceDialog
          open
          onOpenChange={(open) => {
            if (!open) setReferencePrefill(null)
          }}
          reference={null}
          prefill={referencePrefill}
        />
      )}
    </Dialog>
  )
}
