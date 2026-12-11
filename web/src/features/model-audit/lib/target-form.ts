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
import * as z from 'zod'

import { AUDIT_PROTOCOLS } from '../constants'
import type { AuditTarget, AuditTargetRequest } from '../types'
import type { ServerRefusal } from './server-refusal'

/** Bytes of a model name or key, as the server counts them (UTF-8). */
export function utf8Length(text: string) {
  return new TextEncoder().encode(text).length
}

/**
 * The server's model-name rule (controller/fingerprint.go
 * validateFingerprintAuditTarget): 1 to 128 bytes, no space, control
 * character or DEL.
 */
export function modelNameValid(name: string) {
  if (name === '' || utf8Length(name) > 128) return false
  for (const char of name) {
    const code = char.codePointAt(0) ?? 0
    if (code <= 0x20 || code === 0x7f) return false
  }
  return true
}

/** Whether text has no control character (below U+0020, or DEL). */
export function controlFree(text: string) {
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0
    if (code < 0x20 || code === 0x7f) return false
  }
  return true
}

/**
 * Whether name can be sent on the Gemini path (GeminiModelNameValid,
 * service/fingerprint/wire.go): after a "models/" prefix, only letters,
 * digits, dots, hyphens and underscores; the name is a URL path segment.
 */
export function geminiNameValid(name: string) {
  const model = name.startsWith('models/') ? name.slice(7) : name
  return /^[A-Za-z0-9._-]+$/.test(model)
}

const MAX_AUDITS_PER_DAY = 48
const MAX_INTERVAL_DAYS = 30

export const targetFormSchema = z
  .object({
    name: z
      .string()
      .trim()
      .refine(
        modelNameValid,
        'Enter 1 to 128 bytes without spaces or control characters'
      ),
    auditGroup: z
      .string()
      .trim()
      .refine(
        (group) => utf8Length(group) <= 64 && controlFree(group),
        'Enter at most 64 bytes without control characters'
      ),
    baselineModelKey: z
      .string()
      .trim()
      .refine(
        (key) => key === '' || modelNameValid(key),
        'Enter 1 to 128 bytes without spaces or control characters'
      ),
    relay: z.boolean(),
    auditsPerDay: z
      .number('Enter a whole number from 0 to 48')
      .int('Enter a whole number from 0 to 48')
      .min(0, 'Enter a whole number from 0 to 48')
      .max(MAX_AUDITS_PER_DAY, 'Enter a whole number from 0 to 48'),
    auditIntervalDays: z
      .number('Enter a whole number from 0 to 30')
      .int('Enter a whole number from 0 to 30')
      .min(0, 'Enter a whole number from 0 to 30')
      .max(MAX_INTERVAL_DAYS, 'Enter a whole number from 0 to 30'),
    auditProtocol: z.enum(['', ...AUDIT_PROTOCOLS]),
    enabled: z.boolean(),
  })
  .superRefine((values, ctx) => {
    if (values.auditProtocol === 'gemini' && !geminiNameValid(values.name)) {
      ctx.addIssue({
        code: 'custom',
        path: ['auditProtocol'],
        message: 'This name cannot be sent on the Gemini path.',
      })
    }
  })

export type TargetFormValues = z.infer<typeof targetFormSchema>

export const EMPTY_TARGET_FORM: TargetFormValues = {
  name: '',
  auditGroup: '',
  baselineModelKey: '',
  relay: false,
  auditsPerDay: 0,
  auditIntervalDays: 0,
  auditProtocol: '',
  enabled: true,
}

/** The form values of a stored target. */
export function targetFormValues(target: AuditTarget): TargetFormValues {
  const protocol = AUDIT_PROTOCOLS.find((p) => p === target.audit_protocol)
  return {
    name: target.public_name,
    auditGroup: target.audit_group,
    baselineModelKey: target.baseline_model_key,
    relay: target.relay,
    auditsPerDay: target.audits_per_day,
    auditIntervalDays: target.audit_interval_days,
    auditProtocol: protocol ?? '',
    enabled: target.enabled,
  }
}

/** A create request: the site name is both the model key and public name. */
export function createTargetRequest(
  values: TargetFormValues
): AuditTargetRequest {
  return {
    model_key: values.name,
    public_name: values.name,
    baseline_model_key: values.baselineModelKey,
    relay: values.relay,
    audit_group: values.auditGroup,
    audits_per_day: values.auditsPerDay,
    audit_interval_days: values.auditIntervalDays,
    audit_protocol: values.auditProtocol,
    enabled: values.enabled,
  }
}

/**
 * An update request with only the members that changed (PUT keeps the
 * others). It never carries model_key or public_name: re-keying goes
 * through the conversion only.
 */
export function changedTargetMembers(
  target: AuditTarget,
  values: TargetFormValues
): AuditTargetRequest {
  const changes: AuditTargetRequest = {}
  if (values.baselineModelKey !== target.baseline_model_key) {
    changes.baseline_model_key = values.baselineModelKey
  }
  if (values.relay !== target.relay) changes.relay = values.relay
  if (values.auditGroup !== target.audit_group) {
    changes.audit_group = values.auditGroup
  }
  if (values.auditsPerDay !== target.audits_per_day) {
    changes.audits_per_day = values.auditsPerDay
  }
  if (values.auditIntervalDays !== target.audit_interval_days) {
    changes.audit_interval_days = values.auditIntervalDays
  }
  if (values.auditProtocol !== target.audit_protocol) {
    changes.audit_protocol = values.auditProtocol
  }
  if (values.enabled !== target.enabled) changes.enabled = values.enabled
  return changes
}

/** The conversion of a legacy target to per-name keying (spec 3.1.8). */
export function conversionRequest(target: {
  model_key: string
  public_name: string
}): AuditTargetRequest {
  return {
    model_key: target.public_name,
    baseline_model_key: target.model_key,
  }
}

type TargetFormField = keyof TargetFormValues | 'root'

/** The form field a server refusal of a target save belongs to. */
export function targetRefusalField(
  refusal: ServerRefusal,
  values: TargetFormValues
): TargetFormField {
  switch (refusal.key) {
    case 'Model name {{model}} is invalid':
      if (
        values.baselineModelKey !== '' &&
        refusal.params.model === values.baselineModelKey &&
        refusal.params.model !== values.name
      ) {
        return 'baselineModelKey'
      }
      return 'name'
    case 'An audit target already exists for model {{model}}':
    case 'An audit target already uses the public name {{name}}':
    case 'Model {{model}} differs only in case, accents or spacing from the fingerprinted model {{other}}':
      return 'name'
    case 'Model {{model}} has no baseline that can be audited':
      return 'baselineModelKey'
    case 'Model name {{model}} cannot be audited on the Gemini protocol':
      return 'auditProtocol'
    case 'Field {{field}} must be between {{min}} and {{max}}':
      if (refusal.params.field === 'audits_per_day') return 'auditsPerDay'
      if (refusal.params.field === 'audit_interval_days') {
        return 'auditIntervalDays'
      }
      return 'root'
    default:
      return 'root'
  }
}
