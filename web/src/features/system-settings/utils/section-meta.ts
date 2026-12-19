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
import type { TFunction } from 'i18next'

import {
  type AdminPermissionRequirement,
  hasPermission,
} from '@/lib/admin-permissions'
import type { AuthUser } from '@/stores/auth-store'

/**
 * Id and title of a settings section, without its component.
 */
export type SectionMetaDefinition = {
  id: string
  titleKey: string
  /**
   * Admin permission the section needs beyond option:read, which every
   * System Settings page needs. The section is hidden from the settings
   * sidebar and its URL sends the viewer to another section without it; the
   * server refuses its keys and actions on its own.
   */
  requiredPermission?: AdminPermissionRequirement
}

/**
 * Section metadata configuration
 */
export type SectionMetaConfig<TSectionId extends string> = {
  sections: readonly SectionMetaDefinition[]
  defaultSection: TSectionId
  basePath: string
  /** 'query' = `${basePath}?section=${id}`, 'path' = `${basePath}/${id}` */
  urlStyle?: 'query' | 'path'
}

/**
 * Section ids and sidebar items of a settings page, without its components.
 *
 * Route guards and the sidebar only need these, so each settings page keeps
 * them in a `section-meta.ts` next to its `section-registry.tsx`. Imported
 * from there, the section components stay in the page's own lazy chunk
 * instead of the entry or the layout chunk.
 */
export function createSectionMeta<TSectionId extends string>(
  config: SectionMetaConfig<TSectionId>
) {
  const urlStyle = config.urlStyle ?? 'query'

  const sectionIds = config.sections.map((section) => section.id) as [
    TSectionId,
    ...TSectionId[],
  ]

  /**
   * Get navigation items for sidebar, with an optional badge per section
   */
  function getSectionNavItems(
    t: TFunction,
    badges?: Partial<Record<TSectionId, string>>
  ) {
    return config.sections.map((section) => ({
      title: t(section.titleKey),
      url:
        urlStyle === 'path'
          ? `${config.basePath}/${section.id}`
          : `${config.basePath}?section=${section.id}`,
      badge: badges?.[section.id as TSectionId],
      requiredPermission: section.requiredPermission,
    }))
  }

  /**
   * The section `user` is shown for `sectionId`: that section when the user
   * holds its permission, otherwise the default section or else the first
   * section the user may open, or null when the page has none for the user.
   */
  function resolveAllowedSection(
    sectionId: string,
    user: AuthUser | null | undefined
  ): TSectionId | null {
    const allowed = config.sections
      .filter(
        (section) =>
          section.requiredPermission === undefined ||
          hasPermission(
            user,
            section.requiredPermission.resource,
            section.requiredPermission.action
          )
      )
      .map((section) => section.id as TSectionId)
    if (allowed.includes(sectionId as TSectionId)) {
      return sectionId as TSectionId
    }
    if (allowed.includes(config.defaultSection)) return config.defaultSection
    return allowed[0] ?? null
  }

  return {
    sectionIds,
    defaultSection: config.defaultSection,
    getSectionNavItems,
    resolveAllowedSection,
  }
}
