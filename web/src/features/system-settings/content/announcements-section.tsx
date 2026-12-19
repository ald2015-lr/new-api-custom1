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
import { Megaphone, Plus, Save, Trash2 } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import * as z from 'zod'

import { StaticDataTable } from '@/components/data-table/static/static-data-table'
import { StaticRowActions } from '@/components/data-table/static/static-row-actions'
import { StatusBadge } from '@/components/status-badge'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  DropdownMenuItem,
  DropdownMenuShortcut,
} from '@/components/ui/dropdown-menu'
import { Separator } from '@/components/ui/separator'
import { toIntlLocale } from '@/i18n/languages'
import dayjs from '@/lib/dayjs'
import { formatNumber, formatTimestampRelative } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import { SettingsSwitchField } from '../components/settings-form-layout'
import { useSettingsPageReadOnly } from '../components/settings-page-context'
import { SettingsSection } from '../components/settings-section'
import { useUpdateOption } from '../hooks/use-update-option'
import { NoticePopupSwitch } from '../maintenance/notice-popup-controls'
import { AnnouncementFormDialog } from './announcement-form-dialog'
import { AnnouncementMaxLengthForm } from './announcement-max-length-form'
import {
  AnnouncementPopupBadge,
  PublishAnnouncementDialog,
  type AnnouncementPopupState,
} from './announcement-popup'
import {
  ANNOUNCEMENT_TYPE_OPTIONS,
  assignAnnouncementIds,
  effectiveAnnouncementMaxLength,
  type Announcement,
  type AnnouncementFormValues,
} from './utils'

type AnnouncementsSectionProps = {
  enabled: boolean
  data: string
  /** The saved maximum characters per announcement, as stored. */
  maxLength: number
  popup: AnnouncementPopupState
}

