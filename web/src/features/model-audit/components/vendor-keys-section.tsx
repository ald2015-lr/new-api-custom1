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
import * as z from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { PasswordInput } from '@/components/password-input'
import { StatusBadge } from '@/components/status-badge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import { checkVendorKey, deleteVendorKey, saveVendorKey } from '../api'
import {
  VENDOR_KEY_CHECKS,
  VENDOR_KEY_LABELS,
  codeLabel,
  codeVariant,
} from '../constants'
import {
  VENDOR_KEY_CHANGE_KEYS,
  useAuditMutation,
  useVendorKeys,
} from '../hooks/use-model-audit'
import { API_KEY_PATTERN } from '../lib/reference-form'
import { DATA_KEY_COMMANDS, DATA_KEY_FIX } from '../lib/setup'
import type { VendorKeySource, VendorKeyView } from '../types'
import { CommandBlock } from './command-block'

const keySchema = z.object({
  apiKey: z
    .string()
    .trim()
    .regex(
      API_KEY_PATTERN,
      'Enter 8 to 1024 printable ASCII characters without spaces'
    ),
})
type KeyValues = z.infer<typeof keySchema>

const KEY_FORM_ID = 'fp-vendor-key-form'

/** The data-key fix text with its commands (spec 9.2). */
export function DataKeyFix() {
  const { t } = useTranslation()
  return (
    <div className='space-y-2'>
      <p>{t(DATA_KEY_FIX)}</p>
      {DATA_KEY_COMMANDS.map((command) => (
        <CommandBlock key={command} command={command} />
      ))}
    </div>
  )
}

/** Enters or replaces one vendor key; the field is never prefilled. */
function VendorKeyDialog(props: {
  source: VendorKeySource | null
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const form = useForm<KeyValues>({
    resolver: zodResolver(keySchema),
    defaultValues: { apiKey: '' },
  })
  const save = useAuditMutation({
    mutationFn: (values: KeyValues) =>
      saveVendorKey(props.source ?? 'openrouter', values.apiKey),
    invalidates: VENDOR_KEY_CHANGE_KEYS,
    successMessage: 'Vendor key saved',
    errorMessage: 'Save failed',
  })
  const resetSave = save.reset
  // Opening or closing drops the typed key from the form and from the
  // finished request, so it does not stay in the page's memory.
  useEffect(() => {
    form.reset({ apiKey: '' })
    resetSave()
  }, [form, resetSave, props.source])
  const label = props.source
    ? codeLabel(t, VENDOR_KEY_LABELS, props.source)
    : ''

  return (
    <Dialog
      open={props.source != null}
      onOpenChange={props.onOpenChange}
      title={label}
      footer={
        <>
          <Button
            type='button'
            variant='outline'
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={KEY_FORM_ID} disabled={save.isPending}>
            {t('Save')}
          </Button>
        </>
      }
    >
      <Form {...form}>
        <form
          id={KEY_FORM_ID}
          noValidate
          onSubmit={(event) => {
            event.stopPropagation()
            void form.handleSubmit((values) =>
              save.mutate(values, {
                onSuccess: () => props.onOpenChange(false),
              })
            )(event)
          }}
        >
          <FormField
            control={form.control}
            name='apiKey'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('API key')}</FormLabel>
                <FormControl>
                  <PasswordInput {...field} autoComplete='off' />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
        </form>
      </Form>
    </Dialog>
  )
}

/**
 * One API key per reference source, stored sealed on the server and never
 * shown again (spec 8.6). Automatic setup and references without a key of
 * their own use these.
 */
