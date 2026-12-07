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

package judge

import (
	"slices"
	"strings"
)

// L1Vector maps an L1 string id (probe.L1Strings) to the input-token count
// reported for it. A count <= 0 stands for a request whose usage was missing
// or zero; such a sample is invalid and never compared (phase-0 report §4:
// about 7% of truncated responses answer 200 with all-zero usage).
type L1Vector map[string]int

// L1LibraryEntry is the registered L1 vector of one model. Family is its
// tokenizer class id from the model-profile table (phase-0 report §4: L1
// only separates tokenizer classes, the tiers of one family share counts or
// differ by a constant).
type L1LibraryEntry struct {
	ModelKey string   `json:"model_key"`
	Family   string   `json:"family"`
	Vector   L1Vector `json:"vector"`
}

// L1Library holds the L1 vectors of every registered model. ModelKey
// identifies an entry; a later entry with an already seen key is ignored.
type L1Library struct {
	Entries []L1LibraryEntry `json:"entries"`
}

// L1Outcome is the verdict of the tokenizer layer.
type L1Outcome string

const (
	// L1Consistent: every compared count equals the claimed baseline.
	L1Consistent L1Outcome = "consistent"
	// L1HiddenPrompt: every count differs from the claimed baseline by the
	// same Δ ≠ 0, so the tokenizer matches and about Δ tokens were injected.
	L1HiddenPrompt L1Outcome = "hidden_prompt"
	// L1Indistinguishable: the counts differ by a constant Δ ≠ 0 that equals
	// the baseline difference of another model of the claimed model's family,
	// so a hidden prompt and that sibling model cannot be told apart.
	L1Indistinguishable L1Outcome = "indistinguishable"
	// L1Mismatch: the relative counts differ from the claimed baseline, so the
	// tokenizer differs (hard evidence L1_mismatch).
	L1Mismatch L1Outcome = "mismatch"
	// L1MixedRouting: the rounds of one audit disagree on a string, so the
	// requests reached different backends (the audit is REJECT).
	L1MixedRouting L1Outcome = "mixed_routing"
	// L1Inconclusive: no baseline for the claimed model or too few strings
	// with valid counts.
	L1Inconclusive L1Outcome = "inconclusive"
)

// minL1Strings is the number of strings with valid baseline and observed
// counts a verdict needs; with fewer, a constant offset is not informative.
const minL1Strings = 3

// L1Result is the outcome of JudgeL1. Delta is Δ for hidden_prompt and
// indistinguishable (observed minus baseline, may be negative when the
// baseline source adds per-message tokens the audited path does not) and 0
// otherwise. Compatible lists, sorted, the library models whose counts differ
// from the observed ones by a constant (zero included) on every compared
// string: the claimed model for consistent, hidden_prompt and
// indistinguishable, the candidate tokenizers for mismatch. Invalid counts
// the observed samples with a count <= 0, Compared the strings compared with
// the baseline. Detail is a snake_case reason code, followed after ':' by
// the string ids or model keys it refers to.
type L1Result struct {
	Outcome    L1Outcome `json:"outcome"`
	Delta      int       `json:"delta"`
	Compatible []string  `json:"compatible"`
	Invalid    int       `json:"invalid"`
	Compared   int       `json:"compared"`
	Detail     string    `json:"detail"`
}

