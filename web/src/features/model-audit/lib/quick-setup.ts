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
 * id with prices fixes the catalog blockers, prices fix an unknown price,
 * a comparison model with its id and prices fixes a missing one. Missing
 * keys, a missing data key and a provider that does not serve the model
 * need a fix elsewhere.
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
  return (proposal.blockers ?? []).filter((blocker) => {
    if (MODEL_BLOCKERS.has(blocker)) return !modelGiven
    if (blocker === 'price_unknown') {
      return !pricesGiven(edits.priceInput, edits.priceOutput)
    }
    if (blocker === 'discriminator_missing') return !discriminatorGiven
    return true
  })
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
