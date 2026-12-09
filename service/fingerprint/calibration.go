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
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// Calibration (spec §8.2, §8.3) measures what the method does
// with the registered model before any audit runs: simulated audits are
// resampled from the answers a registration stored, never sent upstream,
// and judged exactly as an audit is (judge.Decide over the KBF and FC
// layers, with L1 as hard evidence unless the method's audit suite makes L1
// flag_only; LINEUP needs live reference answers and L0 vendor-native
// answers, so neither is simulated and their modes change nothing here).
//
//   - honest: the audited answers come from the target's own fresh pools
//     (KBF fresh passes, FC holdout answers), so every REJECT is a false
//     positive; the method is accepted when the combined rate is at most
//     HonestFPRFactor·α_audit (spec §17 phase 1);
//   - substitution: every answer comes from one discriminator presented as
//     the target, giving one row of the distinguishability matrix (spec
//     §8.4);
//   - mix: every simulated request is answered by the discriminator with
//     probability ε, independently, giving the detection curve and the bias
//     and interval coverage of ε̂ (judge.EstimateMix, from the per-answer
//     disagreement rates R0 and G1);
//   - mix_sticky: the same with sticky routing: one
//     backend draw per run of StickyRunLength consecutive requests in the
//     order the simulated audit sends them (L1 rounds, KBF round 1, KBF
//     round 2, then the FC answers question by question). The interval of ε̂
//     assumes requests are not sticky-routed; this variant reports how far
//     its coverage falls when they are.
//
// Every scenario draws from its own stream, Deps.NewRand("calibration",
// scope, scenario, ...), so the report is reproducible from the seed and
// the stored answers. A real audit sends every answer as a fresh request,
// so within one simulated audit a source's answers to an FC question are
// drawn without replacement from its pool, and the second KBF round avoids
// the first round's answer; only an FC pool with fewer than AuditSamples
// answers is drawn with replacement, and each scenario counts how often
// that happened. The pools are finite and every simulated audit draws from
// the same ones, so simulated audits are not independent and the report
// lists the pool sizes.

// calibrationL1StringsPerRound is how many L1 strings one audit round sends
// (spec §7.2 v2: 6 of the 12).
const calibrationL1StringsPerRound = 6

// calibrationConf is the confidence of the Clopper–Pearson intervals of the
// report (spec §8.2 item 4).
const calibrationConf = 0.95

// Calibration scenarios.
const (
	scenarioHonest       = "honest"
	scenarioSubstitution = "substitution"
	scenarioMix          = "mix"
	scenarioMixSticky    = "mix_sticky"
	layerCombined        = "combined"
)

// KBFAnswer is one stored KBF answer: valid, and if so whether it matched
// the item's reference value.
type KBFAnswer struct {
	Valid bool `json:"valid"`
	Match bool `json:"match"`
}

// KBFPool is the KBF data of a calibration: p0, the batches (item ids), the
// questions per request, and the target's honest answers per item in pass
// order. KSelf and NSelf give the fallback of R0 when the pool holds no
// valid honest answer.
type KBFPool struct {
	P0              float64                `json:"p0"`
	KSelf           int                    `json:"k_self"`
	NSelf           int                    `json:"n_self"`
	ItemsPerRequest int                    `json:"items_per_request"`
	Batches         [][]string             `json:"batches"`
	Honest          map[string][]KBFAnswer `json:"honest"`
}

// FCPool is the FC data of a calibration: the batches (question ids), each
// question's categories, column layout (probe.FCQuestion.Separate) and
// reference counts (in category order, "other" last), and the categories of
// the target's honest answers.
type FCPool struct {
	Batches    [][]string          `json:"batches"`
	Categories map[string][]string `json:"categories"`
	Separate   map[string]int      `json:"separate"`
	Reference  map[string][]int    `json:"reference"`
	Honest     map[string][]string `json:"honest"`
}

// SubstitutePool is one discriminator's data: its L1 vector (nil when
// unknown) and its answers presented as the target's: KBF answers judged
// against the target's reference values, and FC answer categories.
type SubstitutePool struct {
	ReferenceID int64                  `json:"reference_id"`
	ModelKey    string                 `json:"model_key"`
	Family      string                 `json:"family"`
	L1          judge.L1Vector         `json:"l1,omitempty"`
	KBF         map[string][]KBFAnswer `json:"kbf"`
	FC          map[string][]string    `json:"fc"`
}

// CalibrationInput is everything a calibration resamples. Scope names the
// random streams (a run uses "run:<id>"). L1 is the target's vector (nil
// without the L1 layer); KBF or FC may be nil, not both.
type CalibrationInput struct {
	Scope       string           `json:"scope"`
	ModelKey    string           `json:"model_key"`
	Family      string           `json:"family"`
	L1          judge.L1Vector   `json:"l1,omitempty"`
	KBF         *KBFPool         `json:"kbf,omitempty"`
	FC          *FCPool          `json:"fc,omitempty"`
	Substitutes []SubstitutePool `json:"substitutes"`
}

