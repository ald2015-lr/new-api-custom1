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
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"slices"

	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// Layer names of the p-value layers combined by Decide; they equal the
// layer values of the probe batches.
const (
	LayerKBF    = "kbf"
	LayerFC     = "fc"
	LayerLineup = "lineup"
)

// KBF rounds (spec §7.3: every item of a batch is asked once in each of two
// different requests). Only the first round is scored; the answers of both
// rounds feed the substitution-rate estimate (EstimateMix).
const (
	KBFFirstRound  = 1
	KBFSecondRound = 2
)

// KBFObs is one scored KBF answer. Round is KBFFirstRound or
// KBFSecondRound; Valid is the strict parser's verdict (invalid, missing and
// out-of-range answers are all invalid) and Match whether a valid answer
// agrees with the item's reference value under the domain rule. RequestID
// identifies the request that carried the item.
type KBFObs struct {
	ItemID    string `json:"item_id"`
	Round     int    `json:"round"`
	RequestID int    `json:"request_id"`
	Valid     bool   `json:"valid"`
	Match     bool   `json:"match"`
}

// KBFResult is the KBF layer of one audit: N valid first-round answers, K
// of them disagreeing with the reference, Invalid invalid ones,
// InvalidRate = Invalid/(N+Invalid) and P = P(Binomial(N, p0) ≥ K). P is 1
// when it cannot be computed. Reason says why the layer is inconclusive.
type KBFResult struct {
	N            int     `json:"n"`
	K            int     `json:"k"`
	Invalid      int     `json:"invalid"`
	InvalidRate  float64 `json:"invalid_rate"`
	P            float64 `json:"p"`
	Inconclusive bool    `json:"inconclusive"`
	Reason       string  `json:"reason,omitempty"`
}

// KBFP0 returns the honest disagreement bound p0 of spec §7.3 calibration:
// the one-sided Clopper–Pearson upper bound at KBFConf for kSelf
// disagreements among nSelf valid self-answers. It is 1 for nSelf == 0 and
// NaN for invalid counts or an invalid KBFConf, which the caller must
// reject before storing it.
func KBFP0(kSelf, nSelf int, th Thresholds) float64 {
	return stats.ClopperPearsonUpper(kSelf, nSelf, th.KBFConf)
}

// JudgeKBF scores the first KBF round of one audit against p0 (spec §7.3).
// Each item counts once: a later observation of an item already seen in the
// first round is ignored, and the caller records an unanswered item as an
// invalid observation. Rules:
//
//   - invalid answers are left out of N and K and counted in InvalidRate
//     (spec §7.3);
//   - P = P(Binomial(N, p0) ≥ K) (spec §7.3, p_kbf);
//   - the layer is inconclusive when p0 is not a probability, when there is
//     no first-round answer, when InvalidRate exceeds KBFInvalidMax (spec
//     §7.3: above 20%), or when N is below KBFMinValid.
func JudgeKBF(p0 float64, obs []KBFObs, th Thresholds) KBFResult {
	result := KBFResult{P: 1}
	seen := map[string]bool{}
	for _, o := range obs {
		if o.Round != KBFFirstRound || seen[o.ItemID] {
			continue
		}
		seen[o.ItemID] = true
		switch {
		case !o.Valid:
			result.Invalid++
		case o.Match:
			result.N++
		default:
			result.N++
			result.K++
		}
	}
	total := result.N + result.Invalid
	if total > 0 {
		result.InvalidRate = float64(result.Invalid) / float64(total)
	}
	if !validProbability(p0) {
		result.Inconclusive, result.Reason = true, "invalid_p0"
		return result
	}
	result.P = finiteOr(stats.BinomialUpperTail(result.N, result.K, p0), 1)
	switch {
	case total == 0:
		result.Inconclusive, result.Reason = true, "no_answers"
	case result.InvalidRate > th.KBFInvalidMax:
		result.Inconclusive, result.Reason = true, "invalid_rate_exceeded"
	case result.N < th.KBFMinValid:
		result.Inconclusive, result.Reason = true, "too_few_valid"
	}
	return result
}

// Layer returns the KBF layer's input to Decide.
func (r KBFResult) Layer() LayerP {
	return LayerP{Layer: LayerKBF, P: r.P, Valid: !r.Inconclusive}
}

