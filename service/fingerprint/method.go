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
package fingerprint

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Layer names. They name the layers in method definitions, probe batches
// (FpProbeBatch.Layer), probe results (FpProbeResult.Layer) and
// registration options.
const (
	LayerL0       = "l0"
	LayerL1       = "l1"
	LayerKBF      = judge.LayerKBF
	LayerFC       = judge.LayerFC
	LayerLineup   = judge.LayerLineup
	LayerL3       = "l3"
	LayerDisguise = "disguise"
)

// Fixed parts of the current method that no setting controls. They are
// recorded in every method definition (MethodDefinition.Suite), which is
// where audits, registrations and calibrations read them from.
const (
	// spec §7.2 v2: L1 is measured three times per audit (start, middle,
	// end); spec §8.1 step 1: each string is counted three times at
	// registration and all counts must agree.
	suiteL1AuditRounds         = 3
	suiteL1RegistrationRepeats = 3
	// spec §7.3: every KBF item is asked in two different requests per
	// audit; one stability answer uses the variant profile.
	suiteKBFAuditRounds   = 2
	suiteKBFVariantPasses = 1
	// spec §7.4: an audit collects 10 answers per FC question.
	suiteFCAuditSamples = 10
	// spec §7.5: k = 4 audited turns, each ranked against m = 4 reference
	// replies.
	suiteLineupTurns      = 4
	suiteLineupReferences = 4
	// Two discriminator passes over the batched items form the substitution
	// pool of the calibration.
	suiteCalibrationDiscriminatorPasses = 2
	// spec §17 phase 1: the honest combined false-positive rate must not
	// exceed 1.5 α_audit; spec §8.3: an honest FC false-positive rate above
	// 2 α_audit asks for twice the FC reference samples.
	suiteHonestFPRFactor       = 1.5
	suiteFCDoublingAlphaFactor = 2
	// The sticky-routing variant of the mixing control sends runs of this
	// many consecutive requests to one backend, to show how far the interval
	// of the substitution-rate estimate falls when its assumption fails.
	suiteCalibrationStickyRunLength = 10
)

const (
	// methodVersionPrefix starts every version name ("v1", "v2", ...).
	methodVersionPrefix = "v"
	// methodActivationMaxAttempts bounds the retries of ActivateMethod when
	// concurrent activations take the next version name.
	methodActivationMaxAttempts = 3
)

// suiteMixRates are the substitution rates ε of the mixing control (spec
// §8.2 item 3).
var suiteMixRates = []float64{0.05, 0.1, 0.2, 0.3, 0.5}

// MethodDefinition is everything an audit result depends on: the decision
// thresholds, the name of each test and the probe suite. It is stored as
// canonical JSON in a method version and becomes effective only through
// one (spec §1.2 item 1, §12.3); a change never alters an older version.
type MethodDefinition struct {
	Version    string           `json:"version"`
	Thresholds judge.Thresholds `json:"thresholds"`
	// Tests names the statistical test of each layer and of the
	// combination, monitoring and multiple-testing steps.
	Tests map[string]string `json:"tests"`
	Suite SuiteDefinition   `json:"suite"`
}

// SuiteDefinition is the probe suite of a method: the probe texts and
// answer rules, the sample sizes of an audit, how the bank is built and
// handled, and how the calibration report is produced.
type SuiteDefinition struct {
	// TemplateVersion identifies the prompt templates and answer parsing
	// rules (probe.TemplateVersion).
	TemplateVersion string           `json:"template_version"`
	L1              L1Suite          `json:"l1"`
	KBF             KBFSuite         `json:"kbf"`
	FC              FCSuite          `json:"fc"`
	Lineup          LineupSuite      `json:"lineup"`
	Mix             MixSuite         `json:"mix"`
	Bank            BankSuite        `json:"bank"`
	Calibration     CalibrationSuite `json:"calibration"`
}