// CalibrationReport is the calibration of one baseline
// (fp_baselines.calibration). Rates are shares of simulated audits with
// Clopper–Pearson 95% intervals. R0 is the honest per-answer KBF
// disagreement rate the ε̂ of the mix scenarios uses. Mix holds the mixing
// control with independent routing and MixSticky the same with sticky
// routing. Notes are snake_case codes, some followed by ':' and a reference
// id; fc_drawn_with_replacement (honest) and fc_drawn_with_replacement:<id>
// (substitute) say that some FC pool of that source held fewer answers than
// an audit asks for, so its answers were drawn with replacement.
type CalibrationReport struct {
	MethodVersion string                `json:"method_version"`
	BaselineID    int64                 `json:"baseline_id"`
	Scope         string                `json:"scope"`
	AlphaAudit    float64               `json:"alpha_audit"`
	Pools         CalibrationPools      `json:"pools"`
	R0            float64               `json:"r0"`
	Honest        CalibrationScenario   `json:"honest"`
	Substitution  []CalibrationScenario `json:"substitution"`
	Mix           []CalibrationScenario `json:"mix"`
	MixSticky     []CalibrationScenario `json:"mix_sticky"`
	Acceptance    CalibrationAcceptance `json:"acceptance"`
	// FCFPR is the honest FC false-positive rate: the share of the audits
	// whose FC layer was valid that had p_fc < α_audit. Spec §8.3 asks for
	// twice the FC reference samples when it exceeds
	// FCDoublingAlphaFactor·α_audit (FCReferenceDoublingNeeded). The flag
	// needs enough valid FC layers that a rate at the limit would show at
	// least one false positive with 95% probability; with fewer, the report
	// notes fc_runs_insufficient instead. FCFPRUpper95, its one-sided 95%
	// Clopper–Pearson upper bound, is informational: with 200 simulated
	// audits a single false positive already puts it above 2α, so it cannot
	// tell an adequate layer from an inadequate one.
	FCFPR                     float64 `json:"fc_fpr"`
	FCFPRUpper95              float64 `json:"fc_fpr_upper95"`
	FCReferenceDoublingNeeded bool    `json:"fc_reference_doubling_needed"`
	// Distinguish maps a discriminator's model key to its substitution
	// detection rate: the target's row of the distinguishability matrix.
	// Two discriminators of one model (an official and an OpenRouter
	// source) keep the lower rate, the conservative one for the matrix.
	Distinguish map[string]float64 `json:"distinguish"`
	Notes       []string           `json:"notes"`
}

// CalibrationPools are the sizes of the resampled pools.
type CalibrationPools struct {
	KBFItems         int `json:"kbf_items"`
	KBFBatches       int `json:"kbf_batches"`
	KBFHonestAnswers int `json:"kbf_honest_answers"`
	FCQuestions      int `json:"fc_questions"`
	FCBatches        int `json:"fc_batches"`
	FCHonestAnswers  int `json:"fc_honest_answers"`
	Substitutes      int `json:"substitutes"`
	L1Strings        int `json:"l1_strings"`
}

// CalibrationScenario summarizes the simulated audits of one scenario.
// Rejections counts REJECT results (false positives for honest, detections
// otherwise) and Rate is their share, the combined rate; PassRate and
// InconclusiveRate are the shares of the other two results. HardEvidence
// counts the rejections with hard evidence (L1 in its hard mode). Layers
// holds "kbf", "fc" and "combined" (p_audit of the audits with a valid
// layer), each with its own rate of p-values below α_audit. StickyRun is
// the number of consecutive requests that share one backend draw in a
// mix_sticky scenario (0: every request is drawn on its own).
type CalibrationScenario struct {
	Scenario         string                      `json:"scenario"`
	ReferenceID      int64                       `json:"reference_id,omitempty"`
	ModelKey         string                      `json:"model_key,omitempty"`
	Epsilon          float64                     `json:"epsilon"`
	StickyRun        int                         `json:"sticky_run,omitempty"`
	Runs             int                         `json:"runs"`
	Rejections       int                         `json:"rejections"`
	Rate             float64                     `json:"rate"`
	CILo             float64                     `json:"ci_lo"`
	CIHi             float64                     `json:"ci_hi"`
	PassRate         float64                     `json:"pass_rate"`
	InconclusiveRate float64                     `json:"inconclusive_rate"`
	HardEvidence     int                         `json:"hard_evidence"`
	Results          map[string]int              `json:"results"`
	Layers           map[string]CalibrationLayer `json:"layers"`
	// FCTestedMean is the mean number of FC questions an audit could test,
	// and FCSingleColumnMean the mean number of them whose collapsed table
	// had a single non-empty column (judge.FCSingleColumn: counted toward
	// fc_min_questions with p_j = 1, left out of the combination); the
	// difference is the mean number of questions combined into p_fc.
	FCTestedMean       float64 `json:"fc_tested_mean"`
	FCSingleColumnMean float64 `json:"fc_single_column_mean"`
	// FCQuestionsDrawn is the number of FC questions over all the simulated
	// audits and FCWithReplacement the number of them whose answers were,
	// at least in part, drawn with replacement because the answering pool
	// held fewer than AuditSamples answers; the answers of every other
	// question were drawn without replacement, as fresh requests are.
	FCQuestionsDrawn  int             `json:"fc_questions_drawn"`
	FCWithReplacement int             `json:"fc_with_replacement"`
	Mix               *CalibrationMix `json:"mix,omitempty"`

	values calibrationValues
}

// CalibrationLayer is one layer's p-values across a scenario's audits:
// Valid audits had the layer valid, BelowAlpha of them had p < α_audit,
// Rate = BelowAlpha / runs with its interval, and the quantiles describe
// the valid p-values.
type CalibrationLayer struct {
	Valid      int     `json:"valid"`
	BelowAlpha int     `json:"below_alpha"`
	Rate       float64 `json:"rate"`
	CILo       float64 `json:"ci_lo"`
	CIHi       float64 `json:"ci_hi"`
	PMin       float64 `json:"p_min"`
	P05        float64 `json:"p05"`
	PMedian    float64 `json:"p_median"`
	PMean      float64 `json:"p_mean"`
	P95        float64 `json:"p95"`
	PMax       float64 `json:"p_max"`
}

// CalibrationMix is how ε̂ (judge.EstimateMix) behaved in a mix scenario:
// the per-answer disagreement rates G1 (substitute) and R0 (honest) used,
// the audits with a valid estimate, its mean, bias against ε, the share of
// intervals covering ε and their mean width.
type CalibrationMix struct {
	G1        float64 `json:"g1"`
	R0        float64 `json:"r0"`
	Valid     int     `json:"valid"`
	EpsMean   float64 `json:"eps_mean"`
	Bias      float64 `json:"bias"`
	Coverage  float64 `json:"coverage"`
	WidthMean float64 `json:"width_mean"`
}