// FCCounts maps an FC question id to the answer counts per category. The
// keys of the inner map are the question's categories and probe.FCOther; a
// key that is not a category of the question is counted as "other".
type FCCounts map[string]map[string]int

// Per-question notes of FCResult.Notes. FCSingleColumn marks a tested
// question left out of the combination; the others say why a question is
// untested.
const (
	// FCSingleColumn: the collapsed table has fewer than two non-empty
	// columns (reference and audit answered within one column, e.g. both
	// always gave the same answer), so p_j = 1: no deviation observed. The
	// question counts toward FCMinQuestions but not in the combination.
	FCSingleColumn = "single_column"
	// FCNegativeCount: a reference or audit count is negative.
	FCNegativeCount = "negative_count"
	// FCNoReference: the reference row is empty.
	FCNoReference = "no_reference"
	// FCTooFewAnswers: fewer than FCMinAuditAnswers audit answers.
	FCTooFewAnswers = "too_few_answers"
	// FCNoPValue: the permutation p-value could not be computed.
	FCNoPValue = "no_p_value"
)

// FCResult is the FC layer of one audit. PerQuestion holds the permutation
// p-value p_j of every tested question, Questions their number and
// Untested, sorted, the questions without information (a negative count, no
// reference answer or fewer than FCMinAuditAnswers audit answers). Notes
// maps a question to why it is untested, or to FCSingleColumn for a tested
// question whose collapsed table has a single non-empty column (p_j = 1);
// other tested questions have no note. SingleColumn is the number of
// questions noted FCSingleColumn and Combined the number of the other
// tested questions, the ones combined into P. P is p_fc, the
// Bonferroni-corrected minimum of Fisher's and the truncated Cauchy
// combination of their p_j (JudgeFC), 1 when Combined is 0.
type FCResult struct {
	PerQuestion  map[string]float64 `json:"per_question"`
	P            float64            `json:"p"`
	Questions    int                `json:"questions"`
	Combined     int                `json:"combined"`
	Untested     []string           `json:"untested"`
	Notes        map[string]string  `json:"notes"`
	SingleColumn int                `json:"single_column"`
	Inconclusive bool               `json:"inconclusive"`
	Reason       string             `json:"reason,omitempty"`
}

// FCPermutationDomain separates the FC permutation streams from every other
// use of an audit seed. The method definition records it, so changing it
// makes a new method version.
const FCPermutationDomain = "fc-permutation-v1|"

// FCPermutationSeed is the seed of the permutation stream of question q in
// an audit with seed: the first 8 bytes, big-endian, of
// SHA-256("fc-permutation-v1|" ‖ seed as 8 big-endian bytes ‖ "|" ‖ q). The
// stream is stats.NewSeededRand of it, so anyone holding the audit seed,
// the revealed batch and the answers can recompute every p_j exactly.
func FCPermutationSeed(seed uint64, questionID string) uint64 {
	h := sha256.New()
	h.Write([]byte(FCPermutationDomain))
	h.Write(binary.BigEndian.AppendUint64(nil, seed))
	h.Write([]byte("|"))
	h.Write([]byte(questionID))
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])
}

