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
	"math"
	"slices"

	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// Audit results (spec §4.1).
const (
	ResultPass         = "PASS"
	ResultReject       = "REJECT"
	ResultInconclusive = "INCONCLUSIVE"
)

// Hard-evidence codes. Spec §4.1 names L0_failed and L1_mismatch; spec §9.1
// makes mixed routing an audit REJECT as well, and phase-0 report §3.3 adds
// the L0 mismatch (a signed item minted by another model).
const (
	HardL0Failed       = "L0_failed"
	HardL0Mismatch     = "L0_mismatch"
	HardL1Mismatch     = "L1_mismatch"
	HardL1MixedRouting = "L1_mixed_routing"
)

// L0HardEvidence returns the hard-evidence code of an L0 verdict, or "" for
// a verdict that is not hard evidence (verified, unavailable, dropped or
// pre-check verdicts, and request_modified, which shows a changed request,
// not a substituted model).
func L0HardEvidence(v probe.L0Verdict) string {
	switch v {
	case probe.L0Failed:
		// Spec §4.1 and phase-0 report §3: a forged, tampered or
		// other-model signature.
		return HardL0Failed
	case probe.L0Mismatch:
		// Phase-0 report §3.3: the signed item comes from another model.
		return HardL0Mismatch
	}
	return ""
}

// LayerP is one p-value layer's input to Decide. Valid is false when the
// layer is inconclusive (too few valid samples); its P is then ignored.
type LayerP struct {
	Layer string  `json:"layer"`
	P     float64 `json:"p"`
	Valid bool    `json:"valid"`
}

// Decision is the result of one audit. PAudit is the Cauchy combination of
// the valid layers, or 1 when no layer is valid (such an audit carries no
// p-value: it must not update the e-value monitor or enter the daily BH
// pass). HardEvidence is sorted and never nil. Reason is a snake_case code:
// hard_evidence, p_audit_below_alpha, valid_layers, too_few_valid_layers or
// combination_failed.
type Decision struct {
	Result       string   `json:"result"`
	PAudit       float64  `json:"p_audit"`
	HardEvidence []string `json:"hard_evidence"`
	ValidLayers  int      `json:"valid_layers"`
	Reason       string   `json:"reason"`
}

// Decide combines the layers and the hard evidence of one audit (spec §4.1,
// §9.5):
//
//   - p_audit = the Cauchy combination of the valid layers' p-values, each
//     clipped into [CauchyClip, CauchyUpperClip] (the combination stays
//     approximately valid under dependence between the layers; the upper
//     truncation keeps a layer with p = 1, such as KBF
//     with no disagreement at all, from cancelling another layer's strong
//     evidence);
//   - any hard evidence → REJECT;
//   - p_audit < AlphaAudit → REJECT;
//   - at least MinValidLayers valid layers → PASS (each layer's own sample
//     minimum is part of its Valid flag);
//   - otherwise INCONCLUSIVE.
//
// L1 enters only as hard evidence. A layer name that appears twice keeps its
// first entry; a valid layer whose P is not a probability counts as
// invalid; empty hard-evidence codes are ignored.
func Decide(layers []LayerP, hard []string, th Thresholds) Decision {
	d := Decision{Result: ResultInconclusive, PAudit: 1, HardEvidence: []string{}}
	for _, h := range hard {
		if h != "" && !slices.Contains(d.HardEvidence, h) {
			d.HardEvidence = append(d.HardEvidence, h)
		}
	}
	slices.Sort(d.HardEvidence)

	var seen []string
	var ps []float64
	for _, l := range layers {
		if slices.Contains(seen, l.Layer) {
			continue
		}
		seen = append(seen, l.Layer)
		if l.Valid && validProbability(l.P) {
			ps = append(ps, l.P)
		}
	}
	d.ValidLayers = len(ps)
	combined := false
	if len(ps) > 0 {
		p := stats.CauchyCombineClipped(ps, th.CauchyClip, th.CauchyUpperClip)
		if validProbability(p) {
			d.PAudit, combined = p, true
		}
	}

	switch {
	case len(d.HardEvidence) > 0:
		d.Result, d.Reason = ResultReject, "hard_evidence"
	case combined && d.PAudit < th.AlphaAudit:
		d.Result, d.Reason = ResultReject, "p_audit_below_alpha"
	case len(ps) > 0 && !combined:
		d.Reason = "combination_failed"
	case d.ValidLayers >= max(th.MinValidLayers, 1):
		d.Result, d.Reason = ResultPass, "valid_layers"
	default:
		d.Reason = "too_few_valid_layers"
	}
	return d
}

// maxMonitorValue caps the e-value monitor so that it stays finite (and
// JSON-encodable); it lies far above any alarm level.
const maxMonitorValue = 1e300

// UpdateEValue advances the e-value monitor of one model and path with an
// audit's p_audit (spec §4.4): e = κ·p^(κ−1) with κ = EValueKappa,
// M_n = max(1, M_{n−1})·e_n, and alarm when M_n ≥ 1/AlphaMonitor. A new
// monitor starts at prev = 0. A prev that is NaN or negative restarts the
// monitor; an invalid pAudit or κ leaves it unchanged without an alarm.
//
// alarm is reported on every update while M_n stays at or above the level;
// the alarm schedules a confirmation audit and never changes the public
// state (spec §4.4), and the caller decides when to restart the monitor.
// This is an e-CUSUM detector: under the honest hypothesis the average
// number of audits before a false alarm is at least 1/AlphaMonitor, which
// is the claim the public page may make; it does not bound the probability
// of a false alarm within a fixed number of audits.
func UpdateEValue(prev, pAudit float64, th Thresholds) (m float64, alarm bool) {
	if !(prev >= 0) {
		prev = 0
	}
	prev = min(prev, maxMonitorValue)
	if !validProbability(pAudit) {
		return prev, false
	}
	e := stats.EValueFromP(pAudit, th.EValueKappa)
	if math.IsNaN(e) {
		return prev, false
	}
	m = min(stats.MonitorUpdate(prev, e), maxMonitorValue)
	return m, th.AlphaMonitor > 0 && m >= 1/th.AlphaMonitor
}

// DailyBH runs the daily Benjamini–Hochberg pass over the p_audit values of
// every model and path at false discovery rate BHQ (spec §4.5) and returns,
// in input order, which ones are discoveries. It only decides whether a
// REJECT enters pending_review (see RunSummary.BHDismissed); the public
// "inconsistent" still requires the confirmation rule. A value that is not a
// probability is never a discovery.
func DailyBH(ps []float64, th Thresholds) []bool {
	reject, _ := stats.BenjaminiHochberg(ps, th.BHQ)
	return reject
}