// CalibrationAcceptance is the phase-1 acceptance of the honest control
// (spec §17): HonestFPROK says whether the combined false-positive rate FPR
// is at most MaxFPR = HonestFPRFactor·α_audit, the spec's point-estimate
// criterion. FPRUpper95 is the one-sided 95% Clopper–Pearson upper bound of
// that rate, stored with Upper95OK (the bound within MaxFPR) because a
// finite number of simulated audits cannot show more than that.
//
// Gate is the calibration acceptance gate of baseline activation, set when
// the method's calibration suite has honest_inconclusive_max (an operator
// decision beyond the phase-2 design).
type CalibrationAcceptance struct {
	MaxFPR      float64          `json:"max_fpr"`
	FPR         float64          `json:"fpr"`
	FPRUpper95  float64          `json:"fpr_upper95"`
	HonestFPROK bool             `json:"honest_fpr_ok"`
	Upper95OK   bool             `json:"upper95_ok"`
	Gate        *CalibrationGate `json:"gate,omitempty"`
}

// CalibrationGate is the acceptance a baseline needs to activate: HonestFPROK
// and Upper95OK, and an honest INCONCLUSIVE share InconclusiveRate of at most
// MaxInconclusive (InconclusiveOK). Accepted says whether all three hold;
// Failed lists the failed criteria with their numbers, as
// "<criterion>=<value>><limit>" with criterion honest_fpr,
// honest_fpr_upper95 or honest_inconclusive.
type CalibrationGate struct {
	MaxInconclusive  float64  `json:"max_inconclusive"`
	InconclusiveRate float64  `json:"inconclusive_rate"`
	InconclusiveOK   bool     `json:"inconclusive_ok"`
	Accepted         bool     `json:"accepted"`
	Failed           []string `json:"failed"`
}

// newCalibrationGate is the acceptance gate of a calibration whose honest
// false-positive criteria are a and whose honest simulated audits ended
// INCONCLUSIVE at inconclusiveRate, under the limit maxInconclusive.
func newCalibrationGate(a CalibrationAcceptance, inconclusiveRate, maxInconclusive float64) *CalibrationGate {
	gate := &CalibrationGate{MaxInconclusive: maxInconclusive, InconclusiveRate: inconclusiveRate, Failed: []string{}}
	gate.InconclusiveOK = inconclusiveRate <= maxInconclusive
	for _, c := range []struct {
		name         string
		ok           bool
		value, limit float64
	}{
		{"honest_fpr", a.HonestFPROK, a.FPR, a.MaxFPR},
		{"honest_fpr_upper95", a.Upper95OK, a.FPRUpper95, a.MaxFPR},
		{"honest_inconclusive", gate.InconclusiveOK, inconclusiveRate, maxInconclusive},
	} {
		if !c.ok {
			gate.Failed = append(gate.Failed, fmt.Sprintf("%s=%.4f>%.4f", c.name, c.value, c.limit))
		}
	}
	gate.Accepted = len(gate.Failed) == 0
	return gate
}

// errBaselineNotAccepted is the console message of a registered baseline
// left partial by the calibration acceptance gate.
const errBaselineNotAccepted = "Baseline {{id}} was not activated: its calibration failed the acceptance ({{criteria}})"

// baselineNotAcceptedMessage is errBaselineNotAccepted for baseline id and
// the gate's failed criteria.
func baselineNotAcceptedMessage(id int64, refusal string) *common.Message {
	return common.NewMessage(errBaselineNotAccepted, map[string]any{"id": id, "criteria": refusal})
}

// notifyBaselineNotAccepted sends root the baseline_not_accepted notice: the
// calibration of baseline id failed the acceptance gate with refusal, so
// the baseline it was made for (id itself, or one derived from it) was not
// activated. A failure is logged.
func notifyBaselineNotAccepted(id int64, refusal string) {
	b, err := model.GetFpBaseline(id)
	if err == nil {
		_, err = NotifyRoot(NoticeBaselineNotAccepted, baselineSubject(id),
			map[string]any{"Id": id, "Model": b.ModelKey, "Source": b.SourceType, "Failed": refusal})
	}
	if err != nil {
		common.SysError(common.LogText("fingerprint baseline_not_accepted notice of baseline %d could not be sent: %v", id, err))
	}
}

// Refusal is the failed criteria of the gate, joined, or "" when there is
// no gate or the calibration passes it.
func (a CalibrationAcceptance) Refusal() string {
	if a.Gate == nil || a.Gate.Accepted {
		return ""
	}
	return strings.Join(a.Gate.Failed, ", ")
}

// calibrationValues are a scenario's p-values, stored with its evaluation
// result (fp_eval_results.fpr_values): p_audit of every audit (1 when no
// layer was valid) and the valid KBF and FC layer p-values.
type calibrationValues struct {
	PAudit []float64 `json:"p_audit"`
	KBF    []float64 `json:"kbf"`
	FC     []float64 `json:"fc"`
}

