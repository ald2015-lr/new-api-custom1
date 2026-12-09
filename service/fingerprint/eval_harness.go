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
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"

	"gorm.io/gorm"
)

// The spec §13.1 evaluation harness (dr §26): lab evaluation runs and the
// counting rule over their audit records. The lab driver, the forwarding
// proxy and the scenario channels live outside the repository.

// Bounds of StartEvalRuns (dr §26.2).
const (
	evalRunsMaxCount        = 200
	evalRunsMaxSpacing      = 86400
	evalRunsMinWindow       = 600
	evalRunsMaxWindow       = 86400
	evalRunsStartDelay      = 60
	evalAuditGroupMaxBytes  = 64
	evalTriggerRefMaxLength = 53
)

// ErrEvalRunsNeedLab refuses evaluation runs on an instance without
// FINGERPRINT_E2E_LAB_ORIGIN: production never runs them.
var ErrEvalRunsNeedLab = common.NewMessage("Evaluation runs need a lab instance")

// SummarizeEvalScenario applies the counting rule (dt §3.10.2) to one
// evaluation key over a bundle's runs. Taking the runs whose tag is the
// key's scenario, by ascending run id (a repeated id is an error), it lists
// a run with an abort reason as aborted and does not count it; every other
// run is counted, and is a detection when the criterion matches its audit
// record. The p-values are the counted runs' non-null p_audit, ascending;
// the interval is the two-sided Clopper–Pearson 95% interval, (0, 1) for
// N 0. Slices are empty, never nil, so the canonical bytes are fixed. It is
// pure: the export, the import and fpverify count the same way.
func SummarizeEvalScenario(key, criterion string, runs []EvalBundleRun) (EvalBundleScenario, error) {
	scenario, _, err := parseEvalKeyBase(key)
	if err != nil {
		return EvalBundleScenario{}, err
	}
	c, err := ParseEvalCriterion(criterion)
	if err != nil {
		return EvalBundleScenario{}, err
	}
	var tagged []AuditBody
	for _, r := range runs {
		if r.Scenario == scenario {
			tagged = append(tagged, r.Audit)
		}
	}
	slices.SortFunc(tagged, func(a, b AuditBody) int { return cmp.Compare(a.RunID, b.RunID) })
	summary := EvalBundleScenario{Key: key, Criterion: criterion, PValues: []float64{}, RunIDs: []int64{}, AbortedRunIDs: []int64{}}
	for i, audit := range tagged {
		if i > 0 && tagged[i-1].RunID == audit.RunID {
			return EvalBundleScenario{}, fmt.Errorf("fingerprint: evaluation run %d appears twice", audit.RunID)
		}
		if audit.AbortReason != "" {
			summary.AbortedRunIDs = append(summary.AbortedRunIDs, audit.RunID)
			continue
		}
		summary.N++
		summary.RunIDs = append(summary.RunIDs, audit.RunID)
		if c.Match(audit) {
			summary.Detections++
		}
		if audit.PAudit != nil {
			summary.PValues = append(summary.PValues, *audit.PAudit)
		}
	}
	slices.Sort(summary.PValues)
	summary.CILo, summary.CIHi = stats.ClopperPearson(summary.Detections, summary.N, calibrationConf)
	return summary, nil
}

// StartEvalRuns creates count (1 to 200) pending lab evaluation runs of the
// audit target, scheduled at now+60+i·spacingSeconds, with opts stored
// under "eval" in their progress JSON (dr §26.2). Each run is kind e2e,
// path e2e, trigger_kind eval and trigger_ref "eval:<scenario>"; it starts
// as an ordinary end-to-end audit through the gates of StartAuditRun,
// against this instance's own log, and is never logged as an audit. It is
// refused on an instance without a lab origin, for a scenario the active
// method registers no key for, and for options out of range: spacing up to
// a day, a window of 0 (audit_window_minutes) or 600 to 86400 seconds, an
// audit group of at most 64 bytes, and no fillers until pending decision 1.
func StartEvalRuns(targetID int64, opts AuditRunOptions, count int, spacingSeconds int64) ([]int64, error) {
	deps := CurrentDeps()
	if deps.E2ELabOrigin == "" {
		return nil, ErrEvalRunsNeedLab
	}
	outOfRange := func(name string, lo, hi int64) error {
		return common.NewMessage("Evaluation option {{name}} must be between {{min}} and {{max}}", map[string]any{"name": name, "min": lo, "max": hi})
	}
	invalid := func(name string) error {
		return common.NewMessage("Evaluation option {{name}} is not valid", map[string]any{"name": name})
	}
	switch {
	case count < 1 || count > evalRunsMaxCount:
		return nil, outOfRange("count", 1, evalRunsMaxCount)
	case spacingSeconds < 0 || spacingSeconds > evalRunsMaxSpacing:
		return nil, outOfRange("spacing_seconds", 0, evalRunsMaxSpacing)
	case opts.WindowSeconds != 0 && (opts.WindowSeconds < evalRunsMinWindow || opts.WindowSeconds > evalRunsMaxWindow):
		return nil, outOfRange("window_seconds", evalRunsMinWindow, evalRunsMaxWindow)
	case len(opts.AuditGroup) > evalAuditGroupMaxBytes || !utf8.ValidString(opts.AuditGroup) || strings.ContainsFunc(opts.AuditGroup, unicode.IsControl):
		return nil, invalid("audit_group")
	case opts.Fillers != 0:
		return nil, invalid("fillers")
	}
	scenario, aspect, err := parseEvalKeyBase(opts.Scenario)
	if err != nil {
		return nil, err
	}
	ref := evalTriggerRefPrefix + scenario
	if aspect != "" || strings.Contains(opts.Scenario, "/") || len(ref) > evalTriggerRefMaxLength {
		return nil, common.NewMessage("Evaluation scenario {{scenario}} is not valid", map[string]any{"scenario": opts.Scenario})
	}
	target, err := model.GetFpAuditTarget(targetID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage(errAuditTargetNotFound, map[string]any{"id": targetID})
	}
	if err != nil {
		return nil, err
	}
	def, err := activeAuditMethod(model.DB)
	if err != nil && !errors.Is(err, ErrAuditIncompatible) {
		return nil, err
	}
	if err != nil || !evalKeysCover(def.Suite.Audit.Evaluation, scenario) {
		return nil, common.NewMessage("The active method version has no evaluation criterion for scenario {{scenario}}", map[string]any{"scenario": scenario})
	}
	progress, err := common.Marshal(map[string]any{"eval": opts})
	if err != nil {
		return nil, err
	}
	now := deps.Now().Unix()
	ids := make([]int64, 0, count)
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		for i := range count {
			run := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: target.ModelKey, AuditTargetId: target.Id,
				Status: model.FpRunStatusPending, ScheduledAt: now + evalRunsStartDelay + int64(i)*spacingSeconds,
				TriggerKind: model.FpTriggerEval, TriggerRef: ref, Progress: string(progress), LogIndex: model.FpLogIndexNone}
			if err := model.CreateFpRunTx(tx, run); err != nil {
				return err
			}
			ids = append(ids, run.Id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}
