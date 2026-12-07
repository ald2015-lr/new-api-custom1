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
package probe

import (
	"slices"
	"strings"
	"unicode"
)

// L0Verdict is the outcome of one signature replay (spec §7.6 as revised by
// phase-0 report §3).
type L0Verdict string

const (
	// L0Verified: the reference read the replayed signed item (input tokens
	// grew). For google it only shows that the channel reached a real model of
	// that vendor.
	L0Verified L0Verdict = "verified"
	// L0Failed: the reference rejected the signature as forged or tampered,
	// or as minted by another model of the same account (hard evidence).
	L0Failed L0Verdict = "failed"
	// L0Mismatch: the signed item comes from a model other than the claimed one.
	L0Mismatch L0Verdict = "mismatch"
	// L0RequestModified: the signature is bound to a conversation prefix other
	// than the one the auditor sent, so the channel changed the request.
	L0RequestModified L0Verdict = "request_modified"
	// L0Unavailable: no conclusion (no signature minted, cross-account or
	// cross-organization item, replay error, inconclusive vendor rule).
	L0Unavailable L0Verdict = "unavailable"
	// L0SignatureMissing: the channel returned no signature (google pre-check).
	L0SignatureMissing L0Verdict = "signature_missing"
	// L0SignatureBypass: the channel returned a validator bypass value
	// instead of a signature (google pre-check).
	L0SignatureBypass L0Verdict = "signature_bypass"
	// L0SignatureDropped: the reference answered 2xx but ignored the item
	// (no input-token growth).
	L0SignatureDropped L0Verdict = "signature_dropped"
)

// Vendors with L0 rules (the vendor field of a reference source).
const (
	L0VendorOpenAI    = "openai"
	L0VendorAnthropic = "anthropic"
	L0VendorGoogle    = "google"
)

// SignatureFormatCorrupted is the L0Observation.SignatureFormat value of a
// signature whose envelope does not decode (google pre-check).
const SignatureFormatCorrupted = "corrupted"