// Calibrate runs the honest, substitution and mix scenarios of def's
// calibration procedure on in. It is deterministic for a given d.Seed and
// makes no upstream request.
func Calibrate(in CalibrationInput, def MethodDefinition, d Deps) (CalibrationReport, error) {
	if err := def.Thresholds.Validate(); err != nil {
		return CalibrationReport{}, err
	}
	switch {
	case in.KBF == nil && in.FC == nil:
		return CalibrationReport{}, errors.New("fingerprint: a calibration needs KBF or FC data")
	case in.KBF != nil && (len(in.KBF.Batches) == 0 || !(in.KBF.P0 >= 0 && in.KBF.P0 <= 1)):
		return CalibrationReport{}, errors.New("fingerprint: the KBF calibration data needs batches and a valid p0")
	case in.FC != nil && len(in.FC.Batches) == 0:
		return CalibrationReport{}, errors.New("fingerprint: the FC calibration data needs batches")
	}
	c := newCalibrator(in, def)
	cal := def.Suite.Calibration
	report := CalibrationReport{
		Scope:        in.Scope,
		AlphaAudit:   c.th.AlphaAudit,
		Pools:        c.pools(),
		R0:           c.r0,
		Substitution: []CalibrationScenario{},
		Mix:          []CalibrationScenario{},
		MixSticky:    []CalibrationScenario{},
		Distinguish:  map[string]float64{},
		Notes:        []string{"lineup_not_simulated", "pools_shared_across_audits"},
	}
	report.Honest = c.scenario(d.NewRand("calibration", in.Scope, scenarioHonest), scenarioHonest, nil, 0, 1, cal.HonestRuns)
	if report.Honest.FCWithReplacement > 0 {
		report.Notes = append(report.Notes, "fc_drawn_with_replacement")
	}
	if len(in.Substitutes) == 0 {
		report.Notes = append(report.Notes, "no_substitutes")
	}
	for i := range in.Substitutes {
		sub := &in.Substitutes[i]
		label := strconv.FormatInt(sub.ReferenceID, 10)
		if in.L1 != nil && sub.L1 == nil {
			report.Notes = append(report.Notes, "l1_vector_missing:"+label)
		}
		s := c.scenario(d.NewRand("calibration", in.Scope, scenarioSubstitution, label), scenarioSubstitution, sub, 1, 1, cal.SubstitutionRuns)
		report.Substitution = append(report.Substitution, s)
		if s.FCWithReplacement > 0 {
			report.Notes = append(report.Notes, "fc_drawn_with_replacement:"+label)
		}
		if rate, seen := report.Distinguish[sub.ModelKey]; !seen || s.Rate < rate {
			report.Distinguish[sub.ModelKey] = s.Rate
		}
		if in.KBF != nil {
			if g1, answers := c.g1(sub); answers == 0 || !(g1 > c.r0) {
				report.Notes = append(report.Notes, "mix_estimate_unavailable:"+label)
			}
		}
		for _, eps := range cal.MixRates {
			epsText := strconv.FormatFloat(eps, 'f', -1, 64)
			rng := d.NewRand("calibration", in.Scope, scenarioMix, label, epsText)
			report.Mix = append(report.Mix, c.scenario(rng, scenarioMix, sub, eps, 1, cal.SubstitutionRuns))
		}
		for _, eps := range cal.MixRates {
			epsText := strconv.FormatFloat(eps, 'f', -1, 64)
			rng := d.NewRand("calibration", in.Scope, scenarioMixSticky, label, epsText)
			report.MixSticky = append(report.MixSticky, c.scenario(rng, scenarioMixSticky, sub, eps, max(cal.StickyRunLength, 1), cal.SubstitutionRuns))
		}
	}

	acceptance := CalibrationAcceptance{
		MaxFPR:     cal.HonestFPRFactor * c.th.AlphaAudit,
		FPR:        report.Honest.Rate,
		FPRUpper95: stats.ClopperPearsonUpper(report.Honest.Rejections, report.Honest.Runs, calibrationConf),
	}
	acceptance.HonestFPROK = acceptance.FPR <= acceptance.MaxFPR
	acceptance.Upper95OK = acceptance.FPRUpper95 <= acceptance.MaxFPR
	if cal.HonestInconclusiveMax > 0 {
		acceptance.Gate = newCalibrationGate(acceptance, report.Honest.InconclusiveRate, cal.HonestInconclusiveMax)
	}
	report.Acceptance = acceptance
	if in.FC != nil {
		fc := report.Honest.Layers[judge.LayerFC]
		if fc.Valid > 0 {
			report.FCFPR = float64(fc.BelowAlpha) / float64(fc.Valid)
			report.FCFPRUpper95 = stats.ClopperPearsonUpper(fc.BelowAlpha, fc.Valid, calibrationConf)
		}
		// A layer whose false-positive rate is at the limit shows no false
		// positive in n audits with probability (1 − limit)^n; below
		// ln(1 − conf) / ln(1 − limit) audits (149 at 2·0.01) that exceeds
		// 5%, and the point estimate says nothing either way.
		limit := cal.FCDoublingAlphaFactor * c.th.AlphaAudit
		if minRuns := math.Ceil(math.Log(1-calibrationConf) / math.Log1p(-limit)); float64(fc.Valid) < minRuns {
			report.Notes = append(report.Notes, "fc_runs_insufficient")
		} else {
			report.FCReferenceDoublingNeeded = report.FCFPR > limit
		}
		if 2*fc.Valid < report.Honest.Runs {
			// Too few questions had enough audit answers and a reference
			// answer (judge.JudgeFC).
			report.Notes = append(report.Notes, "fc_layer_mostly_untested")
		}
	}
	return report, nil
}

// calibrator holds what every simulated audit of a calibration shares.
type calibrator struct {
	in  CalibrationInput
	def MethodDefinition
	th  judge.Thresholds
	// r0 is the target's per-answer KBF disagreement rate (MixInput.R0).
	r0 float64
	// l1IDs are the L1 strings with a valid target count, sorted; lib is the
	// L1 library of the target and the substitutes.
	l1IDs []string
	lib   judge.L1Library
	// fcRef and fcQuestions are the reference counts and the questions
	// (categories and column layout) of each FC batch in judge's form.
	fcRef       []judge.FCCounts
	fcQuestions []map[string]probe.FCQuestion
	kbfItems    []string
}

