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
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
)

// Evaluation keys and the fp-eval-criterion/v1 grammar are the contract the
// spec §13.1 evaluations are verified by: the method registers one
// criterion per key (AuditSuite.Evaluation) before any lab run, and the
// lab bundle, its import and fpverify count detections with the same rules.

// Sources of an evaluation result (fp_eval_results.Detail.source and the
// eval log entry's source): the simulated audits of a calibration report,
// or the end-to-end scenarios of spec §13.1 run in a lab and imported.
const (
	EvalSourceCalibration   = "calibration"
	EvalSourceE2EEvaluation = "e2e_evaluation"
)

// evalScenarioHonest is the honest control; its aspect keys honest/l1,
// honest/l0 and honest/lineup are the evidence basis of a hard or scored
// end-to-end layer mode (AuditSuite).
const evalScenarioHonest = "honest"

// evalKeyMaxBytes is the length of fp_eval_results.scenario.
const evalKeyMaxBytes = 64

// EvalScenarioBaseNames are the scenarios of spec §13.1 an evaluation key of
// the method may name, mixing at ε 0.1, 0.3 and 0.5 as three. A lab run's
// scenario is a base name, optionally followed by "-" and a label.
var EvalScenarioBaseNames = []string{
	evalScenarioHonest,
	"substitute_cross_family", "substitute_downgrade", "substitute_adjacent",
	"hidden_prompt", "fake_usage",
	"mix_0.1", "mix_0.3", "mix_0.5", "mix_sticky",
	"probe_aware",
}

var (
	evalScenarioPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,47}$`)
	evalAspectPattern   = regexp.MustCompile(`^[a-z0-9_]{1,15}$`)
)

// ParseEvalKey splits an evaluation key "<scenario>" or
// "<scenario>/<aspect>" into its parts. The scenario is the tag of the lab
// runs the key counts; the aspect names one criterion of several over the
// same runs, such as honest/l1. A key is at most 64 bytes.
func ParseEvalKey(key string) (scenario, aspect string, err error) {
	scenario, aspect, hasAspect := strings.Cut(key, "/")
	if len(key) > evalKeyMaxBytes || !evalScenarioPattern.MatchString(scenario) || hasAspect && !evalAspectPattern.MatchString(aspect) {
		return "", "", common.NewMessage("Evaluation scenario {{scenario}} is not valid", map[string]any{"scenario": key})
	}
	return scenario, aspect, nil
}

// Events of the fp-eval-criterion/v1 grammar.
const (
	EvalEventResult = "result"    // result:<R>, the audit result is R
	EvalEventHard   = "hard"      // hard:<code>, code is among the hard evidence
	EvalEventFlag   = "flag"      // flag:<name>, the audit carries the purity flag
	EvalEventLayerP = "layer_p<=" // layer_p<=<layer>:<x>, the layer's p is at most x
)

// evalPLayers are the layers a layer_p<= event may name: the layers whose
// audit log entry carries a p (an advisory LINEUP included). L1 and L0 give
// an outcome, never a p, so an event on them, or on a misspelt layer, could
// never hold and would make every run count as no detection. Matching a
// criterion at the bundle import and in fpverify must use the same set.
var evalPLayers = []string{LayerKBF, LayerFC, LayerLineup}

// EvalCriterion is a parsed fp-eval-criterion/v1 text: a counted run is a
// detection when any of its events holds. For an honest scenario the
// events are the false results, so zero false results is zero detections.
type EvalCriterion struct {
	Events []EvalEvent
}

// EvalEvent is one event of a criterion.
type EvalEvent struct {
	Kind string
	// Name is the result, the hard-evidence code, the flag or the layer.
	Name string
	// MaxP is the level x of a layer_p<= event, in (0, 1].
	MaxP float64
}

// ParseEvalCriterion parses an fp-eval-criterion/v1 text: events joined by
// "|", without spaces. An event is result:<R> with R one of REJECT, PASS
// and INCONCLUSIVE, hard:<code>, flag:<name>, or layer_p<=<layer>:<x> with
// layer one of evalPLayers and x a decimal in (0, 1].
func ParseEvalCriterion(text string) (EvalCriterion, error) {
	if text == "" {
		return EvalCriterion{}, errors.New("fingerprint: an evaluation criterion needs at least one event")
	}
	if strings.ContainsFunc(text, unicode.IsSpace) {
		return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion %q contains white space", text)
	}
	var criterion EvalCriterion
	for event := range strings.SplitSeq(text, "|") {
		if rest, ok := strings.CutPrefix(event, EvalEventLayerP); ok {
			layer, level, found := strings.Cut(rest, ":")
			x, err := strconv.ParseFloat(level, 64)
			if !found || !slices.Contains(evalPLayers, layer) || err != nil || !(x > 0 && x <= 1) {
				return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion event %q needs a layer with a p (%s) and a level in (0, 1]", event, strings.Join(evalPLayers, ", "))
			}
			criterion.Events = append(criterion.Events, EvalEvent{Kind: EvalEventLayerP, Name: layer, MaxP: x})
			continue
		}
		kind, name, _ := strings.Cut(event, ":")
		known := name != "" && (kind == EvalEventHard || kind == EvalEventFlag ||
			kind == EvalEventResult && slices.Contains([]string{judge.ResultReject, judge.ResultPass, judge.ResultInconclusive}, name))
		if !known {
			return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion event %q is not supported", event)
		}
		criterion.Events = append(criterion.Events, EvalEvent{Kind: kind, Name: name})
	}
	return criterion, nil
}