// L1Suite is the tokenizer layer (spec §7.2).
type L1Suite struct {
	Strings             []probe.L1String `json:"strings"`
	AuditRounds         int              `json:"audit_rounds"`
	RegistrationRepeats int              `json:"registration_repeats"`
}

// KBFSuite is the knowledge-boundary layer (spec §7.3, phase-0 report §6).
type KBFSuite struct {
	// Domains are the domains with their answer rules; registration uses
	// the DefaultEnabled ones unless told otherwise.
	Domains []probe.KBFDomain `json:"domains"`
	// SingleTemplate and MultiTemplate are the rendered prompt forms, with
	// placeholders for the question text: one question per request, and
	// several numbered questions per request.
	SingleTemplate      string `json:"single_template"`
	MultiTemplate       string `json:"multi_template"`
	BatchSize           int    `json:"batch_size"`
	ItemsPerRequest     int    `json:"items_per_request"`
	AuditRounds         int    `json:"audit_rounds"`
	TargetItems         int    `json:"target_items"`
	StabilityPasses     int    `json:"stability_passes"`
	VariantPasses       int    `json:"variant_passes"`
	DiscriminatorPasses int    `json:"discriminator_passes"`
	FreshPasses         int    `json:"fresh_passes"`
}

// FCSuite is the finite-choice layer (spec §7.4, with the collapsed
// permutation test described in Tests and Layout, the questions that count
// as tested described in Untested, and the combination of the questions
// described in Combination). Each question's categories and column layout
// come from DerivationSamples answers of the reference that are never
// counted (probe.DeriveFCLayout with CategoryMinCount, MaxCategories and
// AuditSamples); ReferenceSamples further answers fill the reference row.
type FCSuite struct {
	// Normalization describes probe.NormalizeFCAnswer; MaxAnswerRunes is
	// its truncation length, measured from the function itself.
	Normalization     string `json:"normalization"`
	MaxAnswerRunes    int    `json:"max_answer_runes"`
	OtherCategory     string `json:"other_category"`
	QuestionsPerBatch int    `json:"questions_per_batch"`
	AuditSamples      int    `json:"audit_samples"`
	DerivationSamples int    `json:"derivation_samples"`
	ReferenceSamples  int    `json:"reference_samples"`
	HoldoutSamples    int    `json:"holdout_samples"`
	SubstituteSamples int    `json:"substitute_samples"`
	CategoryMinCount  int    `json:"category_min_count"`
	MaxCategories     int    `json:"max_categories"`
	// Layout describes the committed column layout of the test table.
	Layout string `json:"layout"`
	// Untested states which questions an audit leaves untested (out of the
	// combination and of fc_min_questions) and how a question whose
	// collapsed table has a single non-empty column counts (toward
	// fc_min_questions, not in the combination).
	Untested string `json:"untested"`
	// PermutationStream describes how the Monte Carlo permutation p-value of
	// each question is drawn: the seed derivation, the generator, the draw
	// order, the tie rule and the p formula, so that anyone holding the
	// audit seed, the revealed batch and the answers can recompute every
	// p-value, and a change to any of them changes the suite hash.
	PermutationStream string `json:"permutation_stream"`
	// Combination describes which questions' p-values make p_fc, how, and
	// the independence it rests on.
	Combination string `json:"combination"`
}

// LineupSuite is the same-history rank test (spec §7.5); it runs only in
// strict mode.
type LineupSuite struct {
	Enabled    bool   `json:"enabled"`
	Turns      int    `json:"turns"`
	References int    `json:"references"`
	Scoring    string `json:"scoring"`
}

// MixSuite is the substitution-rate estimate (spec §9.6, replaced by the
// per-answer estimator below because spec §9.6's both-rounds count
// estimates about ε² under per-request routing): the estimator, its
// interval and the assumption the interval rests on.
type MixSuite struct {
	Estimator  string `json:"estimator"`
	Interval   string `json:"interval"`
	Assumption string `json:"assumption"`
}