func newCalibrator(in CalibrationInput, def MethodDefinition) *calibrator {
	c := &calibrator{in: in, def: def, th: def.Thresholds}
	if in.L1 != nil {
		for id, count := range in.L1 {
			if count > 0 {
				c.l1IDs = append(c.l1IDs, id)
			}
		}
		slices.Sort(c.l1IDs)
		c.lib.Entries = append(c.lib.Entries, judge.L1LibraryEntry{ModelKey: in.ModelKey, Family: in.Family, Vector: in.L1})
		for _, sub := range in.Substitutes {
			if sub.L1 != nil {
				c.lib.Entries = append(c.lib.Entries, judge.L1LibraryEntry{ModelKey: sub.ModelKey, Family: sub.Family, Vector: sub.L1})
			}
		}
	}
	if in.KBF != nil {
		c.kbfItems = slices.Concat(in.KBF.Batches...)
		var answers int
		c.r0, answers = disagreeRate(in.KBF.Honest, c.kbfItems)
		if answers == 0 && in.KBF.NSelf > 0 {
			c.r0 = float64(in.KBF.KSelf) / float64(in.KBF.NSelf)
		}
	}
	if in.FC != nil {
		for _, batch := range in.FC.Batches {
			ref := make(judge.FCCounts, len(batch))
			questions := make(map[string]probe.FCQuestion, len(batch))
			for _, q := range batch {
				questions[q] = probe.FCQuestion{ID: q, Categories: in.FC.Categories[q], Separate: in.FC.Separate[q]}
				counts := map[string]int{}
				for i, n := range in.FC.Reference[q] {
					// Column i is category i, the last column "other".
					category := probe.FCOther
					if i < len(in.FC.Categories[q]) {
						category = in.FC.Categories[q][i]
					}
					counts[category] += n
				}
				ref[q] = counts
			}
			c.fcRef = append(c.fcRef, ref)
			c.fcQuestions = append(c.fcQuestions, questions)
		}
	}
	return c
}

func (c *calibrator) pools() CalibrationPools {
	p := CalibrationPools{Substitutes: len(c.in.Substitutes), L1Strings: len(c.l1IDs)}
	if kbf := c.in.KBF; kbf != nil {
		p.KBFItems, p.KBFBatches = len(c.kbfItems), len(kbf.Batches)
		for _, id := range c.kbfItems {
			p.KBFHonestAnswers += len(kbf.Honest[id])
		}
	}
	if fc := c.in.FC; fc != nil {
		p.FCBatches = len(fc.Batches)
		for _, batch := range fc.Batches {
			p.FCQuestions += len(batch)
			for _, q := range batch {
				p.FCHonestAnswers += len(fc.Honest[q])
			}
		}
	}
	return p
}

// g1 is the rate at which a substitute's KBF answers disagree with the
// target's reference values (MixInput.G1), with the number of valid answers
// it rests on.
func (c *calibrator) g1(sub *SubstitutePool) (float64, int) {
	return disagreeRate(sub.KBF, c.kbfItems)
}

// simulatedAudit is the outcome of one simulated audit. fcQuestions is the
// number of FC questions it asked and fcWithReplacement how many of them
// drew answers with replacement.
type simulatedAudit struct {
	decision          judge.Decision
	kbf               *judge.KBFResult
	kbfObs            []judge.KBFObs
	fc                *judge.FCResult
	fcQuestions       int
	fcWithReplacement int
}

// scenario runs runs simulated audits in which every request is answered by
// sub with probability eps (sub nil: the honest target), with one backend
// draw per run of stickyRun consecutive requests (1: per request).
func (c *calibrator) scenario(rng *rand.Rand, name string, sub *SubstitutePool, eps float64, stickyRun, runs int) CalibrationScenario {
	s := CalibrationScenario{
		Scenario: name,
		Epsilon:  eps,
		Runs:     runs,
		Results:  map[string]int{judge.ResultPass: 0, judge.ResultReject: 0, judge.ResultInconclusive: 0},
		Layers:   map[string]CalibrationLayer{},
		values:   calibrationValues{PAudit: []float64{}, KBF: []float64{}, FC: []float64{}},
	}
	if stickyRun > 1 {
		s.StickyRun = stickyRun
	}
	// ε̂ needs the KBF layer and a substitute that disagrees more often than
	// the honest reference.
	var mix *mixAccumulator
	if sub != nil {
		s.ReferenceID, s.ModelKey = sub.ReferenceID, sub.ModelKey
		if g1, answers := c.g1(sub); c.in.KBF != nil && eps > 0 && eps < 1 && answers > 0 && g1 > c.r0 {
			mix = &mixAccumulator{summary: CalibrationMix{G1: g1, R0: c.r0}}
		}
	}
	var combined []float64
	fcTested, fcSingleColumn := 0, 0
	for range runs {
		a := c.audit(&requestRouter{rng: rng, sub: sub, eps: eps, runLength: stickyRun})
		s.Results[a.decision.Result]++
		if a.decision.Result == judge.ResultReject {
			s.Rejections++
			if len(a.decision.HardEvidence) > 0 {
				s.HardEvidence++
			}
		}
		s.values.PAudit = append(s.values.PAudit, a.decision.PAudit)
		if a.decision.ValidLayers > 0 {
			combined = append(combined, a.decision.PAudit)
		}
		if a.kbf != nil && !a.kbf.Inconclusive {
			s.values.KBF = append(s.values.KBF, a.kbf.P)
		}
		if a.fc != nil {
			fcTested += a.fc.Questions
			fcSingleColumn += a.fc.SingleColumn
			s.FCQuestionsDrawn += a.fcQuestions
			s.FCWithReplacement += a.fcWithReplacement
			if !a.fc.Inconclusive {
				s.values.FC = append(s.values.FC, a.fc.P)
			}
		}
		if mix != nil {
			in := judge.MixInput{Obs: a.kbfObs, R0: c.r0, G1: mix.summary.G1}
			mix.add(judge.EstimateMix(in, c.th, rng), eps)
		}
	}
	s.Rate = float64(s.Rejections) / float64(max(runs, 1))
	s.PassRate = float64(s.Results[judge.ResultPass]) / float64(max(runs, 1))
	s.InconclusiveRate = float64(s.Results[judge.ResultInconclusive]) / float64(max(runs, 1))
	s.CILo, s.CIHi = stats.ClopperPearson(s.Rejections, runs, calibrationConf)
	s.Layers[layerCombined] = c.layerStats(combined, runs)
	if c.in.KBF != nil {
		s.Layers[judge.LayerKBF] = c.layerStats(s.values.KBF, runs)
	}
	if c.in.FC != nil {
		s.Layers[judge.LayerFC] = c.layerStats(s.values.FC, runs)
		s.FCTestedMean = float64(fcTested) / float64(max(runs, 1))
		s.FCSingleColumnMean = float64(fcSingleColumn) / float64(max(runs, 1))
	}
	if mix != nil {
		s.Mix = mix.finish(eps)
	}
	return s
}