// JudgeFC tests the audit's FC answers against the reference fingerprint.
// The questions are the keys of questions, which maps a question id to the
// question as committed in its batch: its categories, most frequent first,
// and its column layout (probe.FCQuestion.Separate, from
// probe.DeriveFCLayout). Rules (they replace the merge rule and asymptotic
// chi-square of spec §9.3, untestable with 10 audit answers per question):
//
//   - per question the reference and audit counts are collapsed into a
//     2×K table with the committed layout: one column for each of the first
//     Separate categories (the most frequent category and every category
//     common enough to be expected in an audit), one "rare known" column for
//     the other categories and one "other" column for every answer outside
//     the categories; columns empty in both rows are dropped. With 10 audit
//     answers, Pearson's X² over all categories is driven by the few answers
//     that land in sparse columns, which makes it blind to a substitute that
//     concentrates on the most frequent answer; the collapsed table keeps
//     "most frequent versus the rest", the common answers and the support
//     outside the categories testable;
//   - p_j is the Monte Carlo permutation p-value of Pearson's X² of the
//     collapsed table, conditional on both margins, with FCPermutations
//     draws (stats.PermutationChiSquare2xC; a permuted table collapses with
//     the same fixed layout), drawn from
//     stats.NewSeededRand(FCPermutationSeed(seed, question)), so the result
//     is reproducible from seed;
//   - a question is untested, and left out of the combination and of
//     FCMinQuestions, only when a count is negative, its reference row is
//     empty or it has fewer than FCMinAuditAnswers audit answers;
//   - a tested question whose collapsed table has fewer than two non-empty
//     columns is noted FCSingleColumn, reported with p_j = 1 (both margins
//     allow that table only, so 1 is its exact permutation p-value) and
//     counted toward FCMinQuestions, but left out of the combination (a
//     further departure from spec §9.3, whose chi-square has no degrees of
//     freedom there). It carries no evidence against the honest hypothesis,
//     and a p_j = 1 term would only dilute the evidence of the others, as
//     the Cochran–Mantel–Haenszel test ignores strata with a degenerate
//     margin. Whether a table has a single column depends only on its
//     column totals, which the permutation test conditions on, so given
//     which questions are combined their p_j stay independent and
//     super-uniform under the honest hypothesis. Counting the question
//     still matters: a reference that always gives one answer is a sharp
//     test, since any audit answer outside that column makes two columns
//     and, against a reference row of hundreds of answers, a small p_j;
//     leaving such questions out of FCMinQuestions would make the layer
//     inconclusive for a model that answers most questions
//     deterministically;
//   - p_fc = min(1, 2·min(p_F, p_C)) over the m combined p_j, the tested
//     questions not noted FCSingleColumn, and 1 when m = 0 (it replaces
//     the Cauchy combination of spec §9.3): p_F = ChiSquareSF(−2·Σ ln p_j,
//     2m) is Fisher's combination (stats.FisherCombine), which accumulates
//     evidence spread thinly over many questions, and p_C the Cauchy
//     combination of the p_j clipped into [CauchyClip, CauchyUpperClip]
//     (stats.CauchyCombineClipped), which is driven by the few questions
//     that differ most. Doubling the smaller one is the Bonferroni
//     correction for looking at both: P(p_fc ≤ α) ≤ P(p_F ≤ α/2) +
//     P(p_C ≤ α/2) whatever the dependence between them. Every question is
//     asked in its own fresh single-turn requests and its reference answers
//     come from separate requests too, so under the honest hypothesis the
//     p_j are independent; a permutation p-value is at least
//     1/(FCPermutations+1) and super-uniform (P(p_j ≤ u) ≤ u), and both
//     combinations are non-decreasing in every p_j, so independent uniform
//     p_j are the worst case. There p_F has size α/2 exactly and p_C a
//     little more (by 1% to 2% of α/2 in simulation), because the upper
//     clip, which keeps a question with p_j near 1 from cancelling the
//     others, lifts its most negative terms; the two often reject together,
//     and the simulated size of p_fc stays below α for 1 to 100 combined
//     questions (at α = 0.01: 0.0050 for 1, 0.0071 for 2, 0.0088 for 8,
//     0.0093 for 16, 0.0099 for 100), so also for a valid layer whose
//     single-column questions leave fewer than FCMinQuestions to combine. A
//     combined question whose columns fit the reference perfectly
//     (p_j = 1) adds nothing to Fisher's sum and lowers the Cauchy mean by
//     at most cot(π(1 − CauchyUpperClip))/m. Decide combines the layers,
//     which may be dependent, with the truncated Cauchy method alone;
//   - the layer is inconclusive below FCMinQuestions tested questions.
//
// The p_j are calibrated only when the layout does not depend on the
// reference counts: registration derives it from separate answers.
func JudgeFC(ref, obs FCCounts, questions map[string]probe.FCQuestion, th Thresholds, seed uint64) FCResult {
	result := FCResult{PerQuestion: map[string]float64{}, P: 1, Untested: []string{}, Notes: map[string]string{}}
	var ps []float64
	for _, q := range slices.Sorted(maps.Keys(questions)) {
		index, width := fcColumnIndex(questions[q])
		refRow, refTotal, refOK := fcRow(ref[q], index, width)
		obsRow, obsTotal, obsOK := fcRow(obs[q], index, width)
		untested := ""
		switch {
		case !refOK || !obsOK:
			untested = FCNegativeCount
		case refTotal == 0:
			untested = FCNoReference
		case obsTotal < max(th.FCMinAuditAnswers, 1):
			untested = FCTooFewAnswers
		}
		var chi stats.ChiSquareResult
		if untested == "" {
			// With both rows non-empty and fewer than two non-empty columns
			// this returns P = 1 and DF = 0 without drawing.
			rng := stats.NewSeededRand(FCPermutationSeed(seed, q))
			chi = stats.PermutationChiSquare2xC(refRow, obsRow, th.FCPermutations, rng)
			if !validProbability(chi.P) {
				untested = FCNoPValue
			}
		}
		if untested != "" {
			result.Untested = append(result.Untested, q)
			result.Notes[q] = untested
			continue
		}
		result.PerQuestion[q] = chi.P
		if chi.DF == 0 {
			result.Notes[q] = FCSingleColumn
			result.SingleColumn++
			continue
		}
		ps = append(ps, chi.P)
	}
	result.Questions = len(result.PerQuestion)
	result.Combined = len(ps)
	if len(ps) > 0 {
		fisher := stats.FisherCombine(ps)
		cauchy := stats.CauchyCombineClipped(ps, th.CauchyClip, th.CauchyUpperClip)
		if !validProbability(fisher) || !validProbability(cauchy) {
			result.Inconclusive, result.Reason = true, "combination_failed"
			return result
		}
		result.P = min(1, 2*min(fisher, cauchy))
	}
	if result.Questions < th.FCMinQuestions {
		result.Inconclusive, result.Reason = true, "too_few_questions"
	}
	return result
}