// JudgeL1 applies the tokenizer rules of spec §7.2 and §9.1 with the
// phase-0 corrections (report §4 and §9 items 9 and 13) to the L1 vectors of
// one audit's rounds:
//
//  1. Counts <= 0 are invalid and dropped before anything is compared.
//  2. Two rounds that report different valid counts for one string →
//     mixed_routing (spec §9.1; rounds may cover different strings).
//  3. No library entry for claimed, or fewer than 3 strings with a valid
//     baseline and a valid observed count → inconclusive.
//  4. All differences d_i = o_i − b_i zero → consistent.
//  5. All d_i equal to one Δ ≠ 0 → indistinguishable when another model of
//     the claimed model's (non-empty) family has exactly the observed counts
//     on every compared string, otherwise hidden_prompt(Δ).
//  6. Otherwise the relative vector o_i − o_j differs from the claimed one →
//     mismatch, with the compatible set computed against every entry.
//
// Only strings present in both the baseline and a round are compared, so
// the caller controls the string set: phase-0 report §4 found that tok_space
// and tok_code measure a source's whitespace rewriting, so they must be
// left out of rounds whose path may reach a different source than the
// baseline's.
func JudgeL1(claimed string, lib L1Library, rounds []L1Vector) L1Result {
	result := L1Result{Outcome: L1Inconclusive, Compatible: []string{}}

	// Phase-0 report §9 item 13: filter invalid samples first, then compare
	// the rounds on the strings each pair of rounds both measured.
	observed := map[string]int{}
	var disagree []string
	for _, round := range rounds {
		for id, count := range round {
			if count <= 0 {
				result.Invalid++
				continue
			}
			prev, seen := observed[id]
			if !seen {
				observed[id] = count
				continue
			}
			if prev != count && !slices.Contains(disagree, id) {
				disagree = append(disagree, id)
			}
		}
	}
	// Spec §9.1: rounds that disagree mean mixed routing.
	if len(disagree) > 0 {
		slices.Sort(disagree)
		result.Outcome = L1MixedRouting
		result.Detail = "rounds_disagree:" + strings.Join(disagree, ",")
		return result
	}

	var entries []L1LibraryEntry
	for _, e := range lib.Entries {
		if !slices.ContainsFunc(entries, func(seen L1LibraryEntry) bool { return seen.ModelKey == e.ModelKey }) {
			entries = append(entries, e)
		}
	}
	baseIndex := slices.IndexFunc(entries, func(e L1LibraryEntry) bool { return e.ModelKey == claimed })
	if baseIndex < 0 {
		result.Detail = "no_baseline"
		return result
	}
	base := entries[baseIndex]

	var compared []string
	for id, b := range base.Vector {
		if _, ok := observed[id]; ok && b > 0 {
			compared = append(compared, id)
		}
	}
	slices.Sort(compared)
	result.Compared = len(compared)
	if len(compared) < minL1Strings {
		result.Detail = "too_few_strings"
		return result
	}

	// Spec §7.2: the compatible set holds the models whose relative vector
	// equals the observed one, i.e. whose counts differ by a constant.
	for _, e := range entries {
		if _, ok := constantOffset(observed, e.Vector, compared); ok {
			result.Compatible = append(result.Compatible, e.ModelKey)
		}
	}
	slices.Sort(result.Compatible)

	delta, constant := constantOffset(observed, base.Vector, compared)
	switch {
	case constant && delta == 0:
		// Spec §7.2: all d_i = 0.
		result.Outcome = L1Consistent
		result.Detail = "zero_offset"
	case constant:
		result.Delta = delta
		// Phase-0 report §4: two tiers of one family can differ by a constant
		// on every string, which the plain constant-offset rule would call a
		// hidden prompt; an offset that equals a sibling's baseline
		// difference is "L1 indistinguishable".
		var siblings []string
		for _, e := range entries {
			if e.ModelKey == claimed || base.Family == "" || e.Family != base.Family {
				continue
			}
			if offset, ok := constantOffset(observed, e.Vector, compared); ok && offset == 0 {
				siblings = append(siblings, e.ModelKey)
			}
		}
		if len(siblings) > 0 {
			slices.Sort(siblings)
			result.Outcome = L1Indistinguishable
			result.Detail = "same_family_vector:" + strings.Join(siblings, ",")
		} else {
			// Spec §7.2: all d_i equal to Δ ≠ 0 → hidden_prompt(Δ).
			result.Outcome = L1HiddenPrompt
			result.Detail = "constant_offset"
		}
	default:
		// Spec §7.2 and §9.1: the relative vector differs, so the claimed
		// model is not in the compatible set and the offset is not constant.
		result.Outcome = L1Mismatch
		result.Detail = "relative_vector_differs"
	}
	return result
}

// constantOffset reports whether observed − vector is the same on every id
// of ids, and that difference. Every id must have a positive count in
// vector; observed holds only valid counts.
func constantOffset(observed map[string]int, vector L1Vector, ids []string) (int, bool) {
	offset := 0
	for i, id := range ids {
		v := vector[id]
		if v <= 0 {
			return 0, false
		}
		d := observed[id] - v
		if i == 0 {
			offset = d
		} else if d != offset {
			return 0, false
		}
	}
	return offset, len(ids) > 0
}

// HardEvidence returns the hard-evidence code of an L1 result, or "" when
// the result is not hard evidence: mismatch is L1_mismatch (spec §4.1,
// §9.1) and mixed_routing makes the audit REJECT as well (spec §9.1).
func (r L1Result) HardEvidence() string {
	switch r.Outcome {
	case L1Mismatch:
		return HardL1Mismatch
	case L1MixedRouting:
		return HardL1MixedRouting
	}
	return ""
}