// mixAccumulator collects the ε̂ estimates of a mix scenario.
type mixAccumulator struct {
	summary  CalibrationMix
	epsSum   float64
	widthSum float64
	covered  int
}

func (m *mixAccumulator) add(r judge.MixResult, eps float64) {
	if !r.Valid {
		return
	}
	m.summary.Valid++
	m.epsSum += r.Eps
	m.widthSum += r.Hi - r.Lo
	if r.Lo <= eps && eps <= r.Hi {
		m.covered++
	}
}

func (m *mixAccumulator) finish(eps float64) *CalibrationMix {
	out := m.summary
	if out.Valid > 0 {
		out.EpsMean = m.epsSum / float64(out.Valid)
		out.Bias = out.EpsMean - eps
		out.Coverage = float64(m.covered) / float64(out.Valid)
		out.WidthMean = m.widthSum / float64(out.Valid)
	}
	return &out
}

// layerStats summarizes the valid p-values ps of a layer over runs audits.
func (c *calibrator) layerStats(ps []float64, runs int) CalibrationLayer {
	l := CalibrationLayer{Valid: len(ps)}
	for _, p := range ps {
		if p < c.th.AlphaAudit {
			l.BelowAlpha++
		}
	}
	l.Rate = float64(l.BelowAlpha) / float64(max(runs, 1))
	l.CILo, l.CIHi = stats.ClopperPearson(l.BelowAlpha, runs, calibrationConf)
	if len(ps) == 0 {
		return l
	}
	sorted := slices.Sorted(slices.Values(ps))
	var sum float64
	for _, p := range sorted {
		sum += p
	}
	l.PMin, l.PMax = sorted[0], sorted[len(sorted)-1]
	l.P05, l.PMedian, l.P95 = stats.Quantile(sorted, 0.05), stats.Quantile(sorted, 0.5), stats.Quantile(sorted, 0.95)
	l.PMean = sum / float64(len(sorted))
	return l
}

// audit simulates one audit, its requests routed by route: the L1 rounds,
// the KBF batch in two rounds and the FC batch, combined by judge.Decide.
// The L1 outcome is hard evidence only when the method has no audit suite
// or its L1 mode is hard (DefaultAuditSuite starts it flag_only, and a flag
// decides no result), so the report shows the detection the published
// method uses. The L1 rounds are simulated in either mode, so the routing
// and the random draws of the other layers stay the same.
func (c *calibrator) audit(route *requestRouter) simulatedAudit {
	var a simulatedAudit
	var layers []judge.LayerP
	var hard []string
	if len(c.l1IDs) > 0 {
		l1 := c.l1(route)
		if audit := c.def.Suite.Audit; audit == nil || audit.L1.Evidence == AuditModeHard {
			hard = append(hard, l1)
		}
	}
	if c.in.KBF != nil {
		a.kbfObs = c.kbf(route)
		result := judge.JudgeKBF(c.in.KBF.P0, a.kbfObs, c.th)
		a.kbf = &result
		layers = append(layers, result.Layer())
	}
	if c.in.FC != nil {
		result := c.fc(route, &a)
		a.fc = &result
		layers = append(layers, result.Layer())
	}
	a.decision = judge.Decide(layers, hard, c.th)
	return a
}

// requestRouter decides, request by request in the order a simulated audit
// sends them, whether the substitute sub answers (probability eps) or the
// honest target. With runLength > 1 one draw decides a whole run of
// runLength consecutive requests (sticky routing); otherwise every request
// is drawn on its own. It also carries the audit's random stream.
type requestRouter struct {
	rng       *rand.Rand
	sub       *SubstitutePool
	eps       float64
	runLength int
	left      int
	current   bool
}

// substituted routes the next request and reports whether sub answers it.
func (r *requestRouter) substituted() bool {
	switch {
	case r.sub == nil || r.eps <= 0:
		return false
	case r.eps >= 1:
		return true
	}
	if r.left <= 0 {
		r.current = r.rng.Float64() < r.eps
		r.left = max(r.runLength, 1)
	}
	r.left--
	return r.current
}

// l1 simulates the L1 rounds of an audit: each round asks a random subset of
// the strings, one request each, and a substituted request reports the
// substitute's count. It returns the L1 hard evidence, or "".
func (c *calibrator) l1(route *requestRouter) string {
	rng, sub := route.rng, route.sub
	rounds := make([]judge.L1Vector, max(c.def.Suite.L1.AuditRounds, 1))
	for i := range rounds {
		round := judge.L1Vector{}
		for _, k := range rng.Perm(len(c.l1IDs))[:min(calibrationL1StringsPerRound, len(c.l1IDs))] {
			id := c.l1IDs[k]
			round[id] = c.in.L1[id]
			if route.substituted() && sub.L1 != nil {
				round[id] = sub.L1[id]
			}
		}
		rounds[i] = round
	}
	return judge.JudgeL1(c.in.ModelKey, c.lib, rounds).HardEvidence()
}