// Layer returns the FC layer's input to Decide.
func (r FCResult) Layer() LayerP {
	return LayerP{Layer: LayerFC, P: r.P, Valid: !r.Inconclusive}
}

// AttributeFC returns the posterior over the library models of having
// produced the audit's FC answers (spec §9.3 attribution): per model the
// multinomial log-likelihood of the observed counts under the model's
// reference counts with Laplace smoothing alpha (spec: α = 1), both
// collapsed with the question's committed layout as in JudgeFC, summed over
// the questions, then a softmax over the models (a uniform prior). Only the
// questions with at least one observed answer and a non-empty reference
// row for every model are used, so all models are compared on the same
// answers. A question whose audit answers all fall in one column is used
// like any other, although JudgeFC leaves it out of its combination when
// the reference's answers fall in that column too: across models it still
// favours those whose reference answers concentrate in that column. The
// result is empty when no question is usable, when a count is negative, or
// when alpha is not a finite non-negative number.
func AttributeFC(library map[string]FCCounts, obs FCCounts, questions map[string]probe.FCQuestion, alpha float64) map[string]float64 {
	posterior := map[string]float64{}
	models := slices.Sorted(maps.Keys(library))
	if len(models) == 0 {
		return posterior
	}
	logLik := make([]float64, len(models))
	used := 0
	for _, q := range slices.Sorted(maps.Keys(questions)) {
		index, width := fcColumnIndex(questions[q])
		obsRow, obsTotal, ok := fcRow(obs[q], index, width)
		if !ok {
			return posterior
		}
		if obsTotal == 0 {
			continue
		}
		rows := make([][]int, len(models))
		usable := true
		for i, m := range models {
			row, total, ok := fcRow(library[m][q], index, width)
			if !ok {
				return posterior
			}
			usable = usable && total > 0
			rows[i] = row
		}
		if !usable {
			continue
		}
		for i := range models {
			logLik[i] += stats.MultinomialLogLik(obsRow, rows[i], alpha)
		}
		used++
	}
	if used == 0 {
		return posterior
	}
	for i, p := range stats.Softmax(logLik) {
		if !validProbability(p) {
			return map[string]float64{}
		}
		posterior[models[i]] = p
	}
	return posterior
}

// fcColumnIndex lays out the collapsed 2×K table of one FC question
// (JudgeFC explains why the table is collapsed). Its categories, in batch order without empty,
// duplicate and "other" entries, map to columns: the first s to columns
// 0 … s−1, every later one to the shared "rare known" column s, where
// s = q.Separate clamped to [1, number of categories] (the most frequent
// category always has its own column); "other" (probe.FCOther) is the last
// column, width − 1.
func fcColumnIndex(q probe.FCQuestion) (index map[string]int, width int) {
	var categories []string
	for _, c := range q.Categories {
		if c != "" && c != probe.FCOther && !slices.Contains(categories, c) {
			categories = append(categories, c)
		}
	}
	separate := min(max(q.Separate, 1), len(categories))
	index = make(map[string]int, len(categories))
	for i, c := range categories {
		index[c] = min(i, separate)
	}
	width = separate + 1
	if len(categories) > separate {
		width++
	}
	return index, width
}

