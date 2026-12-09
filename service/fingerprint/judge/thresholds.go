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

// Package judge is the pure decision engine of the model fingerprint audit:
// it turns probe observations into per-layer test results, combines them into
// an audit decision, estimates the substitution rate, runs the e-value
// monitor and the daily multiple-testing correction, and derives the public
// model state. Every rule is pre-registered in a method version (spec §12.3)
// through Thresholds. The package performs no IO and keeps no state; the
// numerical work is done by the stats package.
//
// No result produced here holds NaN or an infinity, because the results are
// stored as JSON; a value that cannot be computed makes its layer
// inconclusive (or its estimate invalid) instead.
package judge

import (
	"math"

	"github.com/QuantumNous/new-api/common"
)

// Thresholds are the pre-registered constants of the decision rules. A copy
// is stored in every method version (spec §12.3), so changing one of them
// means activating a new method version.
type Thresholds struct {
	// AlphaAudit is the significance level of one audit (spec §4.1).
	AlphaAudit float64 `json:"alpha_audit"`
	// AlphaMonitor sets the e-value alarm level 1/AlphaMonitor (spec §4.4).
	AlphaMonitor float64 `json:"alpha_monitor"`
	// BHQ is the false discovery rate of the daily Benjamini–Hochberg pass
	// (spec §4.5).
	BHQ float64 `json:"bh_q"`
	// EValueKappa is κ of the p-to-e calibrator e = κ·p^(κ−1) (spec §4.4).
	EValueKappa float64 `json:"e_value_kappa"`
	// KBFConf is the confidence of the one-sided Clopper–Pearson bound p0
	// (spec §7.3 calibration).
	KBFConf float64 `json:"kbf_conf"`
	// KBFInvalidMax is the largest invalid-answer rate of a scored KBF layer
	// (spec §7.3: above 20% the layer is inconclusive).
	KBFInvalidMax float64 `json:"kbf_invalid_max"`
	// KBFMinValid is the minimum number of valid first-round KBF answers.
	KBFMinValid int `json:"kbf_min_valid"`
	// FCPermutations is the number B of Monte Carlo draws of the
	// permutation p-value of one FC question (it replaces the merge rule and
	// asymptotic chi-square of spec §9.3, which leave no testable table with
	// 10 audit answers per question).
	FCPermutations int `json:"fc_permutations"`
	// FCMinAuditAnswers is the minimum number of audit answers a question
	// needs to be tested.
	FCMinAuditAnswers int `json:"fc_min_audit_answers"`
	// FCMinQuestions is the minimum number of tested FC questions.
	FCMinQuestions int `json:"fc_min_questions"`
	// CauchyClip is the lower clip of every input of a Cauchy combination
	// (spec §9.3: 1e-15): of the layer p-values in Decide and of the FC
	// question p-values in the Cauchy half of JudgeFC's combination.
	CauchyClip float64 `json:"cauchy_clip"`
	// CauchyUpperClip is the upper truncation of the same inputs (spec §9.3
	// clips at 1−CauchyClip only), so that an input near 1 cannot cancel the
	// evidence of the others.
	CauchyUpperClip float64 `json:"cauchy_upper_clip"`
	// LineupMinK is the minimum number of valid LINEUP turns (spec §7.5).
	LineupMinK int `json:"lineup_min_k"`
	// MinValidLayers is the number of valid layers a PASS needs (spec §9.5).
	MinValidLayers int `json:"min_valid_layers"`
	// AttributionPosterior is the FC posterior a "most likely actual model"
	// needs (spec §4.2, §9.7).
	AttributionPosterior float64 `json:"attribution_posterior"`
	// DistinguishRate is the detection rate above which two models count as
	// distinguishable in the distinguishability matrix (spec §8.4).
	DistinguishRate float64 `json:"distinguish_rate"`
	// ConsistentMinPass7d is the number of PASS audits within 7 days the
	// state "consistent" needs (spec §4.2).
	ConsistentMinPass7d int `json:"consistent_min_pass_7d"`
	// BaselineMaxAgeDays is how long a baseline stays usable without passing
	// the drift check (spec §8.5).
	BaselineMaxAgeDays int `json:"baseline_max_age_days"`
	// InconsistentClearPasses is the number of consecutive PASS audits that
	// (with the incident handled) end the state "inconsistent" (spec §4.2).
	InconsistentClearPasses int `json:"inconsistent_clear_passes"`
	// MixBootstrapB is the number of block-bootstrap replicates of the
	// substitution-rate interval (spec §9.6).
	MixBootstrapB int `json:"mix_bootstrap_b"`
	// MixConf is the confidence of the substitution-rate interval (spec §9.6
	// publishes a 95% interval).
	MixConf float64 `json:"mix_conf"`
}

