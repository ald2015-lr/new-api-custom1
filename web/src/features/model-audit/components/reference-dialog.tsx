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
import { useEffect, useId, useMemo, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Form } from '@/components/ui/form'

import { createReference, updateReference } from '../api'
import {
  REFERENCE_CHANGE_KEYS,
  useAuditMutation,
  useBaselines,
  useReferences,
  useVendorKeys,
} from '../hooks/use-model-audit'
import {
  type ReferenceFormValues,
  type ReferencePrefill,
  changedReferenceMembers,
  changesProfile,
  createReferenceRequest,
  referenceFormSchema,
  referenceFormValues,
} from '../lib/reference-form'
import type { ApiEnvelope, Reference, ReferenceRequest } from '../types'
import { ReferenceFormFields } from './reference-form-fields'

type ReferenceDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** null to create one. */
  reference: Reference | null
  prefill?: ReferencePrefill
  onSaved?: (reference: Reference) => void
}

/** Create or edit a reference source. */
export function ReferenceDialog(props: ReferenceDialogProps) {
  const { t } = useTranslation()
  const creating = props.reference == null
  // Unique per dialog: a stacked "Create discriminator" dialog is another
  // create dialog, and its Save button must submit its own form.
  const instanceId = useId()
  const formId = `fp-reference-${instanceId}`
  const referencesQuery = useReferences()
  const vendorKeysQuery = useVendorKeys(props.open)
  const vendorKeySources = useMemo(
    () =>
      new Set(
        (vendorKeysQuery.data?.items ?? [])
          .filter((item) => item.configured)
          .map((item) => item.source)
      ),
    [vendorKeysQuery.data]
  )
  const baselinesQuery = useBaselines(props.reference?.model_key ?? null)
  const [discriminatorPrefill, setDiscriminatorPrefill] =
    useState<ReferencePrefill | null>(null)
  const initial = useMemo(
    () => referenceFormValues(props.reference, props.prefill),
    [props.reference, props.prefill]
  )
  const form = useForm<ReferenceFormValues>({
    resolver: zodResolver(referenceFormSchema(creating, vendorKeySources)),
    defaultValues: initial,
  })

  useEffect(() => {
    if (props.open) form.reset(initial)
  }, [form, initial, props.open])

  const save = useAuditMutation({
    mutationFn: (request: ReferenceRequest): Promise<ApiEnvelope<Reference>> =>
      props.reference
        ? updateReference(props.reference.id, request)
        : createReference(request),
    invalidates: REFERENCE_CHANGE_KEYS,
    successMessage: 'Saved successfully',
    errorMessage: 'Save failed',
  })

  const values = form.watch()
  const others = (referencesQuery.data ?? []).filter(
    (ref) => ref.id !== props.reference?.id
  )
  // The model key may have baselines of another reference (another source);
  // only this reference's own baseline keeps its registered profile.
  const hasBaseline = (baselinesQuery.data?.items ?? []).some(
    (baseline) =>
      baseline.reference_id === props.reference?.id &&
      (baseline.status === 'active' || baseline.status === 'stale')
  )
  const profileWarning =
    !creating &&
    hasBaseline &&
    changesProfile(changedReferenceMembers(initial, values))
  const needsDiscriminator =
    values.role === 'reference' && values.discriminatorIds.length === 0
  const geminiBudgetHint =
    values.vendor === 'google' &&
    values.sourceType === 'official' &&
    values.modelKey.startsWith('gemini-2.5')
  const storedProfile = props.reference?.params_profile

  const onSubmit = (submitted: ReferenceFormValues) => {
    const request = props.reference
      ? changedReferenceMembers(initial, submitted)
      : createReferenceRequest(submitted)
    if (props.reference && Object.keys(request).length === 0) {
      props.onOpenChange(false)
      return
    }
    save.mutate(request, {
      onSuccess: (response) => {
        if (response.data) props.onSaved?.(response.data)
        props.onOpenChange(false)
      },
    })
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={creating ? t('Create reference') : t('Edit reference')}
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
          <Button type='submit' form={formId} disabled={save.isPending}>
            {t('Save')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id={formId}
          noValidate
          className='space-y-4'
          onSubmit={(event) => {
            event.stopPropagation()
            void form.handleSubmit(onSubmit)(event)
          }}
        >
          {storedProfile && (
            <dl className='grid gap-1 text-sm sm:grid-cols-[auto_1fr] sm:gap-x-4'>
              <dt className='text-muted-foreground'>{t('Audit effort')}</dt>
              <dd className='font-mono'>
                {storedProfile.audit?.reasoning_effort || '-'}
              </dd>
              <dt className='text-muted-foreground'>{t('Upstream model')}</dt>
              <dd className='font-mono'>
                {storedProfile.upstream_model || '-'}
              </dd>
            </dl>
          )}
          <ReferenceFormFields
            form={form}
            reference={props.reference}
            others={others}
            vendorKeySources={vendorKeySources}
          />
          {needsDiscriminator && (
            <Alert>
              <AlertDescription className='flex flex-wrap items-center gap-2'>
                {t(
                  'Registration needs at least one discriminator: a cheaper model this one could be swapped for.'
                )}
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  onClick={() =>
                    setDiscriminatorPrefill({
                      vendor: values.vendor,
                      sourceType: values.sourceType,
                      role: 'discriminator',
                    })
                  }
                >
                  {t('Create discriminator')}
                </Button>
              </AlertDescription>
            </Alert>
          )}
          {geminiBudgetHint && (
            <Alert>
              <AlertDescription>
                {t(
                  'Gemini 2.5 models take a thinking budget, not a level: use an explicit parameter profile with an empty effort.'
                )}
              </AlertDescription>
            </Alert>
          )}
          {profileWarning && (
            <Alert>
              <AlertDescription>
                {t(
                  'Audits keep using the registered profile until this model is registered again. LINEUP pool and filler generation use the new one.'
                )}
              </AlertDescription>
            </Alert>
          )}
        </form>
      </Form>
      {discriminatorPrefill && (
        <ReferenceDialog
          open
          onOpenChange={(open) => {
            if (!open) setDiscriminatorPrefill(null)
          }}
          reference={null}
          prefill={discriminatorPrefill}
          onSaved={(created) =>
            form.setValue(
              'discriminatorIds',
              [...form.getValues('discriminatorIds'), String(created.id)],
              { shouldDirty: true }
            )
          }
        />
      )}
    </Dialog>
  )
}
