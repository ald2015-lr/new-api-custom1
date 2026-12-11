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
import type {
  ApplySetupRequest,
  ProposeResult,
  RegisterRequest,
  RegistrationPlan,
  SetupProposal,
} from '../types'
import { registrationBlockers } from './registration'

/** What root typed into "Enter by hand" for one proposal. */
export type ProposalEdits = {
  upstreamModel: string
  priceInput: number
  priceOutput: number
  discriminatorModelKey: string
  discriminatorUpstream: string
  discriminatorPriceInput: number
  discriminatorPriceOutput: number
}

export const EMPTY_EDITS: ProposalEdits = {
  upstreamModel: '',
  priceInput: 0,
  priceOutput: 0,
  discriminatorModelKey: '',
  discriminatorUpstream: '',
  discriminatorPriceInput: 0,
  discriminatorPriceOutput: 0,
}

/** Blockers that the model id and prices entered by hand resolve. */
const MODEL_BLOCKERS = new Set([
  'catalog_unavailable',
  'model_not_found',
  'model_not_found_on_source',
])

function pricesGiven(input: number, output: number) {
  return input > 0 && output > 0
}

/** Whether a blocker of the proposal has a manual fix ("Enter by hand"). */
export function manuallyFixable(blocker: string) {
  return (
    MODEL_BLOCKERS.has(blocker) ||
    blocker === 'price_unknown' ||
    blocker === 'discriminator_missing'
  )
}

/**
 * The blockers left once the manual fields are taken into account: a model
 * id with prices fixes the catalog blockers; an unknown price is fixed once
 * both the model and its comparison model have a price (known, reused from
 * an existing reference, or typed); a comparison model with its id and
 * prices fixes a missing one. Missing keys, a missing data key and a
 * provider that does not serve the model need a fix elsewhere.
 */
export function proposalBlocked(
  proposal: SetupProposal,
  edits: ProposalEdits
): string[] {
  const modelGiven =
    edits.upstreamModel.trim() !== '' &&
    pricesGiven(edits.priceInput, edits.priceOutput)
  const discriminatorGiven =
    edits.discriminatorModelKey.trim() !== '' &&
    edits.discriminatorUpstream.trim() !== '' &&
    pricesGiven(edits.discriminatorPriceInput, edits.discriminatorPriceOutput)
  const modelPriced =
    proposal.reference.exists ||
    proposal.prices.known ||
    pricesGiven(edits.priceInput, edits.priceOutput)
  const discriminator = proposal.discriminator
  const discriminatorPriced =
    discriminatorGiven ||
    discriminator == null ||
    discriminator.exists ||
    discriminator.prices.known
  return (proposal.blockers ?? []).filter((blocker) => {
    if (MODEL_BLOCKERS.has(blocker)) return !modelGiven
    if (blocker === 'price_unknown') {
      return !(modelPriced && discriminatorPriced)
    }
    if (blocker === 'discriminator_missing') return !discriminatorGiven
    return true
  })
}

/**
 * One propose answer of several (more names than one request takes): the
 * proposals of one model merged (its names joined, the copy with fewer
 * blockers kept), the skipped names joined, the catalog available when any
 * answer had it, the data key usable only when every answer said so.
 */
export function mergeProposeResults(results: ProposeResult[]): ProposeResult {
  if (results.length === 1) return results[0]
  const byModel = new Map<string, SetupProposal>()
  for (const result of results) {
    for (const proposal of result.proposals ?? []) {
      const previous = byModel.get(proposal.model_key)
      if (!previous) {
        byModel.set(proposal.model_key, proposal)
        continue
      }
      const kept =
        (proposal.blockers ?? []).length < (previous.blockers ?? []).length
          ? proposal
          : previous
      byModel.set(proposal.model_key, {
        ...kept,
        names: [...new Set([...previous.names, ...proposal.names])],
        evidence: [
          ...new Set([
            ...(previous.evidence ?? []),
            ...(proposal.evidence ?? []),
          ]),
        ],
      })
    }
  }
  const withCatalog =
    results.find((result) => result.catalog.available) ??
    results.at(-1) ??
    results[0]
  return {
    catalog: withCatalog.catalog,
    data_key_ok: results.every((result) => result.data_key_ok),
    proposals: [...byModel.values()],
    skipped: results.flatMap((result) => result.skipped ?? []),
  }
}

type ApplyOptions = { auditGroup: string; relay: boolean; quickCheck: boolean }

/** The apply request of a proposal, with the manual fields where given. */
export function applyRequestFrom(
  proposal: SetupProposal,
  edits: ProposalEdits,
  options: ApplyOptions
): ApplySetupRequest {
  const manualPrices = pricesGiven(edits.priceInput, edits.priceOutput)
  const discriminator = proposal.discriminator
  const manualDiscriminator = edits.discriminatorModelKey.trim() !== ''
  return {
    model_key: proposal.model_key,
    vendor: proposal.vendor,
    source_type: proposal.source_type,
    upstream_model: edits.upstreamModel.trim() || proposal.upstream_model,
    provider_only: proposal.provider_only ?? [],
    price_input_per_m: manualPrices
      ? edits.priceInput
      : proposal.prices.input_per_m,
    price_output_per_m: manualPrices
      ? edits.priceOutput
      : proposal.prices.output_per_m,
    reasoning: true,
    reference_id: proposal.reference.exists ? proposal.reference.id : 0,
    discriminator: manualDiscriminator
      ? {
          reference_id: 0,
          model_key: edits.discriminatorModelKey.trim(),
          upstream_model: edits.discriminatorUpstream.trim(),
          price_input_per_m: edits.discriminatorPriceInput,
          price_output_per_m: edits.discriminatorPriceOutput,
        }
      : {
          reference_id: discriminator?.exists ? discriminator.reference_id : 0,
          model_key: discriminator?.model_key ?? '',
          upstream_model: discriminator?.upstream_model ?? '',
          price_input_per_m: discriminator?.prices.input_per_m ?? 0,
          price_output_per_m: discriminator?.prices.output_per_m ?? 0,
        },
    names: proposal.names,
    audit_group: options.auditGroup,
    relay: options.relay,
    quick_check: options.quickCheck,
    options: { max_usd: 0, fc_questions: 0 },
  }
}

/** Whether a plan can be started: enough FC batches and within its cap. */
export function planStartable(plan: RegistrationPlan) {
  const blockers = registrationBlockers(plan)
  return !blockers.tooFewFCBatches && !blockers.overCap
}

/** The register request of the confirmed plans; the total is their sum. */
export function registerRequestFrom(
  plans: RegistrationPlan[]
): RegisterRequest {
  return {
    items: plans.map((plan) => ({
      reference_id: plan.reference_id,
      plan_hash: plan.hash,
      options: plan.options,
    })),
    confirm_total_usd: plans.reduce((sum, plan) => sum + plan.cost_usd, 0),
  }
}