// DefaultThresholds returns the defaults of spec §4, §7.3, §8.4, §8.5, §9
// and §11.3.
func DefaultThresholds() Thresholds {
	return Thresholds{
		AlphaAudit:              0.01,
		AlphaMonitor:            0.01,
		BHQ:                     0.05,
		EValueKappa:             0.5,
		KBFConf:                 0.99,
		KBFInvalidMax:           0.20,
		KBFMinValid:             30,
		FCPermutations:          4999,
		FCMinAuditAnswers:       5,
		FCMinQuestions:          8,
		CauchyClip:              1e-15,
		CauchyUpperClip:         0.99,
		LineupMinK:              4,
		MinValidLayers:          2,
		AttributionPosterior:    0.95,
		DistinguishRate:         0.90,
		ConsistentMinPass7d:     3,
		BaselineMaxAgeDays:      14,
		InconsistentClearPasses: 3,
		MixBootstrapB:           1000,
		MixConf:                 0.95,
	}
}

// Validate reports the first threshold outside its allowed range as a
// *common.Message naming the JSON field. The ranges are those under which
// the rules of this package are meaningful; the alphas and BHQ use the same
// range (0, 0.5] as the fingerprint settings.
func (t Thresholds) Validate() error {
	// Every float comparison is written so that NaN fails it.
	checks := []struct {
		name string
		ok   bool
	}{
		{"alpha_audit", t.AlphaAudit > 0 && t.AlphaAudit <= 0.5},
		{"alpha_monitor", t.AlphaMonitor > 0 && t.AlphaMonitor <= 0.5},
		{"bh_q", t.BHQ > 0 && t.BHQ <= 0.5},
		{"e_value_kappa", t.EValueKappa > 0 && t.EValueKappa < 1},
		{"kbf_conf", t.KBFConf > 0 && t.KBFConf < 1},
		{"kbf_invalid_max", t.KBFInvalidMax >= 0 && t.KBFInvalidMax <= 1},
		{"kbf_min_valid", t.KBFMinValid >= 1 && t.KBFMinValid <= 100000},
		{"fc_permutations", t.FCPermutations >= 99 && t.FCPermutations <= 100000},
		{"fc_min_audit_answers", t.FCMinAuditAnswers >= 1 && t.FCMinAuditAnswers <= 1000},
		{"fc_min_questions", t.FCMinQuestions >= 1 && t.FCMinQuestions <= 10000},
		{"cauchy_clip", t.CauchyClip > 0 && t.CauchyClip <= 0.01},
		{"cauchy_upper_clip", t.CauchyUpperClip >= 0.9 && t.CauchyUpperClip <= 1-t.CauchyClip},
		{"lineup_min_k", t.LineupMinK >= 1 && t.LineupMinK <= 1000},
		{"min_valid_layers", t.MinValidLayers >= 1 && t.MinValidLayers <= 10},
		{"attribution_posterior", t.AttributionPosterior > 0.5 && t.AttributionPosterior <= 1},
		{"distinguish_rate", t.DistinguishRate >= 0 && t.DistinguishRate <= 1},
		{"consistent_min_pass_7d", t.ConsistentMinPass7d >= 1 && t.ConsistentMinPass7d <= 1000},
		{"baseline_max_age_days", t.BaselineMaxAgeDays >= 1 && t.BaselineMaxAgeDays <= 3650},
		{"inconsistent_clear_passes", t.InconsistentClearPasses >= 1 && t.InconsistentClearPasses <= 1000},
		{"mix_bootstrap_b", t.MixBootstrapB >= 100 && t.MixBootstrapB <= 100000},
		{"mix_conf", t.MixConf > 0 && t.MixConf < 1},
	}
	for _, c := range checks {
		if !c.ok {
			return common.NewMessage("Fingerprint threshold {{name}} is out of range", map[string]any{"name": c.name})
		}
	}
	return nil
}

// validProbability reports whether p is a usable p-value (in [0, 1], not
// NaN).
func validProbability(p float64) bool {
	return p >= 0 && p <= 1
}

// finiteOr returns v when it is finite and fallback otherwise, so that a
// result stays JSON-encodable.
func finiteOr(v, fallback float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}
