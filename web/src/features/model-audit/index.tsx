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
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'

import { AlarmsSection } from './components/alarms-section'
import { ReferencesSection } from './components/references-section'
import { RunsSection } from './components/runs-section'
import { StatusSection } from './components/status-section'
import {
  type ModelAuditSectionId,
  MODEL_AUDIT_DEFAULT_SECTION,
  MODEL_AUDIT_SECTION_IDS,
  MODEL_AUDIT_SECTIONS_META,
} from './section-meta'

const route = getRouteApi('/_authenticated/model-audit/$section')

const SECTION_CONTENT: Record<ModelAuditSectionId, () => React.JSX.Element> = {
  status: StatusSection,
  runs: RunsSection,
  references: ReferencesSection,
  alarms: AlarmsSection,
}

export function ModelAudit() {
  const { t } = useTranslation()
  const navigate = useNavigate({ from: '/model-audit/$section' })
  const params = route.useParams()
  const section = MODEL_AUDIT_SECTION_IDS.find((id) => id === params.section)
  const activeSection = section ?? MODEL_AUDIT_DEFAULT_SECTION
  const Content = SECTION_CONTENT[activeSection]

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>
        <span className='inline-flex min-w-0 items-center gap-2'>
          <span className='truncate'>{t('Model audit')}</span>
          <Badge variant='outline' className='shrink-0'>
            {t('Root')}
          </Badge>
        </span>
      </SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='flex flex-col gap-4'>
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
              {MODEL_AUDIT_SECTIONS_META.map((meta) => (
                <TabsTrigger key={meta.id} value={meta.id}>
                  {t(meta.titleKey)}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
          <Content />
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