export function VendorKeysSection() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const query = useVendorKeys()
  const [editing, setEditing] = useState<VendorKeySource | null>(null)
  const [deleting, setDeleting] = useState<VendorKeyView | null>(null)
  const check = useAuditMutation({
    mutationFn: (source: VendorKeySource) => checkVendorKey(source),
    invalidates: VENDOR_KEY_CHANGE_KEYS,
    successMessage: 'The key works',
    errorMessage: 'The check failed',
    // A refused or unreachable check is stored too: show it in Last check.
    refreshOnError: true,
  })
  const remove = useAuditMutation({
    mutationFn: (source: VendorKeySource) => deleteVendorKey(source),
    invalidates: VENDOR_KEY_CHANGE_KEYS,
    successMessage: 'Vendor key deleted',
    errorMessage: 'Delete failed',
  })

  if (query.isError) {
    return <ErrorState onRetry={() => void query.refetch()} />
  }
  if (!query.data) return <LoadingState />
  const data = query.data
  const dataKeyOk = data.data_key_ok
  const unreadable = data.items.some(
    (item) => item.configured && item.readable === false
  )

  const columns: StaticDataTableColumn<VendorKeyView>[] = [
    {
      id: 'source',
      header: t('Source'),
      cell: (item) => codeLabel(t, VENDOR_KEY_LABELS, item.source),
    },
    {
      id: 'state',
      header: t('Status'),
      cell: (item) =>
        item.configured ? (
          <span className='font-mono'>
            {t('Saved {{hint}}', { hint: item.key_hint })}
          </span>
        ) : (
          <span className='text-muted-foreground'>{t('Not filled in')}</span>
        ),
    },
    {
      id: 'check',
      header: t('Last check'),
      cell: (item) =>
        item.configured ? (
          <div className='flex flex-col items-start gap-0.5'>
            <StatusBadge
              label={codeLabel(t, VENDOR_KEY_CHECKS, item.last_check_status)}
              variant={codeVariant(VENDOR_KEY_CHECKS, item.last_check_status)}
              copyable={false}
            />
            {item.last_check_at > 0 && (
              <span className='text-muted-foreground text-xs'>
                {formatTimestampToDate(item.last_check_at)}
              </span>
            )}
          </div>
        ) : (
          '-'
        ),
    },
    {
      id: 'using',
      header: t('References'),
      cell: (item) =>
        t('{{count}} references use it', {
          count: formatNumber(item.references_using, locale),
        }),
    },
    {
      id: 'actions',
      header: <span className='sr-only'>{t('Actions')}</span>,
      cell: (item) => {
        const label = codeLabel(t, VENDOR_KEY_LABELS, item.source)
        return (
          <div className='flex flex-wrap justify-end gap-1'>
            <Button
              size='sm'
              variant='outline'
              disabled={!dataKeyOk}
              aria-label={`${item.configured ? t('Replace') : t('Fill in')}: ${label}`}
              onClick={() => setEditing(item.source)}
            >
              {item.configured ? t('Replace') : t('Fill in')}
            </Button>
            {item.configured && (
              <>
                <Button
                  size='sm'
                  variant='ghost'
                  disabled={check.isPending}
                  aria-label={`${t('Check')}: ${label}`}
                  onClick={() => check.mutate(item.source)}
                >
                  {t('Check')}
                </Button>
                <Button
                  size='sm'
                  variant='ghost'
                  className='text-destructive'
                  aria-label={`${t('Delete')}: ${label}`}
                  onClick={() => setDeleting(item)}
                >
                  {t('Delete')}
                </Button>
              </>
            )}
          </div>
        )
      },
    },
  ]

  return (
    <div className='space-y-4'>
      <p className='text-muted-foreground text-sm'>
        {t(
          'Keys are stored encrypted on the server and are never shown again. Automatic setup uses these keys.'
        )}
      </p>
      {!dataKeyOk && (
        <Alert variant='destructive'>
          <AlertDescription>
            <DataKeyFix />
          </AlertDescription>
        </Alert>
      )}
      {dataKeyOk && unreadable && (
        <Alert variant='destructive'>
          <AlertDescription className='space-y-2'>
            <p>
              {t(
                'Server {{node}} cannot open the saved keys: FINGERPRINT_DATA_KEY must be exactly the same on every server.',
                { node: data.node }
              )}
            </p>
            <DataKeyFix />
          </AlertDescription>
        </Alert>
      )}
      <StaticDataTable
        columns={columns}
        data={data.items}
        getRowKey={(item) => item.source}
        className='overflow-x-auto'
      />
      <VendorKeyDialog
        source={editing}
        onOpenChange={(open) => {
          if (!open) setEditing(null)
        }}
      />
      <ConfirmDialog
        open={deleting != null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null)
        }}
        title={t('Delete')}
        desc={
          (deleting?.references_using ?? 0) > 0
            ? t(
                'After deleting it, {{count}} references cannot get a key and their registrations and drift checks will fail.',
                { count: formatNumber(deleting?.references_using ?? 0, locale) }
              )
            : t(
                'Delete the saved {{source}} key? Automatic setup cannot use it afterwards.',
                {
                  source: codeLabel(
                    t,
                    VENDOR_KEY_LABELS,
                    deleting?.source ?? ''
                  ),
                }
              )
        }
        destructive
        confirmText={t('Delete')}
        isLoading={remove.isPending}
        handleConfirm={() => {
          if (!deleting) return
          remove.mutate(deleting.source, {
            onSuccess: () => setDeleting(null),
          })
        }}
      />
    </div>
  )
}