// kbf simulates the KBF observations of an audit: a random batch asked in
// two rounds, each in shuffled requests of ItemsPerRequest items. An answer
// is drawn from the answering source's pool for the item; the second round
// avoids the answer the same source gave in the first round when the pool
// has another one, as a second request does.
func (c *calibrator) kbf(route *requestRouter) []judge.KBFObs {
	rng, sub := route.rng, route.sub
	pool := c.in.KBF
	batch := pool.Batches[rng.IntN(len(pool.Batches))]
	type draw struct {
		substituted bool
		index       int
	}
	first := make(map[string]draw, len(batch))
	obs := make([]judge.KBFObs, 0, 2*len(batch))
	request := 0
	for round := judge.KBFFirstRound; round <= judge.KBFSecondRound; round++ {
		order := slices.Clone(batch)
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for group := range slices.Chunk(order, max(pool.ItemsPerRequest, 1)) {
			fromSub := route.substituted()
			for _, item := range group {
				answers := pool.Honest[item]
				if fromSub {
					answers = sub.KBF[item]
				}
				prev, seen := first[item]
				avoidFirst := round == judge.KBFSecondRound && seen && prev.substituted == fromSub && prev.index >= 0 && len(answers) > 1
				index := -1
				switch {
				case avoidFirst:
					index = rng.IntN(len(answers) - 1)
					if index >= prev.index {
						index++
					}
				case len(answers) > 0:
					index = rng.IntN(len(answers))
				}
				if round == judge.KBFFirstRound {
					first[item] = draw{fromSub, index}
				}
				o := judge.KBFObs{ItemID: item, Round: round, RequestID: request}
				if index >= 0 {
					o.Valid, o.Match = answers[index].Valid, answers[index].Match
				}
				obs = append(obs, o)
			}
			request++
		}
	}
	return obs
}

// fc simulates the FC layer of an audit: a random batch, AuditSamples
// answers per question, one request each, each request routed to the
// honest target or the substitute, judged with a fresh audit seed for the
// permutation p-values. Each source's answers to a question are drawn
// without replacement from its pool (drawFCAnswers); a records how many
// questions were asked and how many of them needed draws with
// replacement.
func (c *calibrator) fc(route *requestRouter, a *simulatedAudit) judge.FCResult {
	rng, sub := route.rng, route.sub
	pool := c.in.FC
	audit := c.def.Suite.FC.AuditSamples
	b := rng.IntN(len(pool.Batches))
	obs := make(judge.FCCounts, len(pool.Batches[b]))
	for _, q := range pool.Batches[b] {
		fromSub := 0
		for range audit {
			if route.substituted() {
				fromSub++
			}
		}
		counts := map[string]int{}
		withReplacement := drawFCAnswers(counts, pool.Honest[q], audit-fromSub, audit, rng)
		if fromSub > 0 && drawFCAnswers(counts, sub.FC[q], fromSub, audit, rng) {
			withReplacement = true
		}
		obs[q] = counts
		a.fcQuestions++
		if withReplacement {
			a.fcWithReplacement++
		}
	}
	return judge.JudgeFC(c.fcRef[b], obs, c.fcQuestions[b], c.th, rng.Uint64())
}

// drawFCAnswers adds k answers drawn from one source's pool of answers to an
// FC question to counts, and reports whether they were drawn with
// replacement. A real audit asks every answer in a fresh request. Drawn
// without replacement, the simulated answers are a subset of the pool's
// independent answers and so are distributed exactly like fresh ones;
// drawn with replacement, one stored answer can count twice, which no
// real audit does and which inflates the honest FC false-positive rate.
// So a pool holding at least audit answers (AuditSamples, the most one
// audit takes from it) is drawn without replacement, by a partial
// Fisher–Yates shuffle of its indices; only a smaller pool is drawn with
// replacement. An empty pool adds nothing.
func drawFCAnswers(counts map[string]int, pool []string, k, audit int, rng *rand.Rand) (withReplacement bool) {
	if k <= 0 || len(pool) == 0 {
		return false
	}
	if len(pool) < max(audit, k) {
		for range k {
			counts[pool[rng.IntN(len(pool))]]++
		}
		return true
	}
	index := make([]int, len(pool))
	for i := range index {
		index[i] = i
	}
	for i := range k {
		j := i + rng.IntN(len(pool)-i)
		index[i], index[j] = index[j], index[i]
		counts[pool[index[i]]]++
	}
	return false
}

// disagreeRate is the share of the valid answers in pool to items that
// disagree with the reference value, with the number of valid answers.
func disagreeRate(pool map[string][]KBFAnswer, items []string) (float64, int) {
	valid, disagree := 0, 0
	for _, id := range items {
		for _, a := range pool[id] {
			if !a.Valid {
				continue
			}
			valid++
			if !a.Match {
				disagree++
			}
		}
	}
	if valid == 0 {
		return 0, 0
	}
	return float64(disagree) / float64(valid), valid
}

// kbfAnswerPool collects the KBF answers of source from a run's probe
// results: per item, in pass order (FpProbeResult.Round).
func kbfAnswerPool(rows []model.FpProbeResult, source string) map[string][]KBFAnswer {
	type passAnswer struct {
		pass   int
		answer KBFAnswer
	}
	byItem := map[string][]passAnswer{}
	for _, row := range rows {
		if row.Layer != LayerKBF || row.Source != source {
			continue
		}
		answer := KBFAnswer{Valid: row.Valid, Match: row.Valid && row.Match == model.FpMatchYes}
		byItem[row.ProbeId] = append(byItem[row.ProbeId], passAnswer{row.Round, answer})
	}
	pool := make(map[string][]KBFAnswer, len(byItem))
	for id, answers := range byItem {
		slices.SortStableFunc(answers, func(a, b passAnswer) int { return cmp.Compare(a.pass, b.pass) })
		pool[id] = make([]KBFAnswer, len(answers))
		for i, a := range answers {
			pool[id][i] = a.answer
		}
	}
	return pool
}

// fcAnswerPool collects the categories of the valid FC answers of source
// from a run's probe results, per question in sample order.
func fcAnswerPool(rows []model.FpProbeResult, source string) map[string][]string {
	pool := map[string][]string{}
	for _, row := range rows {
		if row.Layer == LayerFC && row.Source == source && row.Valid {
			pool[row.ProbeId] = append(pool[row.ProbeId], row.Category)
		}
	}
	return pool
}