// BankSuite is how probe batches are committed, used and revealed (spec
// §7.1, §12.4).
type BankSuite struct {
	MaxUses         int    `json:"max_uses"`
	MaxDays         int    `json:"max_days"`
	RevealDelayDays int    `json:"reveal_delay_days"`
	Leaf            string `json:"leaf"`
	Tree            string `json:"tree"`
}

// CalibrationSuite is how the calibration report of a baseline is made
// (spec §8.2, §8.3).
type CalibrationSuite struct {
	HonestRuns          int       `json:"honest_runs"`
	SubstitutionRuns    int       `json:"substitution_runs"`
	MixRates            []float64 `json:"mix_rates"`
	DiscriminatorPasses int       `json:"discriminator_passes"`
	// HonestFPRFactor: the honest combined false-positive rate is accepted
	// up to HonestFPRFactor·α_audit.
	HonestFPRFactor float64 `json:"honest_fpr_factor"`
	// FCDoublingAlphaFactor: an honest FC false-positive rate (the share of
	// honest simulated audits with a valid FC layer that had p_fc < α_audit)
	// above FCDoublingAlphaFactor·α_audit flags that the FC reference
	// samples should be doubled (spec §8.3). The flag is only raised with
	// enough valid FC layers that a rate at the limit would show at least one
	// false positive with 95% probability.
	FCDoublingAlphaFactor float64 `json:"fc_doubling_alpha_factor"`
	// StickyRunLength: the mixing control is also run with sticky routing,
	// every run of StickyRunLength consecutive requests on one backend, to
	// report the interval coverage when the no-stickiness assumption of the
	// mix interval fails.
	StickyRunLength int `json:"sticky_run_length"`
}

