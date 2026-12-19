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
import { getRouteApi, useNavigate } from '@tanstack/react-router'
import { type ComponentType, Fragment, Suspense } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import {
  ChunkLoadErrorNotice,
  LazyChunkBoundary,
} from '@/components/lazy-chunk-boundary'
import { LoadingState } from '@/components/loading-state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { lazyWithRetry } from '@/lib/lazy-with-retry'

import { useCanWriteModelAudit } from './hooks/use-can-write-model-audit'
import { useCachedOverview } from './hooks/use-model-audit'
import {
  type ModelAuditSectionId,
  type ModelAuditSectionProps,
  MODEL_AUDIT_DEFAULT_SECTION,
  MODEL_AUDIT_SECTION_IDS,
  MODEL_AUDIT_SECTIONS_META,
} from './section-meta'

const route = getRouteApi('/_authenticated/model-audit/$section')

// Each tab is a chunk of its own: only the open tab's code and queries load
// (spec 7.3).
const SECTION_CONTENT: Record<
  ModelAuditSectionId,
  ComponentType<ModelAuditSectionProps>
> = {
  status: lazyWithRetry(() =>
    import('./components/status-section').then((m) => ({
      default: m.StatusSection,
    }))
  ),
  'quick-checks': lazyWithRetry(() =>
    import('./components/quick-checks-section').then((m) => ({
      default: m.QuickChecksSection,
    }))
  ),
  runs: lazyWithRetry(() =>
    import('./components/runs-section').then((m) => ({
      default: m.RunsSection,
    }))
  ),
  references: lazyWithRetry(() =>
    import('./components/references-section').then((m) => ({
      default: m.ReferencesSection,
    }))
  ),
  keys: lazyWithRetry(() =>
    import('./components/vendor-keys-section').then((m) => ({
      default: m.VendorKeysSection,
    }))
  ),
  setup: lazyWithRetry(() =>
    import('./components/setup-section').then((m) => ({
      default: m.SetupSection,
    }))
  ),
  alarms: lazyWithRetry(() =>
    import('./components/alarms-section').then((m) => ({
      default: m.AlarmsSection,
    }))
  ),
}

/**
 * A dot on the Setup tab while steps are left, read from the overview
 * another tab already loaded (never fetched for the badge).
 */
function SetupBadge() {
  const { t } = useTranslation()
  const overview = useCachedOverview().data
  // The server names no step ('') when every needed step is done.
  if (!overview?.setup?.next_step) return null
  return (
    <>
      <span className='bg-warning size-2 rounded-full' aria-hidden='true' />
      <span className='sr-only'>{t('Steps left')}</span>
    </>
  )
}

export function ModelAudit() {
  const { t } = useTranslation()
  const canWrite = useCanWriteModelAudit()
  const navigate = useNavigate({ from: '/model-audit/$section' })
  const params = route.useParams()
  const section = MODEL_AUDIT_SECTION_IDS.find((id) => id === params.section)
  const activeSection = section ?? MODEL_AUDIT_DEFAULT_SECTION
  const Content = SECTION_CONTENT[activeSection]
  const openSection = (section: ModelAuditSectionId) => {
    void navigate({
      to: '/model-audit/$section',
      params: { section },
      search: (previous) => previous,
    })
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>
        <span className='truncate'>{t('Model audit')}</span>
      </SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='flex flex-col gap-4'>
          {!canWrite && (
            <Alert>
              <AlertDescription>
                {t(
                  'You can view model audits but not change them. Changes need Model audit: Edit.'
                )}
              </AlertDescription>
            </Alert>
          )}
          <Tabs
            value={activeSection}
            onValueChange={(value: string) => {
              void navigate({
                to: '/model-audit/$section',
                params: { section: value },
                search: (previous) => previous,
              })
            }}
          >
            <TabsList className='max-w-full flex-wrap justify-start group-data-horizontal/tabs:h-auto'>
              {MODEL_AUDIT_SECTIONS_META.map((meta, index) => (
                <Fragment key={meta.id}>
                  {meta.deep && !MODEL_AUDIT_SECTIONS_META[index - 1]?.deep && (
                    <span
                      aria-hidden='true'
                      className='text-muted-foreground border-s ps-2 text-xs'
                    >
                      {t('Deep comparison (optional)')}
                    </span>
                  )}
                  <TabsTrigger value={meta.id}>
                    {t(meta.titleKey)}
                    {meta.id === 'setup' && <SetupBadge />}
                  </TabsTrigger>
                </Fragment>
              ))}
            </TabsList>
          </Tabs>
          <LazyChunkBoundary
            key={activeSection}
            fallback={<ChunkLoadErrorNotice />}
          >
            <Suspense fallback={<LoadingState />}>
              <Content onOpenSection={openSection} />
            </Suspense>
          </LazyChunkBoundary>
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
