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
import { useNavigate, useSearch } from '@tanstack/react-router'
import { useCallback } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'

import { ModelStatusPage } from './components/model-status-page'
import { parseModelStatusSearch } from './lib/search'
import type { ModelStatusSearch } from './types'

/** The model status page; its filters live in the address. */
export function ModelStatus() {
  const { t } = useTranslation()
  const rawSearch = useSearch({ strict: false })
  const navigate = useNavigate()
  const search = parseModelStatusSearch(rawSearch)
  const onSearchChange = useCallback(
    (next: ModelStatusSearch) => {
      void navigate({ to: '.', search: next, replace: true })
    },
    [navigate]
  )

  return (
    <SectionPageLayout fixedContent>
      <SectionPageLayout.Title>{t('Model status')}</SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <ModelStatusPage search={search} onSearchChange={onSearchChange} />
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