// CurrentMethodDefinition is the method the settings s describe now: the
// default thresholds with the significance levels of s, the current probe
// suite and the sample sizes of s. A nil s reads the current settings. The
// Version is empty; ActivateMethod assigns it.
func CurrentMethodDefinition(s *operation_setting.FingerprintSetting) MethodDefinition {
	if s == nil {
		s = operation_setting.GetFingerprintSetting()
	}
	thresholds := judge.DefaultThresholds()
	thresholds.AlphaAudit = s.AlphaAudit
	thresholds.AlphaMonitor = s.AlphaMonitor
	thresholds.BHQ = s.BHQ
	// Where the method departs from the spec's tests: FC questions are
	// tested on a table collapsed with a layout fixed in advance (most
	// frequent category, common categories, rare known categories, other)
	// with a Monte Carlo permutation p-value, because with 10 audit answers
	// the spec's merge rule leaves no testable table; a question whose
	// table has a single non-empty column (the reference and the audit
	// answered within one column) counts as tested, with p = 1, toward
	// fc_min_questions, so a model that answers most questions
	// deterministically keeps a valid FC layer, but is left out of the
	// combination, where it would only dilute the other questions'
	// evidence; the FC questions are combined with twice the smaller of
	// Fisher's and the truncated Cauchy combination (a Bonferroni
	// correction for using both) instead of the spec's Cauchy method alone,
	// because they are asked in separate fresh requests and so give
	// independent p-values, Fisher's method detects evidence spread over
	// many questions and the Cauchy method a few questions that differ
	// strongly; every Cauchy combination truncates its inputs at
	// CauchyUpperClip, so an input with p = 1 cannot cancel another's
	// evidence; the substitution rate is estimated from per-answer
	// disagreement rates with an item-block interval, because the spec's
	// both-rounds count estimates about ε².
	upperClip := strconv.FormatFloat(thresholds.CauchyUpperClip, 'g', -1, 64)
	return MethodDefinition{
		Thresholds: thresholds,
		Tests: map[string]string{
			LayerL1:        "exact_count_vector",
			LayerKBF:       "binomial_upper_tail_cp99",
			LayerFC:        "pearson_x2_collapsed_top_common_rare_other_permutation_B" + strconv.Itoa(thresholds.FCPermutations) + "_minp_fisher_cauchy_bonferroni2",
			LayerLineup:    "rank_uniform_fisher",
			"combine":      "cauchy_truncated_hi" + upperClip,
			"mix":          "per_answer_disagreement_rate_item_block_bootstrap",
			"monitor":      "evalue_kappa_0.5",
			"multiplicity": "benjamini_hochberg",
		},
		Suite: SuiteDefinition{
			TemplateVersion: probe.TemplateVersion,
			L1: L1Suite{
				Strings:             slices.Clone(probe.L1Strings),
				AuditRounds:         suiteL1AuditRounds,
				RegistrationRepeats: suiteL1RegistrationRepeats,
			},
			KBF: KBFSuite{
				Domains: slices.Clone(probe.KBFDomains),
				SingleTemplate: probe.RenderKBFQuestion(
					probe.KBFDomain{Question: probe.KBFSubjectPlaceholder}, "{QUESTION}"),
				MultiTemplate:       probe.RenderKBFMulti([]string{"{QUESTION_1}", "{QUESTION_2}"}),
				BatchSize:           s.KBFBatchSize,
				ItemsPerRequest:     s.KBFItemsPerRequest,
				AuditRounds:         suiteKBFAuditRounds,
				TargetItems:         s.KBFTargetItems,
				StabilityPasses:     s.KBFStabilityPasses,
				VariantPasses:       suiteKBFVariantPasses,
				DiscriminatorPasses: s.KBFDiscriminatorPasses,
				FreshPasses:         s.KBFFreshPasses,
			},
			FC: FCSuite{
				Normalization:     "trim surrounding space, lower-case, keep Unicode letters and digits, truncate; an empty or unlisted answer is the other category",
				MaxAnswerRunes:    utf8.RuneCountInString(probe.NormalizeFCAnswer(strings.Repeat("a", 1000))),
				OtherCategory:     probe.FCOther,
				QuestionsPerBatch: s.FCQuestionsPerBatch,
				AuditSamples:      suiteFCAuditSamples,
				DerivationSamples: s.FCDerivationSamples,
				ReferenceSamples:  s.FCReferenceSamples,
				HoldoutSamples:    s.FCHoldoutSamples,
				SubstituteSamples: s.FCSubstituteSamples,
				CategoryMinCount:  s.FCCategoryMinCount,
				MaxCategories:     s.FCMaxCategories,
				Layout:            "categories: answers seen at least category_min_count times among the derivation_samples answers, most frequent first, at most max_categories; columns: the most frequent category, every other category making up at least 1/audit_samples of the derivation answers, one column for the remaining categories, and other; columns empty in both rows are dropped; the derivation answers are never counted in the reference row",
				Untested:          "a question is untested, and counts neither in the combination nor toward fc_min_questions, only when a reference or audit count is negative, its reference row is empty or it has fewer than fc_min_audit_answers audit answers; a tested question whose collapsed table has fewer than two non-empty columns (every reference and audit answer in one column) is noted single_column and reported with p_j = 1, the exact permutation p-value of the only table its margins allow; it counts toward fc_min_questions but is left out of the combination, since it carries no evidence against the honest hypothesis; whether a table has a single column depends only on its column totals, which the permutation test conditions on, so the combined p_j stay independent and super-uniform",
				PermutationStream: fmt.Sprintf("question q of an audit with seed s uses seed_q = the first 8 bytes, big-endian, of SHA-256(%q, s as 8 big-endian bytes, \"|\", q) and the generator rand.New(rand.NewPCG(seed_q, seed_q XOR %#x)) of Go's math/rand/v2, drawing bounded integers with Rand.IntN; the N pooled answers of the collapsed table are laid out column by column in table order, t_c copies of each column index; each of the fc_permutations draws continues a Fisher-Yates shuffle of that array from where the previous draw left it for R_obs steps, step i swapping positions i and i + IntN(N - i), and its audit row counts positions 0 to R_obs - 1; p = (1 + number of draws with X2_b >= X2_obs * (1 - %g)) / (fc_permutations + 1)",
					judge.FCPermutationDomain, stats.SeedStreamXor, stats.PermutationTieTolerance),
				Combination: "p_fc = min(1, 2 * min(p_F, p_C)) over the m tested questions not noted single_column (the result's combined count; p_fc = 1 when m = 0), the Bonferroni-corrected minimum of two combinations, so P(p_fc <= alpha) <= P(p_F <= alpha / 2) + P(p_C <= alpha / 2) whatever their dependence: p_F is Fisher's method, P(chi2 with 2m degrees of freedom >= -2 * sum of ln p_j), for evidence spread over many questions; p_C is the truncated Cauchy combination, 1/2 - arctan(mean of tan(pi * (1/2 - p_j))) / pi with every p_j first clipped into [cauchy_clip, cauchy_upper_clip], for a few questions that differ strongly; every FC answer, of the audit and of the reference, comes from its own fresh single-turn request, so the p_j are independent under the honest hypothesis; a permutation p-value is at least 1 / (fc_permutations + 1) and super-uniform, so p_F rejects at most at its level, and the upper clip, which keeps a question with p_j near 1 from cancelling the others, lifts the level of p_C slightly",
			},
			Lineup: LineupSuite{
				Enabled:    s.StrictMode,
				Turns:      suiteLineupTurns,
				References: suiteLineupReferences,
				Scoring:    "mean Jaccard similarity of word 3-gram sets (character 3-grams for mostly Han, Kana or Hangul text) to the other replies; randomized rank u = (rank - U) / (m + 1)",
			},
			Mix: MixSuite{
				Estimator:  "eps = clip[0,1]((r - r0) / (g1 - r0)): r is the disagreement rate of the valid KBF answers of both audit rounds, r0 that of the reference on its fresh passes, g1 that of the substitute on its substitution passes",
				Interval:   "percentile bootstrap at mix_conf with mix_bootstrap_b replicates, resampling whole items (both rounds of an item together)",
				Assumption: "audit requests are not sticky-routed: they are sent in random order, spread over time and connections, so the backend of one request says nothing about the next; the calibration's sticky-routing variant reports the interval coverage when this fails",
			},
			Bank: BankSuite{
				MaxUses:         s.BatchMaxUses,
				MaxDays:         s.BatchMaxDays,
				RevealDelayDays: s.RevealDelayDays,
				Leaf:            "RFC 8785 canonical JSON of {batch_id, nonce, item}",
				Tree:            "RFC 6962 SHA-256 Merkle tree over the leaves in item order",
			},
			Calibration: CalibrationSuite{
				HonestRuns:            s.HonestControlRuns,
				SubstitutionRuns:      s.SubstitutionControlRuns,
				MixRates:              slices.Clone(suiteMixRates),
				DiscriminatorPasses:   suiteCalibrationDiscriminatorPasses,
				HonestFPRFactor:       suiteHonestFPRFactor,
				FCDoublingAlphaFactor: suiteFCDoublingAlphaFactor,
				StickyRunLength:       suiteCalibrationStickyRunLength,
			},
		},
	}
}