// stepCalibration calibrates the baseline from the run's stored answers and
// stores the report and one evaluation result per scenario.
func (r *registrationRun) stepCalibration() error {
	if r.done(stepCalibration) || !(r.layer(LayerKBF) || r.layer(LayerFC)) {
		return nil
	}
	r.begin(stepCalibration)
	rows, err := model.ListFpProbeResults(r.run.Id, "", "")
	if err != nil {
		return err
	}
	report, err := Calibrate(r.calibrationInput(rows), r.def, r.deps)
	if err != nil {
		return err
	}
	report.MethodVersion, report.BaselineID = r.run.MethodVersion, r.run.BaselineId
	// A baseline can back audits only when an honest audit can pass, which
	// needs both the KBF and the FC layer valid, and its calibration passes
	// the acceptance gate of its method; otherwise it stays partial.
	honest := report.Honest
	passing := honest.PassRate > 0 && honest.Layers[judge.LayerKBF].Valid > 0 && honest.Layers[judge.LayerFC].Valid > 0
	r.state.Refusal = report.Acceptance.Refusal()
	r.state.Activatable = passing && r.state.Refusal == ""
	if r.plan.Activates && !passing {
		report.Notes = append(report.Notes, "not_activated_honest_audits_never_pass")
	}
	if r.plan.Activates && r.state.Refusal != "" {
		report.Notes = append(report.Notes, "not_activated_calibration_acceptance: "+r.state.Refusal)
	}
	evals, err := calibrationEvalResults(report, r.now())
	if err != nil {
		return err
	}
	text, err := common.Marshal(report)
	if err != nil {
		return err
	}
	common.SysLog(common.LogText("fingerprint registration run %d: honest false-positive rate %.4f (accepted up to %.4f), pass rate %.4f, %d substitution scenarios",
		r.run.Id, report.Acceptance.FPR, report.Acceptance.MaxFPR, report.Honest.PassRate, len(report.Substitution)))
	return r.commitStep(stepCalibration, stepCommit{
		evals:    evals,
		baseline: map[string]any{"calibration": model.LongText(text)},
	})
}

// calibrationInput gathers the run's pools for Calibrate.
func (r *registrationRun) calibrationInput(rows []model.FpProbeResult) CalibrationInput {
	in := CalibrationInput{
		Scope:       "run:" + strconv.FormatInt(r.run.Id, 10),
		ModelKey:    r.target.ref.ModelKey,
		Family:      r.target.ref.Vendor,
		Substitutes: []SubstitutePool{},
	}
	if l1 := r.state.L1[sourceTarget]; l1 != nil {
		in.L1 = l1.Vector
	}
	if r.layer(LayerKBF) {
		k := r.state.KBF
		in.KBF = &KBFPool{
			P0: k.P0, KSelf: k.KSelf, NSelf: k.NSelf,
			ItemsPerRequest: r.def.Suite.KBF.ItemsPerRequest,
			Batches:         k.Batches,
			Honest:          kbfAnswerPool(rows, sourceFresh),
		}
	}
	if r.layer(LayerFC) {
		in.FC = &FCPool{
			Batches:    r.state.FC.Batches,
			Categories: map[string][]string{},
			Separate:   map[string]int{},
			Reference:  map[string][]int{},
			Honest:     fcAnswerPool(rows, sourceFCHoldout),
		}
		for _, q := range r.state.FC.Questions {
			in.FC.Categories[q.ID], in.FC.Separate[q.ID], in.FC.Reference[q.ID] = q.Categories, q.Separate, q.Counts
		}
	}
	for _, src := range r.discs {
		sub := SubstitutePool{
			ReferenceID: src.ref.Id,
			ModelKey:    src.ref.ModelKey,
			Family:      src.ref.Vendor,
			KBF:         kbfAnswerPool(rows, sourceSubstitute+src.key),
			FC:          fcAnswerPool(rows, sourceSubstitute+src.key),
		}
		if l1 := r.state.L1[src.key]; l1 != nil {
			sub.L1 = l1.Vector
		}
		in.Substitutes = append(in.Substitutes, sub)
	}
	return in
}

// calibrationEvalResults are the evaluation results of a report, one per
// scenario: "honest", "substitution:<reference id>", "mix:<reference
// id>:<ε>" and "mix_sticky:<reference id>:<ε>". N is the number of
// simulated audits, Detections the REJECT results, the interval is
// Clopper–Pearson 95%, FprValues holds the scenario's p-values and Detail
// its summary.
func calibrationEvalResults(report CalibrationReport, now int64) ([]model.FpEvalResult, error) {
	scenarios := slices.Concat([]CalibrationScenario{report.Honest}, report.Substitution, report.Mix, report.MixSticky)
	results := make([]model.FpEvalResult, 0, len(scenarios))
	for _, s := range scenarios {
		name := s.Scenario
		if s.ReferenceID != 0 {
			name += ":" + strconv.FormatInt(s.ReferenceID, 10)
		}
		if s.Scenario == scenarioMix || s.Scenario == scenarioMixSticky {
			name += ":" + strconv.FormatFloat(s.Epsilon, 'f', -1, 64)
		}
		values, err := common.Marshal(s.values)
		if err != nil {
			return nil, err
		}
		detail, err := common.Marshal(s)
		if err != nil {
			return nil, err
		}
		results = append(results, model.FpEvalResult{
			MethodVersion: report.MethodVersion,
			BaselineId:    report.BaselineID,
			Scenario:      name,
			N:             s.Runs,
			Detections:    s.Rejections,
			CiLo:          s.CILo,
			CiHi:          s.CIHi,
			FprValues:     model.LongText(values),
			Detail:        string(detail),
			CreatedAt:     now,
			LogIndex:      model.FpLogIndexNone,
		})
	}
	return results, nil
}