// fcRow lays out one question's counts as a row of the table built by
// fcColumnIndex, with every key that is not a category added to "other". It
// returns the row, its total and false when a count is negative.
func fcRow(counts map[string]int, index map[string]int, width int) ([]int, int, bool) {
	row := make([]int, width)
	total := 0
	for key, n := range counts {
		if n < 0 {
			return nil, 0, false
		}
		col, ok := index[key]
		if !ok {
			col = width - 1
		}
		row[col] += n
		total += n
	}
	return row, total, true
}

// DistinguishMatrix holds the substitution detection rates of spec §8.2
// item 2: m[claimed][actual] is the share of simulated audits that rejected
// the answers of actual presented as claimed.
type DistinguishMatrix map[string]map[string]float64

// MostLikelyModel names the most likely actual model from an FC posterior
// (spec §4.2, §9.7): only when its posterior is at least
// AttributionPosterior and the runner-up presented as it is detected at
// DistinguishRate or more (m[top][runnerUp], spec §8.4). It needs at least
// two candidates; ties are broken by model key. Otherwise the page says
// "the actual model cannot be determined" and ok is false.
func MostLikelyModel(posterior map[string]float64, m DistinguishMatrix, th Thresholds) (model string, ok bool) {
	keys := slices.Sorted(maps.Keys(posterior))
	if len(keys) < 2 {
		return "", false
	}
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(posterior[b], posterior[a]) })
	top, runnerUp := keys[0], keys[1]
	if !(posterior[top] >= th.AttributionPosterior) {
		return "", false
	}
	if rate, measured := m[top][runnerUp]; !measured || !(rate >= th.DistinguishRate) {
		return "", false
	}
	return top, true
}

// IndistinguishableFrom returns, sorted, the models of sameFamily (the
// claimed model's family from the model-profile table) whose answers
// presented as claimed were detected below DistinguishRate or never
// measured. When it is non-empty the conclusion for claimed stops at
// "family consistent" and the page names these models (spec §8.4).
func IndistinguishableFrom(claimed string, sameFamily []string, m DistinguishMatrix, th Thresholds) []string {
	out := []string{}
	for _, b := range sameFamily {
		if b == claimed || slices.Contains(out, b) {
			continue
		}
		if rate, measured := m[claimed][b]; !measured || !(rate >= th.DistinguishRate) {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

// LineupResult is the LINEUP layer of one audit: K valid turns, Invalid
// turns without a usable rank variable, and P = ChiSquareSF(−2·Σ ln u, 2K)
// (1 when K is 0).
type LineupResult struct {
	K            int     `json:"k"`
	Invalid      int     `json:"invalid"`
	P            float64 `json:"p"`
	Inconclusive bool    `json:"inconclusive"`
	Reason       string  `json:"reason,omitempty"`
}

// JudgeLineup combines the rank variables u_t of the audited turns (spec
// §7.5): a u outside (0, 1] (probe.LineupU returns NaN for a failed turn)
// is invalid; X = −2·Σ ln u_t is χ²(2k) under the honest hypothesis, so
// P = ChiSquareSF(X, 2k); fewer than LineupMinK valid turns make the layer
// inconclusive.
func JudgeLineup(us []float64, th Thresholds) LineupResult {
	result := LineupResult{P: 1}
	valid := make([]float64, 0, len(us))
	for _, u := range us {
		if u > 0 && u <= 1 {
			valid = append(valid, u)
		} else {
			result.Invalid++
		}
	}
	result.K = len(valid)
	if result.K > 0 {
		result.P = finiteOr(stats.LineupP(valid), 1)
	}
	if result.K < th.LineupMinK {
		result.Inconclusive, result.Reason = true, "too_few_turns"
	}
	return result
}

// Layer returns the LINEUP layer's input to Decide.
func (r LineupResult) Layer() LayerP {
	return LayerP{Layer: LayerLineup, P: r.P, Valid: !r.Inconclusive}
}
