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
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
} from '@/lib/admin-permissions'

import { createSectionMeta } from '../utils/section-meta'

/**
 * Ids and titles of the billing and payment settings sections, without the section
 * components. The route guards and the sidebar import this file instead of
 * section-registry.tsx, so the settings code stays in the settings chunks.
 * Keep it in step with section-registry.tsx (same ids, order and default;
 * checked by ../__tests__/section-meta.test.tsx).
 */
// Quota, prices and rewards are recharge information: a deputy admin (no
// billing:read) sees none of them. The payment gateway and the top-up
// promotions are root's unless root grants payment_gateway to one admin.
const BILLING_READ = {
  resource: ADMIN_PERMISSION_RESOURCES.BILLING,
  action: ADMIN_PERMISSION_ACTIONS.READ,
}
const PAYMENT_GATEWAY_READ = {
  resource: ADMIN_PERMISSION_RESOURCES.PAYMENT_GATEWAY,
  action: ADMIN_PERMISSION_ACTIONS.READ,
}

const BILLING_SECTIONS = [
  {
    id: 'quota',
    titleKey: 'Quota Settings',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'currency',
    titleKey: 'Currency & Display',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'model-pricing',
    titleKey: 'Model Pricing',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'novelai-pricing',
    titleKey: 'NovelAI Pricing',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'group-pricing',
    titleKey: 'Group Pricing',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'group-access',
    titleKey: 'Group Access',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'group-billing',
    titleKey: 'Group Billing',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'payment',
    titleKey: 'Payment Gateway',
    requiredPermission: PAYMENT_GATEWAY_READ,
  },
  {
    id: 'topup-promotions',
    titleKey: 'Top-up promotions',
    requiredPermission: PAYMENT_GATEWAY_READ,
  },
  {
    id: 'checkin',
    titleKey: 'Check-in Rewards',
    requiredPermission: BILLING_READ,
  },
  {
    id: 'empty-refund',
    titleKey: 'Empty Response Refund',
    requiredPermission: BILLING_READ,
  },
] as const

type BillingSectionId = (typeof BILLING_SECTIONS)[number]['id']

const billingMeta = createSectionMeta<BillingSectionId>({
  sections: BILLING_SECTIONS,
  defaultSection: 'quota',
  basePath: '/system-settings/billing',
  urlStyle: 'path',
})

export const BILLING_SECTION_IDS = billingMeta.sectionIds
export const BILLING_DEFAULT_SECTION = billingMeta.defaultSection
export const getBillingSectionNavItems = billingMeta.getSectionNavItems
export const resolveBillingSection = billingMeta.resolveAllowedSection

/** Sections whose options are `payment_setting.*` keys. */
const PAYMENT_GATEWAY_SECTIONS = new Set(['payment', 'topup-promotions'])

/**
 * What saving a billing section needs besides option:write: the payment
 * gateway and the top-up promotions need payment_gateway:write, the other
 * sections billing:write, as the server checks per option key.
 */
export function billingSectionWritePermission(sectionId: string) {
  return {
    resource: PAYMENT_GATEWAY_SECTIONS.has(sectionId)
      ? ADMIN_PERMISSION_RESOURCES.PAYMENT_GATEWAY
      : ADMIN_PERMISSION_RESOURCES.BILLING,
    action: ADMIN_PERMISSION_ACTIONS.WRITE,
  }
}