// checkBatchSizes refuses batch sizes an audit could never test: a KBF
// batch must be able to give the KBF layer its minimum of valid first-round
// answers, and an FC batch the FC layer its minimum of tested questions.
func (def MethodDefinition) checkBatchSizes() error {
	if def.Suite.KBF.BatchSize < def.Thresholds.KBFMinValid || def.Suite.FC.QuestionsPerBatch < def.Thresholds.FCMinQuestions {
		return common.NewMessage("A KBF batch needs at least {{kbf}} items and an FC batch at least {{fc}} questions",
			map[string]any{"kbf": def.Thresholds.KBFMinValid, "fc": def.Thresholds.FCMinQuestions})
	}
	return nil
}

// SuiteHash is the hex SHA-256 of the canonical JSON of def. A stored
// method version keeps exactly those canonical bytes as its Definition, so
// anyone can recompute the hash from the published definition.
func SuiteHash(def MethodDefinition) (string, error) {
	canonical, err := CanonicalJSON(def)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// LoadMethodDefinition decodes the definition of a stored method version
// after checking it against the version's suite hash.
func LoadMethodDefinition(v *model.FpMethodVersion) (MethodDefinition, error) {
	if v == nil {
		return MethodDefinition{}, errors.New("fingerprint: nil method version")
	}
	sum := sha256.Sum256([]byte(v.Definition))
	if !strings.EqualFold(hex.EncodeToString(sum[:]), v.SuiteHash) {
		return MethodDefinition{}, common.NewMessage("Method version {{version}} does not match its suite hash",
			map[string]any{"version": v.Version})
	}
	var def MethodDefinition
	if err := common.UnmarshalJsonStr(string(v.Definition), &def); err != nil {
		return MethodDefinition{}, fmt.Errorf("fingerprint: decode method version %s: %w", v.Version, err)
	}
	return def, nil
}

// EnsureActiveMethod returns the active method version, activating one
// from the current settings (CurrentMethodDefinition) when none is active.
func EnsureActiveMethod(now int64) (*model.FpMethodVersion, error) {
	active, err := model.GetActiveFpMethodVersion()
	if err != nil || active != nil {
		return active, err
	}
	return ActivateMethod(CurrentMethodDefinition(nil), now)
}

// ActivateMethod makes def the active method from now on (unix seconds),
// as a new version "v<N+1>" where N is the highest version number so far;
// the previous active version becomes superseded and is never changed
// otherwise, so earlier audits keep the method they ran under. When def
// (apart from its version name) equals the active version, nothing changes
// and the active version is returned. def.Version is ignored.
//
// Two activations at the same moment, for example on two nodes, cannot
// both win: the version name is unique, and the loser retries with the
// next name (or returns the winner when it carried the same definition).
func ActivateMethod(def MethodDefinition, now int64) (*model.FpMethodVersion, error) {
	if err := def.Thresholds.Validate(); err != nil {
		return nil, err
	}
	if def.Suite.TemplateVersion == "" || len(def.Tests) == 0 {
		return nil, errors.New("fingerprint: a method definition needs a template version and its tests")
	}
	if err := def.checkBatchSizes(); err != nil {
		return nil, err
	}
	var lastErr error
	for range methodActivationMaxAttempts {
		versions, err := model.ListFpMethodVersions()
		if err != nil {
			return nil, err
		}
		next := 1
		for i := range versions {
			if versions[i].Status == model.FpMethodStatusActive {
				def.Version = versions[i].Version
				canonical, err := CanonicalJSON(def)
				if err != nil {
					return nil, err
				}
				if bytes.Equal(canonical, []byte(versions[i].Definition)) {
					return &versions[i], nil
				}
			}
			if digits, ok := strings.CutPrefix(versions[i].Version, methodVersionPrefix); ok {
				if n, err := strconv.Atoi(digits); err == nil && n >= next {
					next = n + 1
				}
			}
		}

		def.Version = methodVersionPrefix + strconv.Itoa(next)
		canonical, err := CanonicalJSON(def)
		if err != nil {
			return nil, err
		}
		thresholds, err := CanonicalJSON(def.Thresholds)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(canonical)
		version := &model.FpMethodVersion{
			Version:     def.Version,
			SuiteHash:   hex.EncodeToString(sum[:]),
			Definition:  model.LongText(canonical),
			Thresholds:  string(thresholds),
			ActivatedAt: now,
			CreatedAt:   now,
			LogIndex:    model.FpLogIndexNone,
		}
		lastErr = model.ActivateFpMethodVersion(version)
		if lastErr == nil {
			return version, nil
		}
		// A concurrent activation that took this name makes the insert fail
		// on the unique index; anything else is a real error.
		taken, err := model.GetFpMethodVersion(def.Version)
		if err != nil || taken == nil {
			return nil, lastErr
		}
	}
	return nil, fmt.Errorf("fingerprint: could not activate a new method version: %w", lastErr)
}
