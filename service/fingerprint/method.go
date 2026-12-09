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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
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
	// Calibration acceptance gate (operator decision beyond the phase-2
	// design): at most this share of the honest simulated audits may be
	// INCONCLUSIVE for a baseline to activate.
	suiteHonestInconclusiveMax = 0.20
	// Review re-check guard (operator decision beyond the phase-2 design): a
	// drift PASS verified at most this many hours before a REJECT run started
	// stands in for the re-check of its baseline.
	suiteReviewRecheckReuseHours = 24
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
	// Audit is the end-to-end audit (phase 2). It is nil in versions
	// activated before it, which keep their stored bytes and suite hashes;
	// no audit is planned under a version without it.
	Audit *AuditSuite `json:"audit,omitempty"`
	// Passive is the passive observation of relayed traffic (phase 2). A
	// version without it collects statistics but runs no detector.
	Passive *PassiveSuite `json:"passive,omitempty"`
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
	// HonestInconclusiveMax turns on the calibration acceptance gate of
	// baseline activation (an operator decision beyond the phase-2 design):
	// a baseline activates only when its honest false-positive rate and that
	// rate's upper 95% bound are both at most HonestFPRFactor·α_audit and at
	// most this share of its honest simulated audits are INCONCLUSIVE. Zero
	// (absent in a method version stored before the gate) leaves the gate
	// off and keeps that version's bytes and hash. Gating on the bound
	// departs from phase-1 M7, which flags on the point estimate and only
	// stores the bound; a method with the gate needs HonestRuns large
	// enough for the bound to pass with no false positive.
	HonestInconclusiveMax float64 `json:"honest_inconclusive_max,omitempty"`
}

// Evidence modes of the end-to-end audit layers. They are also the role of
// each layer in an audit log entry: a scored layer's p enters p_audit, an
// advisory one's is computed and published but left out of it; a hard
// layer's outcome is hard evidence, a flag_only one's becomes a flag.
const (
	AuditModeScored   = "scored"
	AuditModeAdvisory = "advisory"
	AuditModeHard     = "hard"
	AuditModeFlagOnly = "flag_only"
)

// ResultsDigestSchemeV1 is how an audit log entry hashes the run's probe
// results; the audit suite states it in ResultsHash.
const ResultsDigestSchemeV1 = "fp-probe-result/v1: jcs leaves sorted by (layer, source, round, request_idx, sample_idx, probe_id, leaf bytes); rfc6962"

// Domain prefixes of the audit seed and of its per-use streams.
const (
	auditSeedDomain   = "fp-audit-seed-v1|"
	auditStreamDomain = "fp-audit-stream-v1|"
)

// evalBasisMinRuns is the number of runs an honest evaluation needs before
// it can switch a layer to its hard or scored mode (spec §13.1: at least 50
// runs per scenario).
const evalBasisMinRuns = 50

// AuditSuite is the end-to-end audit of a method: how probes are rendered,
// when answers are valid, how requests are scheduled, how each layer
// counts, and the rules of the purity flags, attribution, monitoring,
// multiple testing, triggers, drift and channel diagnosis. Its values are
// constants of the method; a change is a new method version.
type AuditSuite struct {
	Version string `json:"version"`
	// Rendering is how probes are rendered: the bare prompt forms of the
	// template version, without disguise (decision 2, decided: not now).
	Rendering string `json:"rendering"`
	// Validity is the rule that makes an answer valid or invalid, with its
	// reasons in the order AnswerText checks them.
	Validity string `json:"validity"`
	// UsageRule is how a relayed zero usage is read: a non-stream 0/0 is
	// always missing usage, a stream 0/0 when the answer text is not empty.
	UsageRule string `json:"usage_rule"`
	// Seed is how the public audit seed and its streams are derived.
	Seed        string           `json:"seed"`
	Schedule    AuditSchedule    `json:"schedule"`
	L1          AuditL1Rule      `json:"l1"`
	KBF         AuditKBFRule     `json:"kbf"`
	FC          AuditFCRule      `json:"fc"`
	Lineup      AuditLineupRule  `json:"lineup"`
	L0          AuditL0Rule      `json:"l0"`
	Purity      AuditPurityRule  `json:"purity"`
	Attribution AuditAttribution `json:"attribution"`
	MixG1       string           `json:"mix_g1"`
	Monitor     string           `json:"monitor"`
	BH          string           `json:"bh"`
	// Interval is the rule of auditing a target every N days. Absent (a
	// method version stored before it), audits stay daily whatever
	// audit_interval_days says, and the version keeps its bytes and hash.
	Interval    *AuditIntervalRule   `json:"interval,omitempty"`
	Triggers    AuditTriggers        `json:"triggers"`
	Drift       AuditDriftRule       `json:"drift"`
	ChannelDiag AuditChannelDiagRule `json:"channel_diag"`
	// Fillers names the filler scheme: "none" for a version without
	// fillers, else AuditFillersGeneratedCorpus with its FillerRule.
	Fillers string `json:"fillers"`
	// FillerRule is how the fillers of an audit are chosen, placed, sent and
	// discarded; absent (a version stored before fillers) no filler is
	// sent, and that version keeps its bytes and hash.
	FillerRule *AuditFillerRule `json:"filler_rule,omitempty"`
	// ResultsHash is ResultsDigestSchemeV1, verbatim.
	ResultsHash string `json:"results_hash"`
	// Evaluation is the spec §13.1 detection criterion (fp-eval-criterion/v1)
	// per evaluation key, registered before any lab run (spec §1.2 item 1):
	// a key "<scenario>" or "<scenario>/<aspect>", where an aspect that
	// names a layer counts only the runs whose entry has that layer valid.
	// An empty map means no evaluation run may start.
	Evaluation map[string]string `json:"evaluation,omitempty"`
}

// AuditFillersGeneratedCorpus is AuditSuite.Fillers of a version with a
// filler rule.
const AuditFillersGeneratedCorpus = "unscored_generated_corpus_v1"