export function AnnouncementsSection(props: AnnouncementsSectionProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  // Without option:write the list's new popup and image actions and the
  // length limit are not offered; the server refuses the writes on its own.
  const readOnly = useSettingsPageReadOnly()
  const updateOption = useUpdateOption()
  const maxLength = effectiveAnnouncementMaxLength(props.maxLength)
  const [announcements, setAnnouncements] = useState<Announcement[]>([])
  const [isEnabled, setIsEnabled] = useState(props.enabled)
  const [hasChanges, setHasChanges] = useState(false)
  const [selectedIds, setSelectedIds] = useState<number[]>([])
  const [showDialog, setShowDialog] = useState(false)
  const [showDeleteDialog, setShowDeleteDialog] = useState(false)
  const [editingAnnouncement, setEditingAnnouncement] =
    useState<Announcement | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<'single' | 'batch'>('single')
  const [publishTarget, setPublishTarget] = useState<Announcement | null>(null)

  const announcementSchema = useMemo(
    () =>
      z.object({
        content: z
          .string()
          .min(1, 'Content is required')
          .max(
            maxLength,
            // FormMessage translates without params, so pass it translated.
            t('Must be {{max}} characters or fewer', {
              max: formatNumber(maxLength, locale),
            })
          ),
        publishDate: z.string().min(1, 'Publish date is required'),
        type: z.enum(['default', 'ongoing', 'success', 'warning', 'error']),
        extra: z
          .string()
          .max(100, 'Extra must be less than 100 characters')
          .optional(),
      }),
    [maxLength, t, locale]
  )

  const form = useForm<AnnouncementFormValues>({
    resolver: zodResolver(announcementSchema),
    defaultValues: {
      content: '',
      publishDate: new Date().toISOString(),
      type: 'default',
      extra: '',
    },
  })

  useEffect(() => {
    try {
      const parsed = JSON.parse(props.data || '[]')
      if (Array.isArray(parsed)) {
        // Same ids the server publishes by; repeated ids are renumbered and
        // left for the next save.
        const { items, renumbered } = assignAnnouncementIds(parsed)
        setAnnouncements(items)
        setHasChanges(renumbered)
      }
    } catch {
      setAnnouncements([])
    }
  }, [props.data])

  useEffect(() => {
    setIsEnabled(props.enabled)
  }, [props.enabled])

  const handleToggleEnabled = async (checked: boolean) => {
    try {
      await updateOption.mutateAsync({
        key: 'console_setting.announcements_enabled',
        value: checked,
      })
      setIsEnabled(checked)
      toast.success(t('Setting saved'))
    } catch (error) {
      handleServerError(error, t('Failed to update setting'))
    }
  }

  const handleAdd = () => {
    setEditingAnnouncement(null)
    form.reset({
      content: '',
      publishDate: new Date().toISOString(),
      type: 'default',
      extra: '',
    })
    setShowDialog(true)
  }

  const handleEdit = (announcement: Announcement) => {
    setEditingAnnouncement(announcement)
    form.reset({
      content: announcement.content,
      publishDate: announcement.publishDate,
      type: announcement.type,
      extra: announcement.extra || '',
    })
    setShowDialog(true)
  }

  const handleDelete = (announcement: Announcement) => {
    setEditingAnnouncement(announcement)
    setDeleteTarget('single')
    setShowDeleteDialog(true)
  }

  const handleBatchDelete = () => {
    if (selectedIds.length === 0) {
      toast.error(t('Please select items to delete'))
      return
    }
    setDeleteTarget('batch')
    setShowDeleteDialog(true)
  }

  const confirmDelete = () => {
    if (deleteTarget === 'single' && editingAnnouncement) {
      setAnnouncements((prev) =>
        prev.filter((item) => item.id !== editingAnnouncement.id)
      )
      setHasChanges(true)
      toast.success(t('Announcement deleted. Click "Save Settings" to apply.'))
    } else if (deleteTarget === 'batch') {
      setAnnouncements((prev) =>
        prev.filter((item) => !selectedIds.includes(item.id))
      )
      setSelectedIds([])
      setHasChanges(true)
      toast.success(
        t('{{count}} announcements deleted. Click "Save Settings" to apply.', {
          count: selectedIds.length,
        })
      )
    }
    setShowDeleteDialog(false)
    setEditingAnnouncement(null)
  }

  const handleSubmitForm = (values: AnnouncementFormValues) => {
    if (editingAnnouncement) {
      setAnnouncements((prev) =>
        prev.map((item) =>
          item.id === editingAnnouncement.id ? { ...item, ...values } : item
        )
      )
      toast.success(t('Announcement updated. Click "Save Settings" to apply.'))
    } else {
      // Above the published announcement's id too: a new announcement under
      // that id would be marked as the one in the popup.
      const newId =
        Math.max(
          ...announcements.map((item) => item.id),
          props.popup.announcementId,
          0
        ) + 1
      setAnnouncements((prev) => [...prev, { id: newId, ...values }])
      toast.success(t('Announcement added. Click "Save Settings" to apply.'))
    }
    setHasChanges(true)
    setShowDialog(false)
  }

  const handleSaveAll = async () => {
    try {
      await updateOption.mutateAsync({
        key: 'console_setting.announcements',
        value: JSON.stringify(announcements),
      })
      setHasChanges(false)
      toast.success(t('Announcements saved successfully'))
    } catch (error) {
      handleServerError(error, t('Failed to save announcements'))
    }
  }

  const toggleSelectAll = (checked: boolean) => {
    setSelectedIds(checked ? announcements.map((item) => item.id) : [])
  }

  const toggleSelectOne = (id: number, checked: boolean) => {
    setSelectedIds((prev) =>
      checked ? [...prev, id] : prev.filter((item) => item !== id)
    )
  }

  const sortedAnnouncements = useMemo(() => {
    return [...announcements].sort((a, b) => {
      return (
        new Date(b.publishDate).getTime() - new Date(a.publishDate).getTime()
      )
    })
  }, [announcements])

  const livePopupId =
    props.popup.source === 'announcement' &&
    props.popup.enabled &&
    props.popup.revision > 0
      ? props.popup.announcementId
      : null

  return (
    <SettingsSection title={t('Announcements')}>
      <div className='space-y-4'>
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div className='flex flex-wrap items-center gap-2'>
            <Button onClick={handleAdd} size='sm'>
              <Plus className='mr-2 h-4 w-4' />
              {t('Add Announcement')}
            </Button>
            <Button
              onClick={handleBatchDelete}
              size='sm'
              variant='destructive'
              disabled={selectedIds.length === 0}
            >
              <Trash2 className='mr-2 h-4 w-4' />
              {t('Delete (')}
              {selectedIds.length})
            </Button>
            <Button
              onClick={handleSaveAll}
              size='sm'
              variant='secondary'
              disabled={!hasChanges || updateOption.isPending}
            >
              <Save className='mr-2 h-4 w-4' />
              {updateOption.isPending ? t('Saving...') : t('Save Settings')}
            </Button>
            {hasChanges ? (
              <span className='text-muted-foreground text-xs'>
                {t(
                  'Save the announcement list before publishing it as a popup'
                )}
              </span>
            ) : null}
          </div>
          <SettingsSwitchField
            checked={isEnabled}
            onCheckedChange={handleToggleEnabled}
            label={t('Enabled')}
            className='py-0'
          />
        </div>

        <StaticDataTable
          data={sortedAnnouncements}
          getRowKey={(announcement) => announcement.id}
          emptyContent={t(
            'No announcements yet. Click "Add Announcement" to create one.'
          )}
          columns={[
            {
              id: 'select',
              header: (
                <Checkbox
                  checked={
                    selectedIds.length === announcements.length &&
                    announcements.length > 0
                  }
                  onCheckedChange={toggleSelectAll}
                />
              ),
              className: 'w-12',
              cell: (announcement) => (
                <Checkbox
                  checked={selectedIds.includes(announcement.id)}
                  onCheckedChange={(checked) =>
                    toggleSelectOne(announcement.id, checked as boolean)
                  }
                />
              ),
            },
            {
              id: 'content',
              header: t('Content'),
              cellClassName: 'max-w-xs',
              cell: (announcement) => (
                <div className='flex min-w-0 flex-col gap-1'>
                  {announcement.id === livePopupId ? (
                    <AnnouncementPopupBadge
                      outdated={announcement.content !== props.popup.content}
                    />
                  ) : null}
                  <span className='truncate'>{announcement.content}</span>
                </div>
              ),
            },
            {
              id: 'publish-date',
              header: t('Publish Date'),
              cell: (announcement) => (
                <div className='flex flex-col gap-1'>
                  <span className='text-sm font-medium'>
                    {formatTimestampRelative(
                      new Date(announcement.publishDate).getTime(),
                      'milliseconds',
                      locale
                    )}
                  </span>
                  <span className='text-muted-foreground text-xs'>
                    {dayjs(announcement.publishDate).format(
                      'YYYY-MM-DD HH:mm:ss'
                    )}
                  </span>
                </div>
              ),
            },
            {
              id: 'type',
              header: t('Type'),
              cell: (announcement) => (
                <StatusBadge
                  label={
                    ANNOUNCEMENT_TYPE_OPTIONS.find(
                      (opt) => opt.value === announcement.type
                    )?.label
                  }
                  variant={
                    ANNOUNCEMENT_TYPE_OPTIONS.find(
                      (opt) => opt.value === announcement.type
                    )?.badgeVariant ?? 'neutral'
                  }
                  copyable={false}
                />
              ),
            },
            {
              id: 'extra',
              header: t('Extra'),
              cellClassName: 'text-muted-foreground max-w-xs truncate',
              cell: (announcement) => announcement.extra || '-',
            },
            {
              id: 'actions',
              header: t('Actions'),
              cell: (announcement) => (
                <StaticRowActions
                  editLabel={t('Edit')}
                  deleteLabel={t('Delete')}
                  menuLabel={t('Open menu')}
                  onEdit={() => handleEdit(announcement)}
                  onDelete={() => handleDelete(announcement)}
                  menuItems={
                    // The server publishes the saved list, so unsaved edits
                    // must be saved first.
                    <DropdownMenuItem
                      onClick={() => setPublishTarget(announcement)}
                      disabled={
                        readOnly ||
                        hasChanges ||
                        typeof announcement.content !== 'string' ||
                        announcement.content.trim() === ''
                      }
                    >
                      {t('Publish as popup')}
                      <DropdownMenuShortcut>
                        <Megaphone size={16} />
                      </DropdownMenuShortcut>
                    </DropdownMenuItem>
                  }
                />
              ),
            },
          ]}
        />

        <Separator />
        <AnnouncementMaxLengthForm maxLength={maxLength} />
        <NoticePopupSwitch
          controlId='announcement-popup-enabled'
          enabled={props.popup.enabled}
          published={props.popup.revision > 0}
        />
      </div>

      <AnnouncementFormDialog
        open={showDialog}
        onOpenChange={setShowDialog}
        form={form}
        editing={editingAnnouncement !== null}
        maxLength={maxLength}
        onSubmit={handleSubmitForm}
      />

      <PublishAnnouncementDialog
        announcement={publishTarget}
        onClose={() => setPublishTarget(null)}
      />

      <AlertDialog open={showDeleteDialog} onOpenChange={setShowDeleteDialog}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('Are you sure?')}</AlertDialogTitle>
            <AlertDialogDescription>
              {deleteTarget === 'single'
                ? t('This announcement will be removed from the list.')
                : t('{{count}} announcements will be removed from the list.', {
                    count: selectedIds.length,
                  })}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t('Cancel')}</AlertDialogCancel>
            <AlertDialogAction variant='destructive' onClick={confirmDelete}>
              {t('Delete')}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </SettingsSection>
  )
}
