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
import type { UseFormReturn } from 'react-hook-form'
import { useTranslation } from 'react-i18next'

import { JsonCodeEditor } from '@/components/json-code-editor'
import { MultiSelect } from '@/components/multi-select'
import { PasswordInput } from '@/components/password-input'
import { Checkbox } from '@/components/ui/checkbox'
import {
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'

import {
  REFERENCE_ROLES,
  REFERENCE_SOURCES,
  VENDOR_KEY_LABELS,
  VENDOR_NAMES,
  VENDORS,
  codeLabel,
} from '../constants'
import {
  type ReferenceFormValues,
  vendorKeySourceOf,
} from '../lib/reference-form'
import type { Reference } from '../types'
import { NumberInput } from './number-input'

type ReferenceFormFieldsProps = {
  form: UseFormReturn<ReferenceFormValues>
  reference: Reference | null
  /** Other references, offered as discriminators. */
  others: Reference[]
  /** The vendor-key sources whose key is stored. */
  vendorKeySources: ReadonlySet<string>
}

/** Under a field that a saved reference keeps for good. */
function LockedFieldHint() {
  const { t } = useTranslation()
  return (
    <FormDescription>
      {t(
        'Cannot be changed after creation. To change it, delete it and create it again.'
      )}
    </FormDescription>
  )
}

/** The fields of the reference form. */
export function ReferenceFormFields(props: ReferenceFormFieldsProps) {
  const { t } = useTranslation()
  const form = props.form
  const editing = props.reference != null
  const sourceType = form.watch('sourceType')
  const vendor = form.watch('vendor')
  const useProfile = form.watch('useProfile')
  const vendorSource = vendorKeySourceOf(sourceType, vendor)
  const vendorKeyStored =
    vendorSource != null && props.vendorKeySources.has(vendorSource)
  let apiKeyHint = ''
  if (editing && props.reference?.has_api_key) {
    apiKeyHint = t('Leave empty to keep the stored key')
  } else if (vendorKeyStored && vendorSource) {
    apiKeyHint = t('Leave empty to use the {{source}} key from Vendor keys', {
      source: codeLabel(t, VENDOR_KEY_LABELS, vendorSource),
    })
  } else if (editing) {
    apiKeyHint = t('Leave empty to keep the stored key')
  }
  const discriminatorOptions = props.others.map((ref) => ({
    value: String(ref.id),
    label: `${ref.model_key} (${codeLabel(t, REFERENCE_SOURCES, ref.source_type)})`,
  }))

  return (
    <>
      <div className='grid gap-4 sm:grid-cols-3'>
        <FormField
          control={form.control}
          name='modelKey'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Model key')}</FormLabel>
              <FormControl>
                <Input {...field} className='font-mono' disabled={editing} />
              </FormControl>
              {editing && <LockedFieldHint />}
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='sourceType'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Source')}</FormLabel>
              <FormControl>
                <NativeSelect className='w-full' {...field} disabled={editing}>
                  {Object.keys(REFERENCE_SOURCES).map((source) => (
                    <NativeSelectOption key={source} value={source}>
                      {codeLabel(t, REFERENCE_SOURCES, source)}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
              </FormControl>
              {editing && <LockedFieldHint />}
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='vendor'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Vendor')}</FormLabel>
              <FormControl>
                <NativeSelect className='w-full' {...field} disabled={editing}>
                  {VENDORS.map((option) => (
                    <NativeSelectOption key={option} value={option}>
                      {VENDOR_NAMES[option]}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
              </FormControl>
              {editing && <LockedFieldHint />}
            </FormItem>
          )}
        />
      </div>
      <FormField
        control={form.control}
        name='apiKey'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('API key')}</FormLabel>
            <FormControl>
              <PasswordInput {...field} autoComplete='off' />
            </FormControl>
            {apiKeyHint && <FormDescription>{apiKeyHint}</FormDescription>}
            <FormMessage />
          </FormItem>
        )}
      />
      {sourceType === 'openrouter' && (
        <FormField
          control={form.control}
          name='upstreamModel'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('OpenRouter model id')}</FormLabel>
              <FormControl>
                <Input
                  {...field}
                  className='font-mono'
                  placeholder='google/gemini-3.8-flash'
                  disabled={useProfile}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      )}
      <FormField
        control={form.control}
        name='reasoning'
        render={({ field }) => (
          <FormItem className='flex flex-row items-center gap-2'>
            <FormControl>
              <Checkbox
                checked={field.value}
                onCheckedChange={field.onChange}
                disabled={useProfile}
              />
            </FormControl>
            <FormLabel className='font-normal'>
              {t('Reasoning model')}
            </FormLabel>
          </FormItem>
        )}
      />
      <div className='grid gap-4 sm:grid-cols-2'>
        {(
          [
            ['priceInput', 'Input price per million tokens (USD)'],
            ['priceOutput', 'Output price per million tokens (USD)'],
          ] as const
        ).map(([name, labelKey]) => (
          <FormField
            key={name}
            control={form.control}
            name={name}
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t(labelKey)}</FormLabel>
                <FormControl>
                  <NumberInput
                    name={field.name}
                    ref={field.ref}
                    onBlur={field.onBlur}
                    value={field.value}
                    onValueChange={field.onChange}
                    min={0}
                  />
                </FormControl>
                <FormDescription>
                  {t("Use the provider's current list price for this model.")}
                </FormDescription>
                <FormMessage />
              </FormItem>
            )}
          />
        ))}
      </div>
      <div className='grid gap-4 sm:grid-cols-2'>
        <FormField
          control={form.control}
          name='role'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('Role')}</FormLabel>
              <FormControl>
                <NativeSelect className='w-full' {...field}>
                  {Object.keys(REFERENCE_ROLES).map((role) => (
                    <NativeSelectOption key={role} value={role}>
                      {codeLabel(t, REFERENCE_ROLES, role)}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
              </FormControl>
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='enabled'
          render={({ field }) => (
            <FormItem className='flex flex-row items-center justify-between gap-4'>
              <FormLabel>{t('Enabled')}</FormLabel>
              <FormControl>
                <Switch
                  checked={field.value}
                  onCheckedChange={field.onChange}
                />
              </FormControl>
            </FormItem>
          )}
        />
      </div>
      <FormField
        control={form.control}
        name='discriminatorIds'
        render={({ field }) => (
          <FormItem>
            <FormLabel>{t('Discriminators')}</FormLabel>
            <FormControl>
              <MultiSelect
                options={discriminatorOptions}
                selected={field.value}
                onChange={field.onChange}
              />
            </FormControl>
            <FormMessage />
          </FormItem>
        )}
      />
      <FormField
        control={form.control}
        name='useProfile'
        render={({ field }) => (
          <FormItem className='flex flex-row items-center gap-2'>
            <FormControl>
              <Checkbox
                checked={field.value}
                onCheckedChange={field.onChange}
              />
            </FormControl>
            <FormLabel className='font-normal'>
              {t('Parameter profile (advanced)')}
            </FormLabel>
          </FormItem>
        )}
      />
      {useProfile && (
        <FormField
          control={form.control}
          name='paramsProfile'
          render={({ field }) => (
            <FormItem>
              <FormControl>
                <JsonCodeEditor
                  value={field.value}
                  onChange={field.onChange}
                  onBlur={field.onBlur}
                  ariaLabel={t('Parameter profile (advanced)')}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
      )}
    </>
  )
}
