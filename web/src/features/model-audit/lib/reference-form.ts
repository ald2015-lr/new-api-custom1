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

import { VENDORS } from '../constants'
import type {
  KeySource,
  Reference,
  ReferenceProfile,
  ReferenceRequest,
  VendorKeySource,
} from '../types'
import { controlFree, modelNameValid, utf8Length } from './target-form'

/** Bounds the server applies to a reference (controller/fingerprint.go). */
const MAX_PRICE_PER_M = 10000
const MAX_DISCRIMINATORS = 16
const MAX_UPSTREAM_MODEL_BYTES = 200
/** An API key: 8 to 1024 printable ASCII characters, no space. */
export const API_KEY_PATTERN = /^[\x21-\x7e]{8,1024}$/

const priceSchema = z
  .number('Enter a price above 0 and at most 10,000')
  .gt(0, 'Enter a price above 0 and at most 10,000')
  .max(MAX_PRICE_PER_M, 'Enter a price above 0 and at most 10,000')

/**
 * The vendor key a direct reference of sourceType and vendor uses: the
 * OpenRouter key for any OpenRouter reference, else its vendor's official
 * key.
 */
export function vendorKeySourceOf(
  sourceType: string,
  vendor: string
): VendorKeySource | null {
  if (sourceType === 'openrouter') return 'openrouter'
  if (vendor === 'openai' || vendor === 'anthropic' || vendor === 'google') {
    return vendor
  }
  return null
}

/**
 * Where a reference's key comes from; a server older than key_source is
 * read from has_api_key and channel_id.
 */
export function referenceKeySource(reference: Reference): KeySource {
  if (reference.key_source) return reference.key_source
  if (reference.has_api_key) return 'own'
  if (reference.channel_id > 0) return 'channel'
  return 'none'
}

/**
 * The reference form. When creating, the API key may stay empty if the
 * vendor key of the reference's source is stored (vendorKeySources).
 */
export function referenceFormSchema(
  creating: boolean,
  vendorKeySources: ReadonlySet<string> = new Set()
) {
  return z
    .object({
      modelKey: z
        .string()
        .trim()
        .refine(
          modelNameValid,
          'Enter 1 to 128 bytes without spaces or control characters'
        ),
      sourceType: z.enum(['official', 'openrouter']),
      vendor: z.enum(VENDORS),
      apiKey: z.string().trim(),
      upstreamModel: z
        .string()
        .trim()
        .refine(
          (id) => utf8Length(id) <= MAX_UPSTREAM_MODEL_BYTES && controlFree(id),
          'Enter at most 200 bytes without control characters'
        ),
      reasoning: z.boolean(),
      priceInput: priceSchema,
      priceOutput: priceSchema,
      role: z.enum(['reference', 'discriminator']),
      discriminatorIds: z
        .array(z.string())
        .max(
          MAX_DISCRIMINATORS,
          'A reference can have at most 16 discriminators'
        ),
      enabled: z.boolean(),
      useProfile: z.boolean(),
      paramsProfile: z.string(),
    })
    .superRefine((values, ctx) => {
      const vendorSource = vendorKeySourceOf(values.sourceType, values.vendor)
      const vendorKeyStored =
        vendorSource != null && vendorKeySources.has(vendorSource)
      const keyRequired = (creating && !vendorKeyStored) || values.apiKey !== ''
      if (keyRequired && !API_KEY_PATTERN.test(values.apiKey)) {
        ctx.addIssue({
          code: 'custom',
          path: ['apiKey'],
          message: 'Enter 8 to 1024 printable ASCII characters without spaces',
        })
      }
      if (values.useProfile && parseProfileText(values.paramsProfile) == null) {
        ctx.addIssue({
          code: 'custom',
          path: ['paramsProfile'],
          message: 'Enter a JSON object',
        })
      }
    })
}

export type ReferenceFormValues = z.infer<
  ReturnType<typeof referenceFormSchema>
>

/** The JSON object of a profile editor's text, or null. */
export function parseProfileText(text: string): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(text)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>
    }
  } catch {
    return null
  }
  return null
}

/** Whether a stored profile reasons (DefaultReferenceProfile's table). */
export function profileReasons(profile: ReferenceProfile | null) {
  const effort = profile?.audit?.reasoning_effort ?? ''
  return (
    (effort !== '' && effort !== 'none') ||
    profile?.audit?.thinking === 'adaptive'
  )
}

export type ReferencePrefill = {
  modelKey?: string
  sourceType?: 'official' | 'openrouter'
  vendor?: string
  upstreamModel?: string
  role?: 'reference' | 'discriminator'
}