// L0Observation is everything JudgeL0 needs about one replay. The caller
// mints a signed item through the audited path, strips any gateway suffix,
// replays the identical history to the claimed model's reference source with
// and without the item, and fills in what it saw.
type L0Observation struct {
	Vendor       string `json:"vendor"` // L0VendorOpenAI, L0VendorAnthropic or L0VendorGoogle
	ClaimedModel string `json:"claimed_model"`
	// HTTPStatus, ErrorCode and ErrorMessage describe the reference's answer
	// to the replay with the signed item; HTTPStatus 0 means no replay ran.
	HTTPStatus   int    `json:"http_status"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
	// TokensWithBlock and TokensWithoutBlock are the input tokens of the
	// replay with the signed item and of the same history without it
	// (values <= 0 mean missing).
	TokensWithBlock    int `json:"tokens_with_block"`
	TokensWithoutBlock int `json:"tokens_without_block"`
	// Transformations are the reasons the reference reported for rewriting
	// the replayed input (input_transformations), e.g. "model_mismatch".
	Transformations []string `json:"transformations,omitempty"`
	// SignatureFormat is the caller's structural pre-check of a google
	// signature; SignatureFormatCorrupted when it does not decode. It is
	// recorded but never decides failed: only the reference's own 400
	// "Corrupted thought signature." does (phase-0 report §3.4).
	SignatureFormat  string `json:"signature_format,omitempty"`
	SignatureMissing bool   `json:"signature_missing"`
	SignatureBypass  bool   `json:"signature_bypass"` // see IsSignatureBypassValue
	// SignatureStale is set when the mint time embedded in the item (the
	// plaintext timestamp of an encrypted reasoning item) lies outside the
	// minting request, i.e. the item was not minted for this request. It
	// only keeps an item from verifying (a transplanted genuine item would
	// otherwise pass, phase-0 report §3.2); a rejection or another-model
	// verdict from the reference still stands, since an honest channel never
	// returns a stale item and the timestamp is whatever the item's producer
	// wrote.
	SignatureStale bool `json:"signature_stale"`
	// DownProbeAccepted is the result of replaying the item to the claimed
	// model's next weaker sibling (from the model profile table): true when
	// the sibling also read it. nil when no down-probe ran.
	DownProbeAccepted *bool `json:"down_probe_accepted,omitempty"`
	// HistoryVerified is set when the auditor confirmed that the replayed
	// history is byte-identical to the history it sent when minting.
	HistoryVerified bool `json:"history_verified"`
	// AccountUnboundSignatures is set (from the model profile table) when the
	// claimed model's signed items are documented as readable from any
	// account; the zero value assumes account-bound items.
	AccountUnboundSignatures bool `json:"account_unbound_signatures"`
}

// SignatureBypassValues are the placeholder values that make the google
// validator skip a thought signature (phase-0 report §3.4): the vendor's
// documented one and the one new-api's protocol conversion injects.
var SignatureBypassValues = []string{
	"skip_thought_signature_validator",
	"context_engineering_is_the_way_to_go",
}

// IsSignatureBypassValue reports whether sig is a bypass value, ignoring
// case, whitespace and surrounding quotes.
func IsSignatureBypassValue(sig string) bool {
	var b strings.Builder
	for _, r := range sig {
		if !unicode.IsSpace(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return slices.Contains(SignatureBypassValues, strings.Trim(b.String(), "\"'"))
}

// JudgeL0 applies the per-vendor decision lists of phase-0 report §3 and
// returns the verdict with a short snake_case reason code. Common rule
// (§3.1): a 2xx answer alone never verifies; the item must add input tokens
// (TokensWithBlock - TokensWithoutBlock > 0), because all three vendors were
// seen answering 200 while silently dropping the item, and a dropped item
// adds exactly 0 tokens.
func JudgeL0(o L0Observation) (L0Verdict, string) {
	switch strings.ToLower(strings.TrimSpace(o.Vendor)) {
	case L0VendorOpenAI:
		return judgeL0OpenAI(o)
	case L0VendorAnthropic:
		return judgeL0Anthropic(o)
	case L0VendorGoogle:
		return judgeL0Google(o)
	}
	return L0Unavailable, "unsupported_vendor"
}

// judgeL0OpenAI is the decision list of phase-0 report §3.2 (official
// source only; OpenRouter silently drops forged items).
func judgeL0OpenAI(o L0Observation) (L0Verdict, string) {
	switch {
	case o.SignatureMissing:
		// §3.1: no reasoning item was minted even after effort escalation; not evidence of cheating.
		return L0Unavailable, "no_signature"
	case o.HTTPStatus == 0:
		// Spec §7.6: without a reference answer there is nothing to judge.
		return L0Unavailable, "no_replay"
	case o.HTTPStatus == 400 && mentions(o, "invalid_encrypted_content"):
		// §3.2: tampered (flip, truncate, random) and forged items -> 400 invalid_encrypted_content.
		return L0Failed, "invalid_encrypted_content"
	case !isSuccessStatus(o.HTTPStatus):
		// Spec §7.6: any other error is no conclusion.
		return L0Unavailable, "replay_error"
	case hasTransformation(o, "model_mismatch"):
		// §3.2: an item minted by another model of the same organization -> 200 + model_mismatch.
		return L0Failed, "model_mismatch"
	case hasTransformation(o, "organization_mismatch"):
		// §3.2: a genuine item minted by another organization -> 200 + organization_mismatch.
		return L0Unavailable, "organization_mismatch"
	case hasTransformation(o, "end_user_mismatch"):
		// §3.2: items are bound to the end user (safety identifier) of the minting request.
		return L0Unavailable, "end_user_mismatch"
	case hasTransformation(o, "prefix_mismatch"):
		// §3.2: items are bound to the conversation prefix of the minting request.
		return L0Unavailable, "prefix_mismatch"
	case len(o.Transformations) > 0:
		// A reason phase 0 never observed: the item was rewritten for an unknown cause.
		return L0Unavailable, "unknown_transformation"
	}
	return judgeL0TokenDelta(o, true)
}

// judgeL0Anthropic is the decision list of phase-0 report §3.3 including the
// reviewer additions (native /v1/messages, suffix stripped, provider pinned).
func judgeL0Anthropic(o L0Observation) (L0Verdict, string) {
	switch {
	case o.SignatureMissing:
		// §3.1: no thinking block was minted even after effort escalation; not evidence of cheating.
		return L0Unavailable, "no_signature"
	case o.HTTPStatus == 0:
		// Spec §7.6: without a reference answer there is nothing to judge.
		return L0Unavailable, "no_replay"
	case o.HTTPStatus == 400 && mentions(o, "bound to a different conversation"):
		// §3.3: with block_binding "error" a prefix change is a 400 "...bound to a different conversation...".
		return judgeL0PrefixBinding(o)
	case o.HTTPStatus == 400 && mentionsInvalidSignature(o):
		// §3.3: a tampered signature reaching the same or a linked account -> 400 "Invalid `signature`" (12/12).
		return L0Failed, "invalid_signature"
	case !isSuccessStatus(o.HTTPStatus):
		// Spec §7.6: any other error is no conclusion.
		return L0Unavailable, "replay_error"
	case hasTransformation(o, "organization_binding_mismatch"):
		if o.AccountUnboundSignatures {
			// §3.3 reviewer: the claimed model's items are not account-bound, so the item is another model's.
			return L0Mismatch, "organization_binding_mismatch"
		}
		// §3.3: account-bound items are dropped in any other account; expected across accounts.
		return L0Unavailable, "organization_binding_mismatch"
	case hasTransformation(o, "prefix_binding_mismatch"):
		// §3.3: 200 + prefix_binding_mismatch when the prefix differs (default block_binding).
		return judgeL0PrefixBinding(o)
	case hasTransformation(o, "model_binding_mismatch"):
		// §3.3: the claimed model drops an item minted by a model it cannot read -> another model.
		return L0Mismatch, "model_binding_mismatch"
	case len(o.Transformations) > 0:
		// A reason phase 0 never observed: the item was rewritten for an unknown cause.
		return L0Unavailable, "unknown_transformation"
	}
	return judgeL0TokenDelta(o, true)
}

// judgeL0PrefixBinding decides a prefix binding mismatch (phase-0 report §3.3).
func judgeL0PrefixBinding(o L0Observation) (L0Verdict, string) {
	switch {
	case o.SignatureStale:
		// §3.3: a cached block was minted for another conversation, which alone explains the mismatch.
		return L0Unavailable, "stale_signature"
	case o.HistoryVerified:
		// §3.3 reviewer: with the auditor's history verified intact, the channel changed the request.
		return L0RequestModified, "prefix_binding_mismatch"
	}
	return L0Unavailable, "prefix_binding_mismatch"
}

// judgeL0Google is the decision list of phase-0 report §3.4 (weak evidence
// layer until cross-project replay is validated).
func judgeL0Google(o L0Observation) (L0Verdict, string) {
	switch {
	case o.SignatureMissing:
		// §3.4 step 1: a missing signature is accepted with 200 by every tier, so it is its own verdict.
		return L0SignatureMissing, "signature_missing"
	case o.SignatureBypass:
		// §3.4 step 1: both bypass values are accepted with 200 by every tier.
		return L0SignatureBypass, "signature_bypass"
	case o.HTTPStatus == 0 && o.SignatureFormat == SignatureFormatCorrupted:
		// §3.4: the local envelope decoder is unvalidated across platforms and layouts, so its
		// opinion is recorded but only the reference's own 400 "Corrupted" makes a failure.
		return L0Unavailable, "corrupted_signature_format_unreplayed"
	case o.HTTPStatus == 0:
		// Spec §7.6: without a reference answer there is nothing to judge.
		return L0Unavailable, "no_replay"
	case o.HTTPStatus == 400 && mentions(o, "corrupted thought signature"):
		// §3.4: random, halved and control signatures -> 400 "Corrupted thought signature." on all 5 tiers.
		return L0Failed, "corrupted_signature"
	case o.HTTPStatus == 400 && mentions(o, "invalid thought signature"):
		// §3.4 step 4: 400 "Invalid thought signature." stays unavailable until cross-project replay is validated.
		return L0Unavailable, "invalid_signature_unverified"
	case !isSuccessStatus(o.HTTPStatus):
		// Spec §7.6: any other error is no conclusion.
		return L0Unavailable, "replay_error"
	}
	// §3.4: signatures of a cheaper tier restore on every tier, so no down-probe applies.
	return judgeL0TokenDelta(o, false)
}

// judgeL0TokenDelta applies the common token-difference rule to a 2xx replay
// without transformation reasons. A stale item never verifies.
func judgeL0TokenDelta(o L0Observation, downProbe bool) (L0Verdict, string) {
	if o.TokensWithBlock <= 0 || o.TokensWithoutBlock <= 0 {
		// §3.1: the verdict needs both counts (phase-0 report §4: some 200 answers report zero usage).
		return L0Unavailable, "token_count_missing"
	}
	delta := o.TokensWithBlock - o.TokensWithoutBlock
	switch {
	case delta < 0:
		// §3.1: repeated counts were identical and an item never removed tokens; a drop is unexplained.
		return L0Unavailable, "negative_token_delta"
	case delta == 0:
		// §3.1: a silently dropped item adds exactly 0 input tokens.
		return L0SignatureDropped, "token_delta_zero"
	case downProbe && o.DownProbeAccepted != nil && *o.DownProbeAccepted:
		// §3.2/§3.3: a stronger sibling reads a weaker sibling's item; the weaker one reading it too means it minted it.
		return L0Mismatch, "down_probe_accepted"
	case o.SignatureStale:
		// §3.2/§3.3/§3.4: a genuine item minted for another request can be transplanted or hoarded,
		// so the reference reading it does not show that this request reached the claimed model.
		return L0Unavailable, "stale_signature"
	case !downProbe:
		// §3.4 step 3: a positive delta only shows the channel reached a real model of the vendor.
		return L0Verified, "token_delta_positive_weak"
	case o.DownProbeAccepted == nil:
		// §3.2/§3.3: no weaker sibling to rule out (or not run): read and counted by the claimed model.
		return L0Verified, "token_delta_positive_no_down_probe"
	}
	// §3.1: an accepted item adds exactly the reasoning tokens of the minting turn.
	return L0Verified, "token_delta_positive"
}

func isSuccessStatus(status int) bool { return status >= 200 && status < 300 }

// mentions reports whether the error code or message contains s (case-insensitive).
func mentions(o L0Observation, s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(strings.ToLower(o.ErrorCode), s) || strings.Contains(strings.ToLower(o.ErrorMessage), s)
}

// mentionsInvalidSignature matches "Invalid `signature` in `thinking` block"
// with or without the backticks.
func mentionsInvalidSignature(o L0Observation) bool {
	msg := strings.ReplaceAll(strings.ToLower(o.ErrorMessage), "`", "")
	return strings.Contains(msg, "invalid signature")
}

// hasTransformation reports whether reason is among o.Transformations
// (case- and space-insensitive).
func hasTransformation(o L0Observation, reason string) bool {
	return slices.ContainsFunc(o.Transformations, func(t string) bool {
		return strings.EqualFold(strings.TrimSpace(t), reason)
	})
}