// AuditFillerRule is the filler rule of an audit suite. Its text fields
// state the rule; MaxOutputTokens bounds a filler's max_tokens.
type AuditFillerRule struct {
	Source          string `json:"source"`
	Count           string `json:"count"`
	Placement       string `json:"placement"`
	Path            string `json:"path"`
	OutputLimit     string `json:"output_limit"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	Answer          string `json:"answer"`
}

// Bounds of AuditFillerRule.MaxOutputTokens.
const (
	fillerMinOutputTokens = 16
	fillerMaxOutputTokens = 16000
)

// AuditSchedule is how the requests of an audit are spread over its window.
type AuditSchedule struct {
	// Process: the number of requests is fixed and their times are drawn
	// independently and uniformly on the window.
	Process string `json:"process"`
	// L1Placement are the window fractions of the three L1 rounds.
	L1Placement [3][2]float64 `json:"l1_placement"`
	// KBFMinGapSeconds keeps the two requests of one KBF item apart.
	KBFMinGapSeconds int        `json:"kbf_min_gap_seconds"`
	LineupPlacement  [2]float64 `json:"lineup_placement"`
	L0Placement      [2]float64 `json:"l0_placement"`
	// MaxAttempts per request; only request errors are retried.
	MaxAttempts int `json:"max_attempts"`
	// StreamShare is the probability that a KBF, FC or LINEUP request
	// streams (L1, L0 and drift requests never stream). It is a method
	// value, not a setting: it changes which usage and latency data a run
	// produces.
	StreamShare float64 `json:"stream_share"`
}

// AuditL1Rule is the tokenizer layer on the end-to-end path. It starts
// flag_only; a later method version may make it hard with an evidence basis.
type AuditL1Rule struct {
	Evidence string `json:"evidence"`
	// EvidenceBasis lists the imported honest evaluations a hard mode rests
	// on, each "eval:<fp_eval_results id>@<log index>"; it is empty in the
	// flag_only mode, and the same holds for LINEUP and L0.
	EvidenceBasis   []string `json:"evidence_basis"`
	StringsPerRound int      `json:"strings_per_round"`
	// ExcludeOnE2E are the L1 strings that measure a source's whitespace
	// rewriting rather than its tokenizer (phase-0 report §4).
	ExcludeOnE2E  []string `json:"exclude_on_e2e"`
	RequireFinish []string `json:"require_finish"`
}

// AuditKBFRule is the knowledge-boundary layer on the end-to-end path.
type AuditKBFRule struct {
	// RoundAssignment: round 1 is the earlier planned request of an item.
	RoundAssignment string `json:"round_assignment"`
}

// AuditFCRule is the finite-choice layer on the end-to-end path.
type AuditFCRule struct {
	// EmptyAnswer: an empty answer is invalid, not the other category.
	EmptyAnswer string `json:"empty_answer"`
}

// AuditLineupRule is the same-history rank test on the end-to-end path. It
// starts advisory; a later method version may make it scored with an
// evidence basis.
type AuditLineupRule struct {
	Evidence      string   `json:"evidence"`
	EvidenceBasis []string `json:"evidence_basis"`
	SpareTurns    int      `json:"spare_turns"`
	// WindowSeconds: the reference calls of a turn start at most this long
	// after the audited request.
	WindowSeconds int    `json:"window_seconds"`
	TurnChoice    string `json:"turn_choice"`
	Validity      string `json:"validity"`
	UStream       string `json:"u_stream"`
}

// AuditL0Rule is the vendor-native signature check on the end-to-end path.
// It starts flag_only; a later method version may make it hard with an
// evidence basis.
type AuditL0Rule struct {
	Evidence      string   `json:"evidence"`
	EvidenceBasis []string `json:"evidence_basis"`
	Vendors       []string `json:"vendors"`
	EffortLadder  []string `json:"effort_ladder"`
	SourceTypes   []string `json:"source_types"`
}

// AuditPurityRule are the limits of the purity flags of an audit. The
// values are provisional and are pinned again after the spec §13.1
// evaluation (decision 3: run on the lab instance).
type AuditPurityRule struct {
	MinAnswers          int     `json:"min_answers"`
	UsageMissingRate    float64 `json:"usage_missing_rate"`
	RequestErrorRate    float64 `json:"request_error_rate"`
	ReasoningRefMinRate float64 `json:"reasoning_ref_min_rate"`
	OutputTolTokens     int     `json:"output_tol_tokens"`
	OutputMismatchRate  float64 `json:"output_mismatch_rate"`
	// CacheSuspectMin short probes with cached tokens raise the cache flag;
	// a probe is short up to CacheSuspectMaxPrompt prompt tokens.
	CacheSuspectMin       int `json:"cache_suspect_min"`
	CacheSuspectMaxPrompt int `json:"cache_suspect_max_prompt"`
}

// AuditAttribution is how a REJECT is attributed to a model of the
// registration library.
type AuditAttribution struct {
	Method string  `json:"method"`
	Alpha  float64 `json:"alpha"`
}

// AuditIntervalRule is how an audit target is audited every N UTC days,
// N being its audit_interval_days or the setting's: one scheduled audit
// per window of N days, on a day and with a window phase drawn from the
// data key (auditWindowOf), so no outsider can compute them; at N = 1 the
// target gets its audits_per_day every day as before. The model state looks
// back max(StateWindowMinDays, PerInterval × N + SlackDays) days, which
// holds PerInterval windows and tolerates SlackDays of them without a PASS.
type AuditIntervalRule struct {
	Plan               string `json:"plan"`
	StateWindowMinDays int    `json:"state_window_min_days"`
	PerInterval        int    `json:"per_interval"`
	SlackDays          int    `json:"slack_days"`
}

// AuditTriggers are the confirm-audit triggers.
type AuditTriggers struct {
	// ConfirmDelayMinutes: a confirm audit starts within this range of
	// minutes after its trigger.
	ConfirmDelayMinutes [2]int `json:"confirm_delay_minutes"`
	ConfirmMaxPerReview int    `json:"confirm_max_per_review"`
	// LayerFlagCooldownHours: one confirm per model in this window for the
	// flags of flag_only layers.
	LayerFlagCooldownHours int `json:"layer_flag_cooldown_hours"`
	// ReviewRecheck turns on the review re-check guard: absent (a method
	// version stored before the guard) it is off and keeps that version's
	// bytes and hash.
	ReviewRecheck *AuditReviewRecheck `json:"review_recheck,omitempty"`
}

// AuditReviewRecheck is the review re-check guard, an operator decision
// beyond the phase-2 design: before the first confirm of a review opened by
// an end-to-end REJECT, the baseline the REJECT was judged against is
// checked against its reference (a drift run with trigger review_recheck),
// unless a drift PASS of that baseline was verified at most ReuseHours
// before the REJECT run started. The confirm waits for that check: on PASS
// it is scheduled as without the guard; on REJECT the baseline goes stale
// and the review closes unconfirmed; on any other end the confirm runs, and
// the reason is kept in its progress.
type AuditReviewRecheck struct {
	ReuseHours int `json:"reuse_hours"`
}

// AuditDriftRule is the weekly drift check of a baseline against its
// reference.
type AuditDriftRule struct {
	KBFPasses int `json:"kbf_passes"`
	// FCFraction of the baseline's FC reference samples per question.
	FCFraction float64 `json:"fc_fraction"`
	L1Recount  bool    `json:"l1_recount"`
}

// AuditChannelDiagRule is the size of a channel diagnosis run.
type AuditChannelDiagRule struct {
	L1Rounds  int `json:"l1_rounds"`
	KBFRounds int `json:"kbf_rounds"`
	FCSamples int `json:"fc_samples"`
}

// DefaultAuditSuite is the audit suite of the current method. Every layer
// starts in its non-hard mode; Evaluation registers the criteria of the
// spec §13.1 lab evaluation (defaultEvaluation).
func DefaultAuditSuite() AuditSuite {
	return AuditSuite{
		Version:   "audit-v1",
		Rendering: "bare_v2",
		Validity:  "an answer is invalid with the first of these reasons that holds, checked in this order: error (a request error), status (an HTTP status outside 2xx), error (an error object in a 2xx response), finish_length, finish_content_filter, finish_error or finish_tool_calls (finish reason length, content_filter, error or tool_calls), empty (no text after trimming surrounding white space); a valid answer's text is trimmed of surrounding white space",
		UsageRule: "relayed_zero_usage_missing_any_protocol_v2",
		Seed: fmt.Sprintf("seed = the first 8 bytes, big-endian, of SHA-256(%q, run id as 8 big-endian bytes, \"|\", the hex Merkle roots of the run's committed batches sorted and joined by \",\", \"|\", window start in unix seconds as 8 big-endian bytes); the stream of one use is stats.NewSeededRand of the first 8 bytes, big-endian, of SHA-256(%q, seed as 8 big-endian bytes, \"|\", label, \"|\", index as 8 big-endian bytes), with label lineup and the turn's index for LINEUP ties and jitter and label mix and index 0 for the mix bootstrap; FC permutations take the seed as the audit seed of fc.permutation_stream; schedule times, L1 strings, LINEUP sessions and turns, batch draws and stream flags come from crypto/rand and are kept in the plan, never from the seed",
			auditSeedDomain, auditStreamDomain),
		Schedule: AuditSchedule{
			Process:          "poisson_conditional_uniform",
			L1Placement:      [3][2]float64{{0, 0.1}, {0.45, 0.55}, {0.9, 1}},
			KBFMinGapSeconds: 900,
			LineupPlacement:  [2]float64{0.05, 0.95},
			L0Placement:      [2]float64{0.2, 0.8},
			MaxAttempts:      3,
			StreamShare:      0.5,
		},
		L1: AuditL1Rule{
			Evidence:        AuditModeFlagOnly,
			EvidenceBasis:   []string{},
			StringsPerRound: 6,
			ExcludeOnE2E:    []string{"tok_space", "tok_code"},
			RequireFinish:   []string{FinishStop},
		},
		KBF: AuditKBFRule{RoundAssignment: "planned_due_order"},
		FC:  AuditFCRule{EmptyAnswer: FCEmptyRuleInvalid},
		Lineup: AuditLineupRule{
			Evidence:      AuditModeAdvisory,
			EvidenceBasis: []string{},
			SpareTurns:    1,
			WindowSeconds: 300,
			TurnChoice:    "uniform_2_to_n",
			Validity:      "audited and all references AnswerText-valid; first k valid turns in planned order",
			UStream:       "lineup-u-v1",
		},
		L0: AuditL0Rule{
			Evidence:      AuditModeFlagOnly,
			EvidenceBasis: []string{},
			Vendors:       []string{"openai"},
			EffortLadder:  []string{"low", "medium", "high"},
			SourceTypes:   []string{"official"},
		},
		Purity: AuditPurityRule{
			MinAnswers:            20,
			UsageMissingRate:      0.5,
			RequestErrorRate:      0.2,
			ReasoningRefMinRate:   0.5,
			OutputTolTokens:       3,
			OutputMismatchRate:    0.2,
			CacheSuspectMin:       3,
			CacheSuspectMaxPrompt: 1024,
		},
		Attribution: AuditAttribution{Method: "fc_multinomial_laplace_softmax_registration_library", Alpha: 1},
		MixG1:       "attributed_else_envelope",
		Monitor:     "reset_after_conclusive_alarm_confirm",
		BH:          "utc_day_by_finish;provisional_at_finish;final_after_day_end",
		Interval: &AuditIntervalRule{
			Plan:               "one scheduled audit per window of N UTC days on a keyed secret day with a keyed secret phase; N from audit_interval_days or the target; N=1 is audits_per_day",
			StateWindowMinDays: 7,
			PerInterval:        5,
			SlackDays:          1,
		},
		Triggers: AuditTriggers{
			ConfirmDelayMinutes:    [2]int{5, 55},
			ConfirmMaxPerReview:    3,
			LayerFlagCooldownHours: 24,
			ReviewRecheck:          &AuditReviewRecheck{ReuseHours: suiteReviewRecheckReuseHours},
		},
		Drift:       AuditDriftRule{KBFPasses: 1, FCFraction: 0.25, L1Recount: true},
		ChannelDiag: AuditChannelDiagRule{L1Rounds: 1, KBFRounds: 1, FCSamples: 10},
		Fillers:     AuditFillersGeneratedCorpus,
		FillerRule: &AuditFillerRule{
			Source:          "sealed corpus generated under an admin-confirmed plan from a sealed per-corpus topic list; each item sent at most once; never user content",
			Count:           "round(filler_ratio × probe requests); 0 when no item is available; the entry publishes the count sent",
			Placement:       "uniform on the window, crypto/rand, independent of the probes",
			Path:            "same executor, audit account, protocol, client profile, parameter profile and stream share as the probes",
			OutputLimit:     "the max_tokens of a probe request of the same run sent with the audited protocol (every one but the L0 check) drawn uniformly, at most max_output_tokens",
			MaxOutputTokens: 4096,
			Answer:          "discarded; no probe result; not in results, layers, purity flags, validity or probes_sent; a refused or failed filler stops the run only by the account stop rules",
		},
		ResultsHash: ResultsDigestSchemeV1,
		Evaluation:  defaultEvaluation(),
	}
}

// Criteria of the evaluation keys: the L1 and L0 outcomes that hard mode
// would turn into a REJECT, in both representations, so the event is the
// same in either mode; and the public evidence of mixed routing.
const (
	evalCriterionL1    = "flag:l1_mismatch|flag:l1_mixed_routing|hard:L1_mismatch|hard:L1_mixed_routing"
	evalCriterionL0    = "flag:l0_failed|flag:l0_mismatch|hard:L0_failed|hard:L0_mismatch"
	evalCriterionMixed = "flag:mixed_routing|flag:l1_mixed_routing|hard:L1_mixed_routing"
	evalCriterionRej   = "result:REJECT"
)

// defaultEvaluation is the evaluation of the current method (spec §13.1),
// fixed before any lab run. The honest keys are the false results of every
// public outcome: the published REJECT, the L1 and L0 outcomes, a LINEUP p
// below α = 0.01 (the tight necessary condition for scoring LINEUP to
// create a REJECT), and every public flag. The substitution, mixing and
// adversary keys are detections: a REJECT of the single audit, the true
// positives of L1 and L0, and the public mixing evidence. Usage faking
// leaves the model unchanged, so only usage evidence detects it; inflated
// input shows as hidden_prompt.
func defaultEvaluation() map[string]string {
	evaluation := map[string]string{
		"honest":               evalCriterionRej,
		"honest/l1":            evalCriterionL1,
		"honest/l0":            evalCriterionL0,
		"honest/lineup":        "layer_p<=lineup:0.01",
		"honest/usage":         "flag:usage_inconsistent|flag:usage_missing",
		"honest/hidden_prompt": "flag:hidden_prompt",
		"honest/mixed_routing": "flag:mixed_routing",
		"honest/flags":         "flag:cache_suspected|flag:reasoning_absent|flag:request_errors|flag:signature_unavailable",
		"hidden_prompt":        "result:REJECT|flag:hidden_prompt",
		"fake_usage":           "flag:usage_inconsistent|flag:usage_missing|flag:hidden_prompt",
		"probe_aware":          evalCriterionRej,
	}
	for _, scenario := range []string{"substitute_cross_family", "substitute_downgrade", "substitute_adjacent"} {
		evaluation[scenario] = evalCriterionRej
		evaluation[scenario+"/l1"] = evalCriterionL1
		evaluation[scenario+"/l0"] = evalCriterionL0
	}
	for _, scenario := range []string{"mix_0.1", "mix_0.3", "mix_0.5", "mix_sticky"} {
		evaluation[scenario] = evalCriterionRej
		evaluation[scenario+"/mixed"] = evalCriterionMixed
	}
	return evaluation
}

// suiteCheck is one check of a value of a method suite, named by its path
// in the method definition, such as audit.schedule.stream_share.
type suiteCheck struct {
	name string
	ok   bool
}

// firstFailedCheck reports the first failed check as an out-of-range
// value, or nil.
func firstFailedCheck(checks []suiteCheck) error {
	for _, c := range checks {
		if !c.ok {
			return common.NewMessage("Fingerprint threshold {{name}} is out of range", map[string]any{"name": c.name})
		}
	}
	return nil
}

// auditLayerMode is the evidence mode of one end-to-end layer, with the two
// modes it may take: the starting one, then the one that needs an evidence
// basis.
type auditLayerMode struct {
	layer string
	mode  string
	basis []string
	modes [2]string
}

// auditModeTest is the name under which MethodDefinition.Tests states the
// mode of an end-to-end layer: audit_l1_mode, audit_lineup_mode and
// audit_l0_mode.
func auditModeTest(layer string) string {
	return "audit_" + layer + "_mode"
}

// layerModes are the modes of the L1, LINEUP and L0 layers.
func (a AuditSuite) layerModes() []auditLayerMode {
	return []auditLayerMode{
		{LayerL1, a.L1.Evidence, a.L1.EvidenceBasis, [2]string{AuditModeFlagOnly, AuditModeHard}},
		{LayerLineup, a.Lineup.Evidence, a.Lineup.EvidenceBasis, [2]string{AuditModeAdvisory, AuditModeScored}},
		{LayerL0, a.L0.Evidence, a.L0.EvidenceBasis, [2]string{AuditModeFlagOnly, AuditModeHard}},
	}
}

// parseEvidenceBasis reads an evidence basis entry "eval:<id>@<log index>"
// written in its one canonical form.
func parseEvidenceBasis(entry string) (id, logIndex int64, ok bool) {
	rest, prefixed := strings.CutPrefix(entry, "eval:")
	idText, indexText, separated := strings.Cut(rest, "@")
	id, idErr := strconv.ParseInt(idText, 10, 64)
	logIndex, indexErr := strconv.ParseInt(indexText, 10, 64)
	ok = prefixed && separated && idErr == nil && indexErr == nil && id > 0 && logIndex >= 0 &&
		entry == "eval:"+strconv.FormatInt(id, 10)+"@"+strconv.FormatInt(logIndex, 10)
	return id, logIndex, ok
}

// Validate checks the audit suite on its own: the layer modes and the form
// of their evidence bases, the schedule fractions, the counts, the L1
// strings, the results digest scheme and the evaluation keys and criteria.
// ActivateMethod checks the evidence bases against the stored evaluations.
func (a AuditSuite) Validate() error {
	inUnit := func(x float64) bool { return x >= 0 && x <= 1 }
	window := func(w [2]float64) bool { return inUnit(w[0]) && inUnit(w[1]) && w[0] < w[1] }
	l1Windows := true
	for i, w := range a.Schedule.L1Placement {
		l1Windows = l1Windows && window(w) && (i == 0 || a.Schedule.L1Placement[i-1][1] <= w[0])
	}
	excluded := true
	for _, id := range a.L1.ExcludeOnE2E {
		_, known := probe.L1StringByID(id)
		excluded = excluded && known
	}
	allowed := 0
	for _, s := range probe.L1Strings {
		if !slices.Contains(a.L1.ExcludeOnE2E, s.ID) {
			allowed++
		}
	}
	// Every float comparison is written so that NaN fails it.
	checks := []suiteCheck{
		{"audit.schedule.l1_placement", l1Windows},
		{"audit.schedule.lineup_placement", window(a.Schedule.LineupPlacement)},
		{"audit.schedule.l0_placement", window(a.Schedule.L0Placement)},
		{"audit.schedule.stream_share", inUnit(a.Schedule.StreamShare)},
		{"audit.schedule.kbf_min_gap_seconds", a.Schedule.KBFMinGapSeconds >= 1},
		{"audit.schedule.max_attempts", a.Schedule.MaxAttempts >= 1},
		{"audit.l1.exclude_on_e2e", excluded},
		{"audit.l1.strings_per_round", a.L1.StringsPerRound >= 1 && a.L1.StringsPerRound <= allowed},
		{"audit.lineup.spare_turns", a.Lineup.SpareTurns >= 1},
		{"audit.lineup.window_seconds", a.Lineup.WindowSeconds >= 1},
		{"audit.purity.min_answers", a.Purity.MinAnswers >= 1},
		{"audit.purity.usage_missing_rate", inUnit(a.Purity.UsageMissingRate)},
		{"audit.purity.request_error_rate", inUnit(a.Purity.RequestErrorRate)},
		{"audit.purity.reasoning_ref_min_rate", inUnit(a.Purity.ReasoningRefMinRate)},
		{"audit.purity.output_tol_tokens", a.Purity.OutputTolTokens >= 0},
		{"audit.purity.output_mismatch_rate", inUnit(a.Purity.OutputMismatchRate)},
		{"audit.purity.cache_suspect_min", a.Purity.CacheSuspectMin >= 1},
		{"audit.purity.cache_suspect_max_prompt", a.Purity.CacheSuspectMaxPrompt >= 1},
		{"audit.attribution.alpha", a.Attribution.Alpha > 0 && !math.IsInf(a.Attribution.Alpha, 1)},
		{"audit.triggers.confirm_delay_minutes", a.Triggers.ConfirmDelayMinutes[0] >= 0 && a.Triggers.ConfirmDelayMinutes[0] <= a.Triggers.ConfirmDelayMinutes[1]},
		{"audit.triggers.confirm_max_per_review", a.Triggers.ConfirmMaxPerReview >= 1},
		{"audit.triggers.layer_flag_cooldown_hours", a.Triggers.LayerFlagCooldownHours >= 1},
		{"audit.triggers.review_recheck.reuse_hours", a.Triggers.ReviewRecheck == nil || a.Triggers.ReviewRecheck.ReuseHours >= 1},
		{"audit.interval.state_window_min_days", a.Interval == nil || a.Interval.StateWindowMinDays >= 1},
		{"audit.interval.per_interval", a.Interval == nil || a.Interval.PerInterval >= 1},
		{"audit.interval.slack_days", a.Interval == nil || a.Interval.SlackDays >= 0},
		{"audit.drift.kbf_passes", a.Drift.KBFPasses >= 1},
		{"audit.drift.fc_fraction", a.Drift.FCFraction > 0 && a.Drift.FCFraction <= 1},
		{"audit.channel_diag.l1_rounds", a.ChannelDiag.L1Rounds >= 1},
		{"audit.channel_diag.kbf_rounds", a.ChannelDiag.KBFRounds >= 1},
		{"audit.channel_diag.fc_samples", a.ChannelDiag.FCSamples >= 1},
		{"audit.results_hash", a.ResultsHash == ResultsDigestSchemeV1},
		{"audit.filler_rule", (a.FillerRule == nil) == (a.Fillers == "none") &&
			(a.FillerRule == nil || a.Fillers == AuditFillersGeneratedCorpus)},
		{"audit.filler_rule.max_output_tokens", a.FillerRule == nil ||
			a.FillerRule.MaxOutputTokens >= fillerMinOutputTokens && a.FillerRule.MaxOutputTokens <= fillerMaxOutputTokens},
	}
	for _, l := range a.layerModes() {
		// A layer in its starting mode cites no basis: nothing would check
		// one, and the public method record must not show an unchecked one.
		basisOK := (l.mode == l.modes[0] && len(l.basis) == 0) || (l.mode == l.modes[1] && len(l.basis) > 0)
		for _, entry := range l.basis {
			_, _, ok := parseEvidenceBasis(entry)
			basisOK = basisOK && ok
		}
		checks = append(checks,
			suiteCheck{"audit." + l.layer + ".evidence", l.mode == l.modes[0] || l.mode == l.modes[1]},
			suiteCheck{"audit." + l.layer + ".evidence_basis", basisOK})
	}
	if err := firstFailedCheck(checks); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(a.Evaluation)) {
		if _, _, err := parseEvalKeyBase(key); err != nil {
			return err
		}
		if _, err := ParseEvalCriterion(a.Evaluation[key]); err != nil {
			return err
		}
	}
	return nil
}

// checkEvidenceBasis checks every evidence basis entry of a hard or scored
// layer against the stored evaluation it cites: the honest result of that
// layer (scenario honest/<layer>) imported from the spec §13.1 end-to-end
// evaluation, logged at the cited index, with no detection in at least 50
// runs. A calibration result or a hand-typed entry cannot pass.
func (a AuditSuite) checkEvidenceBasis() error {
	for _, l := range a.layerModes() {
		if l.mode != l.modes[1] {
			continue
		}
		for _, entry := range l.basis {
			id, logIndex, _ := parseEvidenceBasis(entry)
			row, err := model.GetFpEvalResult(id)
			if err != nil {
				return err
			}
			var detail struct {
				Source string `json:"source"`
			}
			problem := ""
			switch {
			case row == nil:
				problem = "no such evaluation result"
			case row.Scenario != evalScenarioHonest+"/"+l.layer:
				problem = "it is not the honest evaluation of this layer"
			case row.Detections != 0 || row.N < evalBasisMinRuns:
				problem = fmt.Sprintf("it must show no detection in at least %d runs", evalBasisMinRuns)
			case row.LogIndex < 0 || row.LogIndex != logIndex:
				problem = "it is not logged at that index"
			case common.UnmarshalJsonStr(row.Detail, &detail) != nil || detail.Source != EvalSourceE2EEvaluation:
				problem = "it is not an imported end-to-end evaluation"
			}
			if problem != "" {
				return fmt.Errorf("fingerprint: evidence basis %s of the %s mode of audit.%s does not hold: %s", entry, l.mode, l.layer, problem)
			}
		}
	}
	return nil
}

// PassiveSuite is the passive observation of relayed traffic: which replies
// are checked, how usage and request ids are classified, the windows, and
// the thresholds of the detectors. Its values are constants of the method;
// a change is a new method version.
type PassiveSuite struct {
	Version string `json:"version"`
	// Eligibility names the frozen rules of which relayed replies get a
	// token check.
	Eligibility string `json:"eligibility"`
	// UsageRule: a zero usage in the final upstream format is missing.
	UsageRule string `json:"usage_rule"`
	// RequestIDClass names the grammar of the upstream request id class;
	// RequestIDHeaders are its headers, in the order they are checked.
	RequestIDClass     string             `json:"request_id_class"`
	RequestIDHeaders   []string           `json:"request_id_headers"`
	CurrentHours       int                `json:"current_hours"`
	ReferenceHours     int                `json:"reference_hours"`
	AlarmCooldownHours int                `json:"alarm_cooldown_hours"`
	FlagTTLHours       int                `json:"flag_ttl_hours"`
	Token              PassiveTokenRule   `json:"token"`
	Latency            PassiveLatencyRule `json:"latency"`
	Purity             PassivePurityRule  `json:"purity"`
}

// PassiveTokenRule is the tokenizer mismatch detector: a binomial test of
// the share of checked replies whose usage differs from the local count.
type PassiveTokenRule struct {
	FramingMinL1Agree int     `json:"framing_min_l1_agree"`
	MaxTextBytes      int     `json:"max_text_bytes"`
	P0                float64 `json:"p0"`
	Alpha             float64 `json:"alpha"`
	MinChecked        int     `json:"min_checked"`
	MinMismatches     int     `json:"min_mismatches"`
	OffsetShare       float64 `json:"offset_share"`
	DeltaClip         int     `json:"delta_clip"`
}

// PassiveLatencyRule is the latency detector: histogram edges and the
// G-test, JS-divergence and coefficient-of-variation limits.
type PassiveLatencyRule struct {
	HistVersion         string    `json:"hist_version"`
	TTFTEdgesMs         []float64 `json:"ttft_edges_ms"`
	LatencyEdgesMs      []float64 `json:"latency_edges_ms"`
	TPSEdges            []float64 `json:"tps_edges"`
	MinGenMillis        int       `json:"min_gen_millis"`
	MinCompletionTokens int       `json:"min_completion_tokens"`
	MinCurrent          int       `json:"min_current"`
	MinReference        int       `json:"min_reference"`
	PoolMinExpected     float64   `json:"pool_min_expected"`
	Alpha               float64   `json:"alpha"`
	JSMinBits           float64   `json:"js_min_bits"`
	TTFTCVMin           float64   `json:"ttft_cv_min"`
	TTFTCVRatio         float64   `json:"ttft_cv_ratio"`
	TPSCVMin            float64   `json:"tps_cv_min"`
	TPSCVRatio          float64   `json:"tps_cv_ratio"`
}

// PassivePurityRule is the detector of disappearing prompt caching,
// reasoning and usage.
type PassivePurityRule struct {
	CacheMinPromptTokens int     `json:"cache_min_prompt_tokens"`
	RefMinRate           float64 `json:"ref_min_rate"`
	MinReference         int     `json:"min_reference"`
	MinCurrent           int     `json:"min_current"`
	Alpha                float64 `json:"alpha"`
	UsageMissingRate     float64 `json:"usage_missing_rate"`
	UsageMissingMin      int     `json:"usage_missing_min"`
}

// passiveTTFTEdgesMs are the first-token latency histogram edges of
// version v1, in milliseconds: geometric steps of √2 from 50 ms.
var passiveTTFTEdgesMs = []float64{50, 71, 100, 141, 200, 283, 400, 566, 800, 1131, 1600, 2263, 3200, 4525, 6400, 9051, 12800, 18102, 25600, 36204, 51200, 72408, 102400, 144815, 204800}

// DefaultPassiveSuite is the passive suite of the current method.
func DefaultPassiveSuite() PassiveSuite {
	return PassiveSuite{
		Version:            "passive-v1",
		Eligibility:        "openai_chat_text_v1",
		UsageRule:          "zero_usage_missing_final_format_v1",
		RequestIDClass:     "rid-class-v1",
		RequestIDHeaders:   relaycommon.UpstreamRequestIDHeaders(),
		CurrentHours:       24,
		ReferenceHours:     168,
		AlarmCooldownHours: 24,
		FlagTTLHours:       72,
		Token: PassiveTokenRule{
			FramingMinL1Agree: 10,
			MaxTextBytes:      65536,
			P0:                0.02,
			Alpha:             0.01,
			MinChecked:        30,
			MinMismatches:     3,
			OffsetShare:       0.8,
			DeltaClip:         64,
		},
		Latency: PassiveLatencyRule{
			HistVersion:         "v1",
			TTFTEdgesMs:         slices.Clone(passiveTTFTEdgesMs),
			LatencyEdgesMs:      append(slices.Clone(passiveTTFTEdgesMs), 289631, 409600, 579262),
			TPSEdges:            []float64{1, 1.414, 2, 2.828, 4, 5.657, 8, 11.31, 16, 22.63, 32, 45.25, 64, 90.51, 128, 181, 256, 362, 512, 724.1, 1024},
			MinGenMillis:        200,
			MinCompletionTokens: 32,
			MinCurrent:          100,
			MinReference:        300,
			PoolMinExpected:     5,
			Alpha:               0.001,
			JSMinBits:           0.10,
			TTFTCVMin:           1.5,
			TTFTCVRatio:         2.0,
			TPSCVMin:            0.6,
			TPSCVRatio:          1.5,
		},
		Purity: PassivePurityRule{
			CacheMinPromptTokens: 1024,
			RefMinRate:           0.2,
			MinReference:         50,
			MinCurrent:           30,
			Alpha:                0.001,
			UsageMissingRate:     0.5,
			UsageMissingMin:      20,
		},
	}
}

// passiveMaxTextBytes bounds the reply text one token check may count.
const passiveMaxTextBytes = 1 << 20

// Validate checks the passive suite: histogram edges finite and strictly
// increasing, significance levels in (0, 0.5], P0 in (0, 0.5), rates in
// (0, 1], counts and hours at least 1, and at most 1 MiB of text per token
// check.
func (p PassiveSuite) Validate() error {
	increasing := func(edges []float64) bool {
		for i, e := range edges {
			if math.IsNaN(e) || math.IsInf(e, 0) || i > 0 && !(edges[i-1] < e) {
				return false
			}
		}
		return len(edges) > 0
	}
	alpha := func(x float64) bool { return x > 0 && x <= 0.5 }
	rate := func(x float64) bool { return x > 0 && x <= 1 }
	positive := func(x float64) bool { return x > 0 && !math.IsInf(x, 1) }
	// Every float comparison is written so that NaN fails it.
	return firstFailedCheck([]suiteCheck{
		{"passive.current_hours", p.CurrentHours >= 1},
		{"passive.reference_hours", p.ReferenceHours >= 1},
		{"passive.alarm_cooldown_hours", p.AlarmCooldownHours >= 1},
		{"passive.flag_ttl_hours", p.FlagTTLHours >= 1},
		{"passive.token.framing_min_l1_agree", p.Token.FramingMinL1Agree >= 1},
		{"passive.token.max_text_bytes", p.Token.MaxTextBytes >= 1 && p.Token.MaxTextBytes <= passiveMaxTextBytes},
		{"passive.token.p0", p.Token.P0 > 0 && p.Token.P0 < 0.5},
		{"passive.token.alpha", alpha(p.Token.Alpha)},
		{"passive.token.min_checked", p.Token.MinChecked >= 1},
		{"passive.token.min_mismatches", p.Token.MinMismatches >= 1},
		{"passive.token.offset_share", rate(p.Token.OffsetShare)},
		{"passive.token.delta_clip", p.Token.DeltaClip >= 1},
		{"passive.latency.ttft_edges_ms", increasing(p.Latency.TTFTEdgesMs)},
		{"passive.latency.latency_edges_ms", increasing(p.Latency.LatencyEdgesMs)},
		{"passive.latency.tps_edges", increasing(p.Latency.TPSEdges)},
		{"passive.latency.min_gen_millis", p.Latency.MinGenMillis >= 1},
		{"passive.latency.min_completion_tokens", p.Latency.MinCompletionTokens >= 1},
		{"passive.latency.min_current", p.Latency.MinCurrent >= 1},
		{"passive.latency.min_reference", p.Latency.MinReference >= 1},
		{"passive.latency.pool_min_expected", positive(p.Latency.PoolMinExpected)},
		{"passive.latency.alpha", alpha(p.Latency.Alpha)},
		{"passive.latency.js_min_bits", rate(p.Latency.JSMinBits)},
		{"passive.latency.ttft_cv_min", positive(p.Latency.TTFTCVMin)},
		{"passive.latency.ttft_cv_ratio", positive(p.Latency.TTFTCVRatio)},
		{"passive.latency.tps_cv_min", positive(p.Latency.TPSCVMin)},
		{"passive.latency.tps_cv_ratio", positive(p.Latency.TPSCVRatio)},
		{"passive.purity.cache_min_prompt_tokens", p.Purity.CacheMinPromptTokens >= 1},
		{"passive.purity.ref_min_rate", rate(p.Purity.RefMinRate)},
		{"passive.purity.min_reference", p.Purity.MinReference >= 1},
		{"passive.purity.min_current", p.Purity.MinCurrent >= 1},
		{"passive.purity.alpha", alpha(p.Purity.Alpha)},
		{"passive.purity.usage_missing_rate", rate(p.Purity.UsageMissingRate)},
		{"passive.purity.usage_missing_min", p.Purity.UsageMissingMin >= 1},
	})
}

// CurrentMethodDefinition is the method the settings s describe now: the
// default thresholds with the significance levels of s, the current probe
// suite and the sample sizes of s, with the default audit and passive
// suites, whose values no setting changes. A nil s reads the current
// settings. The Version is empty; ActivateMethod assigns it.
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
	audit, passive := DefaultAuditSuite(), DefaultPassiveSuite()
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
			// The end-to-end layer modes, stated again by the audit suite's
			// evidence fields (ActivateMethod refuses a mismatch).
			auditModeTest(LayerL1):     audit.L1.Evidence,
			auditModeTest(LayerLineup): audit.Lineup.Evidence,
			auditModeTest(LayerL0):     audit.L0.Evidence,
			"attribution":              "fc_multinomial_laplace1_softmax",
			"monitor_reset":            "after_conclusive_alarm_confirm",
			"bh_timing":                "provisional_final_utc_day",
			"passive_token":            "binomial_upper_tail_p0",
			"passive_latency":          "g_test_pooled_js_floor_cv_ratio",
			"passive_purity":           "zero_run_wilson_lower",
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
				HonestInconclusiveMax: suiteHonestInconclusiveMax,
			},
			Audit:   &audit,
			Passive: &passive,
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
// The audit and passive suites, when present, must validate. A hard or
// scored end-to-end layer mode must rest on imported honest evaluations
// (checkEvidenceBasis), and the tests must state each layer's mode.
//
// Two activations at the same moment, for example on two nodes, cannot
// both win: the version name is unique, and the loser retries with the
// next name (or returns the winner when it carried the same definition).
func ActivateMethod(def MethodDefinition, now int64) (*model.FpMethodVersion, error) {
	var lastErr error
	for attempt := range methodActivationMaxAttempts {
		versions, err := model.ListFpMethodVersions()
		if err != nil {
			return nil, err
		}
		version, existing, err := nextMethodVersion(def, versions, now)
		if err != nil || existing {
			return version, err
		}
		// Once the transparency log exists, the version takes effect only
		// together with its method entry, appended in the activation
		// transaction.
		lastErr = model.ActivateFpMethodVersionTx(version, func(tx *gorm.DB) (int64, error) {
			state, err := model.GetFpLogState(tx)
			if err != nil || state == nil {
				return model.FpLogIndexNone, err
			}
			a, err := newMethodAppend(version, supersededMethodVersion(versions, version.Id))
			if err != nil {
				return 0, err
			}
			entry, err := AppendLogEntryTx(tx, a)
			return entry.Index, err
		})
		if lastErr == nil {
			// A genesis that committed meanwhile did not see this version.
			if _, err := ReconcileLog(context.Background()); err != nil {
				common.SysError(common.LogText("fingerprint method version %s is active but not logged yet: %s", version.Version, err.Error()))
			}
			return version, nil
		}
		if model.IsFpLogRetryable(lastErr) {
			// A concurrent log append won the race: back off, then retry.
			if err := waitLogRetry(context.Background(), attempt); err != nil {
				return nil, err
			}
			continue
		}
		// A concurrent activation that took this name makes the insert fail
		// on the unique index; anything else is a real error.
		taken, err := model.GetFpMethodVersion(version.Version)
		if err != nil || taken == nil {
			return nil, lastErr
		}
	}
	return nil, fmt.Errorf("fingerprint: could not activate a new method version: %w", lastErr)
}

// nextMethodVersion checks def and returns the version ActivateMethod would
// store for it, given the stored versions: the active version itself
// (existing) when def apart from its name equals it, otherwise a new,
// unstored version "v<N+1>" activated at now, where N is the highest
// version number so far.
func nextMethodVersion(def MethodDefinition, versions []model.FpMethodVersion, now int64) (*model.FpMethodVersion, bool, error) {
	if err := def.Thresholds.Validate(); err != nil {
		return nil, false, err
	}
	if def.Suite.TemplateVersion == "" || len(def.Tests) == 0 {
		return nil, false, errors.New("fingerprint: a method definition needs a template version and its tests")
	}
	if err := def.checkBatchSizes(); err != nil {
		return nil, false, err
	}
	// Written so that NaN fails it.
	cal := def.Suite.Calibration
	if m := cal.HonestInconclusiveMax; !(m >= 0 && m <= 1) {
		return nil, false, firstFailedCheck([]suiteCheck{{"calibration.honest_inconclusive_max", false}})
	}
	// The acceptance gate needs the upper 95% bound of the honest
	// false-positive rate within HonestFPRFactor·α_audit: with too few honest
	// simulated audits not even zero false positives show it (fewer than 199
	// at the default α_audit 0.01 and factor 1.5), and no baseline could
	// activate after the registration spent its budget.
	if cal.HonestInconclusiveMax > 0 && !(stats.ClopperPearsonUpper(0, cal.HonestRuns, calibrationConf) <= cal.HonestFPRFactor*def.Thresholds.AlphaAudit) {
		return nil, false, firstFailedCheck([]suiteCheck{{"calibration.honest_runs", false}})
	}
	if def.Suite.Passive != nil {
		if err := def.Suite.Passive.Validate(); err != nil {
			return nil, false, err
		}
	}
	if audit := def.Suite.Audit; audit != nil {
		if err := audit.Validate(); err != nil {
			return nil, false, err
		}
		for _, l := range audit.layerModes() {
			if name := auditModeTest(l.layer); def.Tests[name] != l.mode {
				return nil, false, fmt.Errorf("fingerprint: test %s must state %q, the mode of audit.%s", name, l.mode, l.layer)
			}
		}
		if err := audit.checkEvidenceBasis(); err != nil {
			return nil, false, err
		}
	}
	next := 1
	for i := range versions {
		if versions[i].Status == model.FpMethodStatusActive {
			def.Version = versions[i].Version
			canonical, err := CanonicalJSON(def)
			if err != nil {
				return nil, false, err
			}
			if bytes.Equal(canonical, []byte(versions[i].Definition)) {
				return &versions[i], true, nil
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
		return nil, false, err
	}
	thresholds, err := CanonicalJSON(def.Thresholds)
	if err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256(canonical)
	return &model.FpMethodVersion{
		Version:     def.Version,
		SuiteHash:   hex.EncodeToString(sum[:]),
		Definition:  model.LongText(canonical),
		Thresholds:  string(thresholds),
		Status:      model.FpMethodStatusActive,
		ActivatedAt: now,
		CreatedAt:   now,
		LogIndex:    model.FpLogIndexNone,
	}, false, nil
}