/** The form values of a stored reference, or of a new one with prefill. */
export function referenceFormValues(
  reference: Reference | null,
  prefill?: ReferencePrefill
): ReferenceFormValues {
  const vendor = VENDORS.find(
    (v) => v === (reference?.vendor ?? prefill?.vendor)
  )
  if (!reference) {
    return {
      modelKey: prefill?.modelKey ?? '',
      sourceType: prefill?.sourceType ?? 'openrouter',
      vendor: vendor ?? 'openai',
      apiKey: '',
      upstreamModel: prefill?.upstreamModel ?? '',
      reasoning: true,
      priceInput: 0,
      priceOutput: 0,
      role: prefill?.role ?? 'reference',
      discriminatorIds: [],
      enabled: true,
      useProfile: false,
      paramsProfile: '',
    }
  }
  return {
    modelKey: reference.model_key,
    sourceType:
      reference.source_type === 'official' ? 'official' : 'openrouter',
    vendor: vendor ?? 'openai',
    apiKey: '',
    upstreamModel: reference.params_profile?.upstream_model ?? '',
    reasoning: profileReasons(reference.params_profile),
    priceInput: reference.price_input_per_m,
    priceOutput: reference.price_output_per_m,
    role: reference.role === 'discriminator' ? 'discriminator' : 'reference',
    discriminatorIds: (reference.discriminator_ids ?? []).map(String),
    enabled: reference.enabled,
    useProfile: false,
    paramsProfile: reference.params_profile
      ? JSON.stringify(reference.params_profile, null, 2)
      : '',
  }
}

/** The create request of the form. */
export function createReferenceRequest(
  values: ReferenceFormValues
): ReferenceRequest {
  const request: ReferenceRequest = {
    model_key: values.modelKey,
    source_type: values.sourceType,
    vendor: values.vendor,
    price_input_per_m: values.priceInput,
    price_output_per_m: values.priceOutput,
    role: values.role,
    discriminator_ids: values.discriminatorIds.map(Number),
    enabled: values.enabled,
  }
  // An empty key uses the vendor key of the source (spec 4.2).
  if (values.apiKey !== '') request.api_key = values.apiKey
  if (values.useProfile) {
    request.params_profile = parseProfileText(values.paramsProfile)
    return request
  }
  request.reasoning = values.reasoning
  if (values.sourceType === 'openrouter' && values.upstreamModel !== '') {
    request.upstream_model = values.upstreamModel
  }
  return request
}

function sameIds(a: string[], b: string[]) {
  return a.length === b.length && a.every((id) => b.includes(id))
}

/**
 * The members of an edit that changed. `reasoning` goes only when its box
 * changed, `upstream_model` only when its field changed, `params_profile`
 * only when the advanced editor is used and its text changed: sending
 * `reasoning` resets the stored profile to the default (spec 6.3), so a
 * non-empty upstream model goes with it, or the reset would drop it.
 */
export function changedReferenceMembers(
  initial: ReferenceFormValues,
  values: ReferenceFormValues
): ReferenceRequest {
  const changes: ReferenceRequest = {}
  if (values.apiKey !== '') changes.api_key = values.apiKey
  if (values.priceInput !== initial.priceInput) {
    changes.price_input_per_m = values.priceInput
  }
  if (values.priceOutput !== initial.priceOutput) {
    changes.price_output_per_m = values.priceOutput
  }
  if (values.role !== initial.role) changes.role = values.role
  if (!sameIds(values.discriminatorIds, initial.discriminatorIds)) {
    changes.discriminator_ids = values.discriminatorIds.map(Number)
  }
  if (values.enabled !== initial.enabled) changes.enabled = values.enabled
  if (values.useProfile) {
    if (values.paramsProfile !== initial.paramsProfile) {
      changes.params_profile = parseProfileText(values.paramsProfile)
    }
    return changes
  }
  if (values.reasoning !== initial.reasoning) {
    changes.reasoning = values.reasoning
  }
  if (
    values.upstreamModel !== initial.upstreamModel ||
    (changes.reasoning !== undefined && values.upstreamModel !== '')
  ) {
    changes.upstream_model = values.upstreamModel
  }
  return changes
}

/** Whether a change moves the profile audits use only after re-registration. */
export function changesProfile(changes: ReferenceRequest) {
  return (
    changes.reasoning !== undefined ||
    changes.upstream_model !== undefined ||
    changes.params_profile !== undefined
  )
}

/**
 * The reference form prefilled from an unmatched upstream id of a site-name
 * suggestion: an OpenRouter-style "vendor/model" id gives an OpenRouter
 * reference keyed by the part after the slash.
 */
export function prefillFromUpstreamId(
  id: string,
  suggestedVendor: string
): ReferencePrefill {
  const slash = id.indexOf('/')
  if (slash > 0) {
    return {
      modelKey: id.slice(slash + 1),
      sourceType: 'openrouter',
      upstreamModel: id,
      vendor: suggestedVendor,
    }
  }
  return { modelKey: id, vendor: suggestedVendor }
}
