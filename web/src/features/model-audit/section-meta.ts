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
import { createSectionMeta } from '@/features/system-settings/utils/section-meta'

/**
 * Ids and titles of the model audit sections, without their components, so
 * the route guards and the sidebar do not pull the page into their chunks.
 */
const MODEL_AUDIT_SECTIONS = [
  { id: 'status', titleKey: 'Overview', deep: false },
  { id: 'quick-checks', titleKey: 'Quick checks', deep: false },
  { id: 'setup', titleKey: 'Setup', deep: false },
  // Only names with deep comparison (optional) need these.
  { id: 'runs', titleKey: 'Runs', deep: true },
  { id: 'references', titleKey: 'References', deep: true },
  { id: 'keys', titleKey: 'Vendor keys', deep: true },
  { id: 'alarms', titleKey: 'Alarms and incidents', deep: true },
] as const

export type ModelAuditSectionId = (typeof MODEL_AUDIT_SECTIONS)[number]['id']

const modelAuditMeta = createSectionMeta<ModelAuditSectionId>({
  sections: MODEL_AUDIT_SECTIONS,
  defaultSection: 'status',
  basePath: '/model-audit',
  urlStyle: 'path',
})

export const MODEL_AUDIT_SECTIONS_META = MODEL_AUDIT_SECTIONS
export const MODEL_AUDIT_SECTION_IDS = modelAuditMeta.sectionIds
export const MODEL_AUDIT_DEFAULT_SECTION = modelAuditMeta.defaultSection

/** Props every section gets: a way to open another section. */
export type ModelAuditSectionProps = {
  onOpenSection?: (section: ModelAuditSectionId) => void
}
