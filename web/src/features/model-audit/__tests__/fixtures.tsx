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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import type { ReactElement } from 'react'
import { vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'

import type {
  AuditTarget,
  Reference,
  RegistrationPlan,
  Run,
  TargetSuggestion,
  VendorKeySource,
  VendorKeyView,
} from '../types'

/** A successful envelope, as common.ApiSuccess answers. */
export function ok<T>(data: T) {
  return { success: true, message: '', data }
}

/** A refused envelope, as common.ApiErrorT answers. */
export function refused(
  key: string,
  params: Record<string, unknown> = {},
  data?: unknown
) {
  return {
    success: false,
    message: key,
    message_key: key,
    message_params: params,
    data,
  }
}

type Handler = (request: {
  params?: unknown
  body?: unknown
}) => unknown | Promise<unknown>
type Routes = Partial<
  Record<'get' | 'post' | 'put' | 'delete', Record<string, Handler>>
>

/**
 * Serves the given routes from the shared API client and throws for any
 * other request, so a test sees every call it did not expect.
 */
export function mockApi(routes: Routes) {
  const answer = (
    method: keyof Routes,
    url: string,
    request: Parameters<Handler>[0]
  ) => {
    const handler = routes[method]?.[url]
    if (!handler) throw new Error(`unexpected ${method.toUpperCase()} ${url}`)
    return Promise.resolve(handler(request)).then((data) => ({ data }))
  }
  return {
    get: vi
      .spyOn(api, 'get')
      .mockImplementation((url, config) =>
        answer('get', url, { params: config?.params })
      ),
    post: vi
      .spyOn(api, 'post')
      .mockImplementation((url, body) => answer('post', url, { body })),
    put: vi
      .spyOn(api, 'put')
      .mockImplementation((url, body) => answer('put', url, { body })),
    delete: vi
      .spyOn(api, 'delete')
      .mockImplementation((url) => answer('delete', url, {})),
  }
}

/** Renders ui with a fresh query client that does not retry. */
export function renderWithClient(ui: ReactElement) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const result = render(
    <QueryClientProvider client={client}>
      <TooltipProvider>{ui}</TooltipProvider>
    </QueryClientProvider>
  )
  return { client, ...result }
}

export const ADMIN = '/api/fingerprints/admin'

export function auditTarget(overrides: Partial<AuditTarget> = {}): AuditTarget {
  return {
    id: 7,
    model_key: '[Build]gemini-3.8-flash',
    public_name: '[Build]gemini-3.8-flash',
    baseline_model_key: 'gemini-3.8-flash',
    relay: false,
    family: '',
    audit_group: '',
    audit_protocol: '',
    audits_per_day: 0,
    audit_interval_days: 0,
    enabled: true,
    created_at: 1765400000,
    updated_at: 1765400000,
    baseline_id: 9,
    baseline_stale: false,
    skip: '',
    ...overrides,
  }
}

export function suggestion(
  overrides: Partial<TargetSuggestion> = {}
): TargetSuggestion {
  return {
    name: '[Build]gemini-3.8-flash',
    stripped_name: 'gemini-3.8-flash',
    served: true,
    auditable: true,
    not_auditable_reason: '',
    gemini_name_valid: false,
    audit_group: 'default',
    audit_account_active: true,
    existing_target: null,
    suggested_vendor: 'google',
    channels: [
      {
        channel_id: 12,
        channel_name: 'ai-studio-a',
        upstream_model: 'gemini-3.8-flash',
        mapping_error: '',
      },
    ],
    suggestions: [
      {
        baseline_model_key: 'gemini-3.8-flash',
        evidence: ['channel_mapping', 'line_tag'],
        channels: 1,
        references: [],
        baseline: {
          id: 9,
          status: 'active',
          fresh: true,
          source_type: 'openrouter',
          protocol: 'openai_chat',
        },
        sharing_targets: 1,
      },
    ],
    unmatched: [],
    ...overrides,
  }
}

export function reference(overrides: Partial<Reference> = {}): Reference {
  return {
    id: 5,
    model_key: 'gemini-3.8-flash',
    source_type: 'openrouter',
    vendor: 'google',
    protocol: 'openai_chat',
    channel_id: 0,
    has_api_key: true,
    params_profile: {
      upstream_model: 'google/gemini-3.8-flash',
      audit: { reasoning_effort: 'low' },
      variant: { reasoning_effort: 'low', temperature: 0.7 },
      limits: {},
    },
    price_input_per_m: 0.3,
    price_output_per_m: 2.5,
    role: 'reference',
    discriminator_ids: [4],
    enabled: true,
    ...overrides,
  }
}

export function plan(
  overrides: Partial<RegistrationPlan> = {}
): RegistrationPlan {
  return {
    reference_id: 5,
    model_key: 'gemini-3.8-flash',
    options: { fc_questions: 16, max_usd: 20 },
    activates: true,
    steps: [
      {
        name: 'l1',
        requests: 20,
        input_tokens: 1000,
        output_tokens: 100,
        cost_usd: 0.5,
      },
      {
        name: 'fc_generation',
        requests: 40,
        input_tokens: 9000,
        output_tokens: 900,
        cost_usd: 4.5,
      },
    ],
    requests: 60,
    input_tokens: 10000,
    output_tokens: 1000,
    cost_usd: 5,
    max_usd: 20,
    hash: 'a'.repeat(64),
    fc_questions_per_batch: 16,
    fc_batches_max: 1,
    ...overrides,
  }
}

export function run(overrides: Partial<Run> = {}): Run {
  return {
    id: 812,
    kind: 'e2e',
    path: 'e2e',
    model_key: '[Build]gemini-3.8-flash',
    reference_id: 0,
    audit_target_id: 7,
    baseline_id: 9,
    trigger_kind: 'scheduled',
    trigger_ref: '',
    created_at: 1765400000,
    scheduled_at: 1765400000,
    started_at: 1765400060,
    finished_at: 1765401000,
    status: 'succeeded',
    result: 'REJECT',
    decision_reason: 'p_audit_below_alpha',
    p_audit: 0.0004,
    error: '',
    cost_estimate: 0.12,
    purity_flags: null,
    attribution: null,
    mix_estimate: null,
    progress: null,
    ...overrides,
  }
}

const VENDOR_KEY_ORDER: VendorKeySource[] = [
  'openrouter',
  'openai',
  'anthropic',
  'google',
]

/**
 * The GET /vendor-keys envelope: the four sources, `configured` ones saved,
 * with `data_key_ok` and the answering node next to `data`.
 */
export function vendorKeysAnswer(
  configured: VendorKeySource[] = [],
  options: {
    dataKeyOk?: boolean
    node?: string
    item?: Partial<VendorKeyView>
  } = {}
) {
  return {
    success: true,
    message: '',
    data: VENDOR_KEY_ORDER.map((source) => {
      const saved = configured.includes(source)
      return {
        source,
        configured: saved,
        key_hint: saved ? '…a1b2' : '',
        updated_at: saved ? 1765400000 : 0,
        last_check_at: 0,
        last_check_status: '',
        references_using: saved ? 3 : 0,
        ...(saved ? { readable: true } : {}),
        ...(saved ? options.item : {}),
      }
    }),
    data_key_ok: options.dataKeyOk ?? true,
    node: options.node ?? 'node-a',
  }
}
