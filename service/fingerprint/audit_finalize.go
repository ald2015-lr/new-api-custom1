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
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"

	"gorm.io/gorm"
)

// Finalize (dr §8): judge a complete or stopped run from what it stored,
// raise its purity flags, attribute a REJECT, and write the final columns,
// the skipped rows, the settlement and, for a logged run, its audit entry
// in one transaction.

// RunPurityFlag is a purity flag as fp_runs.purity_flags stores it (the
// admin-side form). The audit entry publishes {flag: Name, value: Value}.
type RunPurityFlag struct {
	Name   string   `json:"name"`
	Value  *float64 `json:"value,omitempty"`
	Lo     *float64 `json:"lo,omitempty"`
	Hi     *float64 `json:"hi,omitempty"`
	Detail string   `json:"detail,omitempty"`
	// Source is "audit" for the flags of a run; passive flags are merged at
	// status time.
	Source string `json:"source"`
	Since  int64  `json:"since,omitempty"`
}

// Purity flag names of an audit (dr §8.3).
const (
	FlagHiddenPrompt         = "hidden_prompt"
	FlagL1Mismatch           = "l1_mismatch"
	FlagL1MixedRouting       = "l1_mixed_routing"
	FlagL0Failed             = "l0_failed"
	FlagL0Mismatch           = "l0_mismatch"
	FlagSignatureUnavailable = "signature_unavailable"
	FlagUsageMissing         = "usage_missing"
	FlagUsageInconsistent    = "usage_inconsistent"
	FlagCacheSuspected       = "cache_suspected"
	FlagReasoningAbsent      = "reasoning_absent"
	FlagRequestErrors        = "request_errors"
	FlagMixedRouting         = "mixed_routing"
	// purityFlagSourceAudit is RunPurityFlag.Source of an audit's flags.
	purityFlagSourceAudit = "audit"
	// reasoningWilsonConf is the confidence of the Wilson bound on the
	// baseline's reasoning rate.
	reasoningWilsonConf = 0.95
	// noteUsageInconsistentOff: the run's baseline has no token framing, so
	// usage_inconsistent is off for the run (dr §7.6).
	noteUsageInconsistentOff = "usage_inconsistent_off:framing"
	// attributionUndetermined is the attribution reason when no model is
	// named ("the actual model cannot be determined").
	attributionUndetermined = "undetermined"
	// mixG1Attributed and mixG1Envelope are MixPublic.G1Source.
	mixG1Attributed = "attributed"
	mixG1Envelope   = "envelope"
)

// ErrAuditFinalizeUnsupported: the run's kind has no finalize yet.
var ErrAuditFinalizeUnsupported = errors.New("fingerprint: this run kind has no finalize")

// FinalizeAuditRun finalizes a run (dr §8): a running run that is complete
// or stopped, a run root cancelled after it started, or a finished run
// whose audit entry is still missing (the maintenance replay; its stored
// columns are kept). A run that is already final and logged is left
// alone, so a retried or concurrent finalize writes and logs it once.
func FinalizeAuditRun(ctx context.Context, runID int64) error {
	_, err := finalizeAuditRun(ctx, runID)
	return err
}

// finalizeAuditRun is FinalizeAuditRun; it reports whether this call wrote
// the run's final columns (the post-audit pipeline runs only then).
func finalizeAuditRun(ctx context.Context, runID int64) (bool, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return false, err
	}
	if run.Kind == model.FpRunKindDrift {
		if finalizeDriftRun == nil {
			return false, ErrAuditFinalizeUnsupported
		}
		return true, finalizeDriftRun(ctx, runID)
	}
	if !slices.Contains([]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel}, run.Kind) {
		return false, ErrAuditFinalizeUnsupported
	}
	var final *finalColumns
	if finalizable(run) {
		in, err := loadFinalizeInput(run)
		if err != nil {
			return false, err
		}
		out := judgeAudit(in)
		if out.decision.Result == judge.ResultReject {
			attr, err := loadAttributionInput(in)
			if err != nil {
				return false, err
			}
			out.attribute(in, attr)
		}
		if final, err = out.columns(in); err != nil {
			return false, err
		}
	} else if !auditLoggable(run) || run.LogIndex >= 0 || !finished(run) {
		return false, nil
	}
	if auditLoggable(run) {
		return logAuditRun(ctx, runID, final)
	}
	return finishUnloggedRun(runID, final)
}

// finalizable reports whether a run's final columns are still to write:
// it runs, or root cancelled it after it started and it was not settled.
func finalizable(run *model.FpRun) bool {
	return run.Status == model.FpRunStatusRunning ||
		run.Status == model.FpRunStatusCancelled && run.StartedAt > 0 && run.SettledAt == 0 && run.LogIndex < 0
}

// finished reports whether a run has its final status.
func finished(run *model.FpRun) bool {
	return run.Status == model.FpRunStatusSucceeded || run.Status == model.FpRunStatusFailed || run.Status == model.FpRunStatusCancelled
}

// auditLoggable reports whether a run gets an audit entry (dr §8.6): an
// e2e, confirm or channel run outside the lab that sent a probe.
func auditLoggable(run *model.FpRun) bool {
	return run.ProbesSent > 0 && run.NetworkPolicy != model.FpNetworkPolicyLab &&
		slices.Contains([]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel}, run.Kind)
}

// finalColumns are a run's final columns and its record.
type finalColumns struct {
	fields map[string]any
	record AuditRecord
}

// writeFinal writes the final columns under the run's row lock when the
// run still needs them, marks its remaining planned rows skipped and
// settles it. It reports whether it wrote the columns.
func writeFinal(tx *gorm.DB, run *model.FpRun, final *finalColumns, now int64) (bool, error) {
	wrote := false
	if final != nil && finalizable(run) {
		if err := model.UpdateFpRunTx(tx, run.Id, final.fields); err != nil {
			return false, err
		}
		wrote = true
	}
	if _, err := model.SkipPlannedFpRunRequests(tx, run.Id); err != nil {
		return false, err
	}
	if _, err := SettleRun(tx, run.Id, now); err != nil {
		return false, err
	}
	return wrote, nil
}

// logAuditRun finishes a logged run in one AppendForSubject call: lock the
// run row (already logged: nothing more), write the final columns, skip,
// settle and build the audit entry; write its index back.
func logAuditRun(ctx context.Context, runID int64, final *finalColumns) (bool, error) {
	now := CurrentDeps().Now().Unix()
	wrote := false
	_, _, err := AppendForSubject(ctx,
		func(tx *gorm.DB) (bool, int64, error) {
			wrote = false
			run, err := model.LockFpRun(tx, runID)
			if err != nil {
				return false, 0, err
			}
			return run.LogIndex >= 0, run.LogIndex, nil
		},
		func(tx *gorm.DB) (LogAppend, error) {
			run, err := model.GetFpRunTx(tx, runID)
			if err != nil {
				return LogAppend{}, err
			}
			if !finalizable(run) && !finished(run) {
				return LogAppend{}, fmt.Errorf("fingerprint: run %d is %s and cannot be logged", runID, run.Status)
			}
			if wrote, err = writeFinal(tx, run, final, now); err != nil {
				return LogAppend{}, err
			}
			if run, err = model.GetFpRunTx(tx, runID); err != nil {
				return LogAppend{}, err
			}
			var record AuditRecord
			if run.LayerResults != "" {
				if err := common.UnmarshalJsonStr(string(run.LayerResults), &record); err != nil {
					return LogAppend{}, fmt.Errorf("fingerprint: decode the record of run %d: %w", runID, err)
				}
			}
			rows, err := model.ListFpProbeResultsTx(tx, runID, "", "")
			if err != nil {
				return LogAppend{}, err
			}
			return NewAuditEntry(tx, run, record, rows)
		},
		func(tx *gorm.DB, e AppendedEntry) error {
			return model.UpdateFpRunTx(tx, runID, map[string]any{"log_index": e.Index})
		})
	if err != nil {
		return false, err
	}
	return wrote, nil
}

// finishUnloggedRun finishes a run without an entry (no probe sent, or a
// lab run) in one transaction.
func finishUnloggedRun(runID int64, final *finalColumns) (bool, error) {
	now := CurrentDeps().Now().Unix()
	wrote := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, runID)
		if err != nil {
			return err
		}
		if !finalizable(run) {
			return nil
		}
		wrote, err = writeFinal(tx, run, final, now)
		return err
	})
	return wrote, err
}

// failAuditRun fails a running run internal_error after its third failed
// finalize (dr §6.6), without a log entry: the maintenance replay logs a
// run that sent probes later. It settles the run and skips its planned
// rows.
func failAuditRun(runID, now int64) error {
	return model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, runID)
		if err != nil {
			return err
		}
		if run.Status != model.FpRunStatusRunning {
			return nil
		}
		var record AuditRecord
		if run.LayerResults != "" && common.UnmarshalJsonStr(string(run.LayerResults), &record) != nil {
			record = AuditRecord{Version: AuditRecordVersionV1, Seed: run.Seed, PlanHash: run.PlanHash}
		}
		record.Stop = AuditStopInternalError
		record.Decision = judge.Decision{Result: judge.ResultInconclusive, PAudit: 1, HardEvidence: []string{}, Reason: AuditStopInternalError}
		text, err := common.Marshal(record)
		if err != nil {
			return err
		}
		fields := map[string]any{"status": model.FpRunStatusFailed, "result": judge.ResultInconclusive, "p_audit": 1.0, "valid_layers": 0,
			"decision_reason": AuditStopInternalError, "layer_results": string(text), "finished_at": now, "bh_state": model.FpBHStateNone,
			"error": AuditStopInternalError}
		if err := model.UpdateFpRunTx(tx, runID, fields); err != nil {
			return err
		}
		if _, err := model.SkipPlannedFpRunRequests(tx, runID); err != nil {
			return err
		}
		_, err = SettleRun(tx, runID, now)
		return err
	})
}

// finalizeInput is everything the judgement of a run reads, loaded outside
// any transaction.
type finalizeInput struct {
	run      *model.FpRun
	def      MethodDefinition
	suite    AuditSuite
	baseline *model.FpBaseline
	data     BaselineData
	record   AuditRecord
	progress auditProgress
	seed     uint64
	source   string
	// requests are the run's rows (planned rows and children), results its
	// probe results of the run's source.
	requests []model.FpRunRequest
	results  []model.FpProbeResult
	// batchIDs maps a layer to the run's batch of that layer; fcQuestions
	// are the questions of its FC batch.
	batchIDs    map[string]string
	fcQuestions map[string]probe.FCQuestion
	// stop is the run's stop reason ("" for a run that completed).
	stop string
	// framed: the usage_inconsistent rule had a token framing.
	framed bool
	now    int64
}

// loadFinalizeInput reads a run's judgement inputs.
func loadFinalizeInput(run *model.FpRun) (finalizeInput, error) {
	in := finalizeInput{run: run, source: runSource(run), progress: decodeAuditProgress(run), now: CurrentDeps().Now().Unix(),
		batchIDs: map[string]string{}, fcQuestions: map[string]probe.FCQuestion{}}
	version, err := model.GetFpMethodVersion(run.MethodVersion)
	if err != nil {
		return in, err
	}
	if version == nil {
		return in, fmt.Errorf("fingerprint: method version %s of run %d does not exist", run.MethodVersion, run.Id)
	}
	if in.def, err = LoadMethodDefinition(version); err != nil {
		return in, err
	}
	if in.def.Suite.Audit == nil {
		return in, fmt.Errorf("fingerprint: method version %s has no audit suite", run.MethodVersion)
	}
	in.suite = *in.def.Suite.Audit
	if in.baseline, err = model.GetFpBaseline(run.BaselineId); err != nil {
		return in, err
	}
	if err := common.UnmarshalJsonStr(string(in.baseline.Data), &in.data); err != nil {
		return in, fmt.Errorf("fingerprint: decode baseline %d: %w", in.baseline.Id, err)
	}
	full, err := model.GetFpRun(run.Id)
	if err != nil {
		return in, err
	}
	in.run = full
	if full.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(full.LayerResults), &in.record); err != nil {
			return in, fmt.Errorf("fingerprint: decode the record of run %d: %w", run.Id, err)
		}
	}
	if full.Seed != "" {
		if in.seed, err = strconv.ParseUint(full.Seed, 16, 64); err != nil {
			return in, fmt.Errorf("fingerprint: seed of run %d: %w", run.Id, err)
		}
	}
	if in.requests, err = model.ListFpRunRequests(run.Id); err != nil {
		return in, err
	}
	if in.results, err = model.ListFpProbeResults(run.Id, "", in.source); err != nil {
		return in, err
	}
	batches, err := loadRunBatches(full)
	if err != nil {
		return in, err
	}
	for _, b := range batches {
		in.batchIDs[b.row.Layer] = b.row.BatchId
		if b.row.Layer != LayerFC {
			continue
		}
		questions, err := b.content.FCQuestions()
		if err != nil {
			return in, err
		}
		for _, q := range questions {
			in.fcQuestions[q.ID] = q
		}
	}
	switch {
	case full.Status == model.FpRunStatusCancelled:
		in.stop = AuditStopCancelled
	case in.progress.Stopped != "":
		in.stop = in.progress.Stopped
	}
	if auditTokenFraming != nil {
		_, in.framed = auditTokenFraming(in.data)
	}
	return in, nil
}

// auditOutcome is the judgement of a run.
type auditOutcome struct {
	record      AuditRecord
	decision    judge.Decision
	flags       []RunPurityFlag
	attribution string
	mix         string
	kbfObs      []judge.KBFObs
	fcObs       judge.FCCounts
}

// judgeAudit judges a run from its inputs (dr §8.2, §8.3); it reads no
// database.
func judgeAudit(in finalizeInput) auditOutcome {
	out := auditOutcome{record: in.record}
	r := &out.record
	if r.Version == "" {
		r.Version = AuditRecordVersionV1
	}
	th := in.def.Thresholds
	resultByID := map[int64]model.FpProbeResult{}
	for _, res := range in.results {
		resultByID[res.Id] = res
	}
	planned := plannedRows(in.requests)
	r.Requests = requestStats(in.requests, r.Requests.Fillers)

	var layers []judge.LayerP
	var hard []string
	// L1 (dr §7.1): one vector per round, invalid samples as 0.
	if rows := layerRows(planned, LayerL1); len(rows) > 0 {
		rounds := map[int]judge.L1Vector{}
		retries := 0
		for _, row := range rows {
			if rounds[row.Round] == nil {
				rounds[row.Round] = judge.L1Vector{}
			}
			count := 0
			if res, ok := resultByID[row.ResultId]; ok && res.Valid {
				count = res.InputTokens
			}
			rounds[row.Round][row.ProbeId] = count
			retries += max(row.Attempts-1, 0)
		}
		vectors := make([]judge.L1Vector, 0, len(rounds))
		for _, round := range slices.Sorted(maps.Keys(rounds)) {
			vectors = append(vectors, rounds[round])
		}
		result := judge.JudgeL1(in.data.ModelKey, l1Library(in.data), vectors)
		mode := cmp.Or(r.Modes.L1, in.suite.L1.Evidence)
		r.L1 = &AuditL1{Mode: mode, Rounds: vectors, Result: result, Retries: retries}
		if mode == AuditModeHard {
			hard = append(hard, result.HardEvidence())
		}
	}
	// KBF (dr §7.2): an item without an answer is an invalid observation.
	if rows := layerRows(planned, LayerKBF); len(rows) > 0 && in.data.KBF != nil {
		kbf := &AuditKBF{BatchID: in.batchIDs[LayerKBF]}
		for _, row := range rows {
			res, ok := resultByID[row.ResultId]
			obs := judge.KBFObs{ItemID: row.ProbeId, Round: row.Round, RequestID: row.Seq, Valid: ok && res.Valid,
				Match: ok && res.Valid && res.Match == model.FpMatchYes}
			out.kbfObs = append(out.kbfObs, obs)
			if row.Round == judge.KBFSecondRound && obs.Valid {
				kbf.Round2Valid++
				if !obs.Match {
					kbf.Round2Disagree++
				}
			}
		}
		kbf.Result = judge.JudgeKBF(in.data.KBF.P0, out.kbfObs, th)
		r.KBF = kbf
		layers = append(layers, kbf.Result.Layer())
	}
	// FC (dr §7.3): the valid answers' categories per question.
	if rows := layerRows(planned, LayerFC); len(rows) > 0 && in.data.FC != nil {
		fc := &AuditFC{BatchID: in.batchIDs[LayerFC], Answered: map[string]int{}}
		out.fcObs = judge.FCCounts{}
		for q := range in.fcQuestions {
			out.fcObs[q] = map[string]int{}
		}
		for _, row := range rows {
			res, ok := resultByID[row.ResultId]
			if !ok || !res.Valid {
				continue
			}
			if out.fcObs[row.ProbeId] == nil {
				out.fcObs[row.ProbeId] = map[string]int{}
			}
			out.fcObs[row.ProbeId][res.Category]++
			fc.Answered[row.ProbeId]++
		}
		fc.Result = judge.JudgeFC(fcReference(in.data.FC, in.fcQuestions), out.fcObs, in.fcQuestions, th, in.seed)
		r.FC = fc
		layers = append(layers, fc.Result.Layer())
	}
	// LINEUP (dr §7.4): the first k valid turns in planned order.
	if rows := layerRows(planned, LayerLineup); len(rows) > 0 {
		if r.Lineup == nil {
			r.Lineup = &AuditLineup{Turns: []AuditLineupTurn{}}
		}
		r.Lineup.BatchID = in.batchIDs[LayerLineup]
		r.Lineup.Evidence = cmp.Or(r.Modes.Lineup, in.suite.Lineup.Evidence)
		r.Lineup.Result = judge.JudgeLineup(lineupUs(rows, r.Lineup.Turns, in.def.Suite.Lineup.Turns), th)
		if r.Lineup.Evidence == AuditModeScored {
			layers = append(layers, r.Lineup.Result.Layer())
		}
	}
	// L0 (dr §7.5).
	var l0Flag, l0Detail string
	if r.L0 != nil && r.L0.Verdict != "" {
		var l0Hard string
		l0Hard, l0Flag, l0Detail = L0Outcome(probe.L0Verdict(r.L0.Verdict), r.L0.Reason, cmp.Or(r.Modes.L0, in.suite.L0.Evidence))
		hard = append(hard, l0Hard)
	}
	if in.stop != "" {
		// A stopped run skips Decide (dr §8.2): its layers are published as
		// judged, but it carries no p-value.
		out.decision = judge.Decision{Result: judge.ResultInconclusive, PAudit: 1, HardEvidence: []string{}, Reason: in.stop}
		r.Stop = in.stop
	} else {
		out.decision = judge.Decide(layers, hard, th)
	}
	r.Decision = out.decision
	if !in.framed && !slices.Contains(r.Notes, noteUsageInconsistentOff) {
		r.Notes = append(r.Notes, noteUsageInconsistentOff)
	}
	out.flags = purityFlags(in, r, l0Flag, l0Detail, resultByID, planned)
	return out
}

// plannedRows are the run's planned rows (not children) that count: a
// spare that was never activated is left out.
func plannedRows(rows []model.FpRunRequest) []model.FpRunRequest {
	var planned []model.FpRunRequest
	for _, row := range rows {
		if row.ParentSeq == 0 && !row.Conditional {
			planned = append(planned, row)
		}
	}
	return planned
}

// layerRows are the planned rows of layer in planned order.
func layerRows(planned []model.FpRunRequest, layer string) []model.FpRunRequest {
	var rows []model.FpRunRequest
	for _, row := range planned {
		if row.Layer == layer {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b model.FpRunRequest) int {
		return cmp.Or(cmp.Compare(a.Round, b.Round), cmp.Compare(a.SampleIdx, b.SampleIdx), cmp.Compare(a.Seq, b.Seq))
	})
	return rows
}

// requestStats counts a run's rows; a planned row still planned counts as
// skipped (finalize skips it).
func requestStats(rows []model.FpRunRequest, fillers int) AuditRequestStats {
	s := AuditRequestStats{Fillers: fillers, FailureClasses: map[string]int{}, InvalidReasons: map[string]int{}}
	for _, row := range rows {
		if row.ParentSeq != 0 {
			s.Children++
			continue
		}
		if row.Conditional {
			continue
		}
		s.Planned++
		if row.SentAt > 0 {
			s.Sent++
		}
		switch row.Status {
		case model.FpRunRequestStatusAnswered:
			s.Answered++
			if row.FailureClass != "" {
				s.Invalid++
				s.InvalidReasons[row.FailureClass]++
			}
		case model.FpRunRequestStatusFailed:
			s.Failed++
			s.FailureClasses[cmp.Or(row.FailureClass, string(failureInternal))]++
		case model.FpRunRequestStatusSkipped, model.FpRunRequestStatusPlanned:
			s.Skipped++
		}
	}
	if len(s.FailureClasses) == 0 {
		s.FailureClasses = nil
	}
	if len(s.InvalidReasons) == 0 {
		s.InvalidReasons = nil
	}
	return s
}

// l1Library is the L1 library of a run: the baseline's own vector and its
// discriminators' vectors, as the calibration uses them.
func l1Library(data BaselineData) judge.L1Library {
	var lib judge.L1Library
	if data.L1 != nil && data.L1.Vector != nil {
		lib.Entries = append(lib.Entries, judge.L1LibraryEntry{ModelKey: data.ModelKey, Family: cmp.Or(data.L1.Family, data.Vendor), Vector: data.L1.Vector})
	}
	for _, d := range data.Discriminators {
		if d.L1 != nil && d.L1.Vector != nil {
			lib.Entries = append(lib.Entries, judge.L1LibraryEntry{ModelKey: d.ModelKey, Family: cmp.Or(d.L1.Family, d.Vendor), Vector: d.L1.Vector})
		}
	}
	return lib
}

// fcReference is the baseline's FC counts of the run's questions as
// judge.FCCounts: column i is category i, the last column "other".
func fcReference(fc *BaselineFC, questions map[string]probe.FCQuestion) judge.FCCounts {
	ref := judge.FCCounts{}
	for id, q := range questions {
		counts := map[string]int{}
		for i, n := range fc.Counts[id] {
			category := probe.FCOther
			if i < len(q.Categories) {
				category = q.Categories[i]
			}
			counts[category] += n
		}
		ref[id] = counts
	}
	return ref
}

// fcCountsOf counts answer categories per question.
func fcCountsOf(pool map[string][]string) judge.FCCounts {
	counts := judge.FCCounts{}
	for q, answers := range pool {
		counts[q] = map[string]int{}
		for _, a := range answers {
			counts[q][a]++
		}
	}
	return counts
}

// lineupUs are the rank variables of the first k valid turns in planned
// order; the invalid turns before them count as NaN (invalid). A planned
// turn without a stored turn (it failed, or was skipped) is invalid.
func lineupUs(rows []model.FpRunRequest, turns []AuditLineupTurn, k int) []float64 {
	bySeq := map[int]AuditLineupTurn{}
	for _, t := range turns {
		bySeq[t.Seq] = t
	}
	us := []float64{}
	valid := 0
	for _, row := range rows {
		if valid >= max(k, 1) {
			break
		}
		t, ok := bySeq[row.Seq]
		if ok && t.Valid {
			us = append(us, t.U)
			valid++
			continue
		}
		us = append(us, math.NaN())
	}
	return us
}

// purityFlags are the run's purity flags (dr §8.3), sorted by name.
func purityFlags(in finalizeInput, r *AuditRecord, l0Flag, l0Detail string, resultByID map[int64]model.FpProbeResult, planned []model.FpRunRequest) []RunPurityFlag {
	rule := in.suite.Purity
	var flags []RunPurityFlag
	add := func(name string, value *float64, detail string) {
		flags = append(flags, RunPurityFlag{Name: name, Value: value, Detail: detail, Source: purityFlagSourceAudit})
	}
	num := func(v float64) *float64 { return &v }
	if l1 := r.L1; l1 != nil {
		switch l1.Result.Outcome {
		case judge.L1HiddenPrompt:
			add(FlagHiddenPrompt, num(float64(l1.Result.Delta)), "")
		case judge.L1Mismatch:
			if l1.Mode != AuditModeHard {
				add(FlagL1Mismatch, nil, strings.Join(l1.Result.Compatible, ","))
			}
		case judge.L1MixedRouting:
			if l1.Mode != AuditModeHard {
				add(FlagL1MixedRouting, nil, "")
			}
		}
	}
	if l0Flag != "" {
		add(l0Flag, nil, l0Detail)
	}
	// Usage, cache and reasoning: the answered probe rows.
	answered, missing, reasoningReported, reasoningNonzero, cached := 0, 0, 0, 0, 0
	probeRows, failed := 0, 0
	for _, row := range planned {
		if row.SlotRole == model.FpSlotRoleFiller || row.Layer == LayerFiller {
			continue
		}
		probeRows++
		if row.Status == model.FpRunRequestStatusFailed {
			failed++
		}
		if row.Status != model.FpRunRequestStatusAnswered {
			continue
		}
		answered++
		if row.UsageState == model.FpUsageMissing || row.UsageState == model.FpUsageZeroed {
			missing++
		}
		res, ok := resultByID[row.ResultId]
		if !ok {
			continue
		}
		if res.ReasoningTokens >= 0 && res.Valid {
			reasoningReported++
			if res.ReasoningTokens > 0 {
				reasoningNonzero++
			}
		}
		if (row.Layer == LayerKBF || row.Layer == LayerFC) && res.CachedTokens > 0 && res.InputTokens >= 0 && res.InputTokens < rule.CacheSuspectMaxPrompt {
			cached++
		}
	}
	if answered >= max(rule.MinAnswers, 1) {
		if share := float64(missing) / float64(answered); share >= rule.UsageMissingRate && missing > 0 {
			add(FlagUsageMissing, num(share), "")
		}
	}
	if in.framed && r.L3.Eligible >= max(rule.MinAnswers, 1) {
		if share := float64(r.L3.Mismatched) / float64(r.L3.Eligible); share >= rule.OutputMismatchRate && r.L3.Mismatched > 0 {
			add(FlagUsageInconsistent, num(share), "")
		}
	}
	if rule.CacheSuspectMin > 0 && cached >= rule.CacheSuspectMin {
		add(FlagCacheSuspected, num(float64(cached)), "")
	}
	if l3 := in.data.L3; l3 != nil && l3.Reasoning.ReasoningReported > 0 {
		lo, _ := stats.Wilson(l3.Reasoning.ReasoningNonzero, l3.Reasoning.ReasoningReported, reasoningWilsonConf)
		if lo >= rule.ReasoningRefMinRate && reasoningReported >= max(rule.MinAnswers, 1) && reasoningNonzero == 0 {
			add(FlagReasoningAbsent, num(lo), "")
		}
	}
	if probeRows > 0 && failed > 0 {
		if rate := float64(failed) / float64(probeRows); rate >= rule.RequestErrorRate {
			add(FlagRequestErrors, num(rate), "")
		}
	}
	slices.SortStableFunc(flags, func(a, b RunPurityFlag) int { return cmp.Compare(a.Name, b.Name) })
	return flags
}

// attributionInput is what attributing a REJECT reads beyond the run:
// the registration's FC answers of each discriminator and the calibration
// rows of the distinguishability matrix.
type attributionInput struct {
	library map[string]judge.FCCounts
	matrix  judge.DistinguishMatrix
}

// loadAttributionInput reads the attribution library (dr §8.4): the
// claimed model's reference counts and each discriminator's substitution
// answers from the baseline's registration run, and the calibration
// report of the claimed model's and each discriminator model's baseline.
func loadAttributionInput(in finalizeInput) (attributionInput, error) {
	a := attributionInput{library: map[string]judge.FCCounts{}, matrix: judge.DistinguishMatrix{}}
	if in.data.FC == nil || len(in.fcQuestions) == 0 {
		return a, nil
	}
	a.library[in.data.ModelKey] = fcReference(in.data.FC, in.fcQuestions)
	distinguish := func(b *model.FpBaseline) map[string]float64 {
		var report CalibrationReport
		if b == nil || b.Calibration == "" || common.UnmarshalJsonStr(string(b.Calibration), &report) != nil {
			return nil
		}
		return report.Distinguish
	}
	if d := distinguish(in.baseline); d != nil {
		a.matrix[in.data.ModelKey] = d
	}
	for _, d := range in.data.Discriminators {
		if d.ModelKey == "" || d.ModelKey == in.data.ModelKey {
			continue
		}
		if _, seen := a.library[d.ModelKey]; !seen && in.data.RunID > 0 {
			rows, err := model.ListFpProbeResults(in.data.RunID, LayerFC, sourceSubstitute+"disc_"+strconv.FormatInt(d.ReferenceID, 10))
			if err != nil {
				return a, err
			}
			if pool := fcAnswerPool(rows, sourceSubstitute+"disc_"+strconv.FormatInt(d.ReferenceID, 10)); len(pool) > 0 {
				a.library[d.ModelKey] = fcCountsOf(pool)
			}
		}
		if _, seen := a.matrix[d.ModelKey]; !seen {
			b, _, err := SelectAuditBaseline(d.ModelKey)
			if err != nil {
				return a, err
			}
			if row := distinguish(b); row != nil {
				a.matrix[d.ModelKey] = row
			}
		}
	}
	return a, nil
}

// runAttribution is fp_runs.attribution.
type runAttribution struct {
	Posterior map[string]float64 `json:"posterior"`
	Top       string             `json:"top"`
	OK        bool               `json:"ok"`
	Reason    string             `json:"reason,omitempty"`
	Library   []string           `json:"library"`
	Alpha     float64            `json:"alpha"`
}

// runMix is fp_runs.mix_estimate: MixPublic's fields with the estimate's
// admin details.
type runMix struct {
	Eps      *float64 `json:"eps,omitempty"`
	EpsMin   *float64 `json:"eps_min,omitempty"`
	EpsMax   *float64 `json:"eps_max,omitempty"`
	Lo       float64  `json:"lo"`
	Hi       float64  `json:"hi"`
	G1Source string   `json:"g1_source,omitempty"`
	Model    string   `json:"model,omitempty"`
	N        int      `json:"n"`
	RBar     float64  `json:"r_bar"`
}

// attribute names the most likely actual model of a REJECT run and
// estimates its substitution rate (dr §8.4), adding the mixed_routing flag
// when the interval excludes 0.
func (out *auditOutcome) attribute(in finalizeInput, a attributionInput) {
	th := in.def.Thresholds
	if len(a.library) > 0 && out.fcObs != nil {
		post := judge.AttributeFC(a.library, out.fcObs, in.fcQuestions, in.suite.Attribution.Alpha)
		top, ok := judge.MostLikelyModel(post, a.matrix, th)
		attr := runAttribution{Posterior: post, Top: top, OK: ok, Library: slices.Sorted(maps.Keys(a.library)), Alpha: in.suite.Attribution.Alpha}
		if !ok {
			attr.Reason = attributionUndetermined
		}
		if text, err := common.Marshal(attr); err == nil {
			out.attribution = string(text)
		}
		out.estimateMix(in, top, ok)
		return
	}
	out.estimateMix(in, "", false)
}

// estimateMix estimates the substitution rate with the attributed model's
// G1, or as the envelope over every discriminator's G1.
func (out *auditOutcome) estimateMix(in finalizeInput, top string, attributed bool) {
	if in.data.KBF == nil || len(out.kbfObs) == 0 {
		return
	}
	th := in.def.Thresholds
	estimate := func(g1 float64) judge.MixResult {
		return judge.EstimateMix(judge.MixInput{Obs: out.kbfObs, R0: in.data.KBF.R0, G1: g1}, th, AuditStream(in.seed, "mix", 0))
	}
	var mix *runMix
	if attributed {
		for _, d := range in.data.Discriminators {
			if d.ModelKey != top {
				continue
			}
			if res := estimate(d.G1); res.Valid {
				eps := res.Eps
				mix = &runMix{Eps: &eps, Lo: res.Lo, Hi: res.Hi, G1Source: mixG1Attributed, Model: top, N: res.N, RBar: res.RBar}
			}
			break
		}
	}
	if mix == nil {
		for _, d := range in.data.Discriminators {
			res := estimate(d.G1)
			if !res.Valid {
				continue
			}
			if mix == nil {
				lo, hi := res.Eps, res.Eps
				mix = &runMix{EpsMin: &lo, EpsMax: &hi, Lo: res.Lo, Hi: res.Hi, G1Source: mixG1Envelope, N: res.N, RBar: res.RBar}
				continue
			}
			*mix.EpsMin, *mix.EpsMax = min(*mix.EpsMin, res.Eps), max(*mix.EpsMax, res.Eps)
			mix.Lo, mix.Hi = min(mix.Lo, res.Lo), max(mix.Hi, res.Hi)
		}
	}
	if mix == nil {
		return
	}
	if text, err := common.Marshal(mix); err == nil {
		out.mix = string(text)
	}
	if mix.Lo > 0 {
		value := cmp.Or(mix.Eps, mix.EpsMax)
		v, lo, hi := *value, mix.Lo, mix.Hi
		out.flags = append(out.flags, RunPurityFlag{Name: FlagMixedRouting, Value: &v, Lo: &lo, Hi: &hi, Source: purityFlagSourceAudit})
		slices.SortStableFunc(out.flags, func(a, b RunPurityFlag) int { return cmp.Compare(a.Name, b.Name) })
	}
}

// columns are the run's final columns (dr §8.6).
func (out *auditOutcome) columns(in finalizeInput) (*finalColumns, error) {
	d := out.decision
	status := model.FpRunStatusSucceeded
	errText := ""
	switch {
	case in.stop == AuditStopCancelled:
		status = model.FpRunStatusCancelled
	case in.stop != "":
		status = model.FpRunStatusFailed
		errText = cmp.Or(in.progress.StopClass, in.stop)
		if in.progress.StopStatus > 0 {
			errText += " " + strconv.Itoa(in.progress.StopStatus)
		}
	}
	bh := ""
	switch {
	case len(d.HardEvidence) > 0:
		bh = model.FpBHStateHard
	case d.ValidLayers == 0:
		bh = model.FpBHStateNone
	}
	record, err := common.Marshal(out.record)
	if err != nil {
		return nil, err
	}
	flags := []RunPurityFlag{}
	if out.flags != nil {
		flags = out.flags
	}
	flagText, err := common.Marshal(flags)
	if err != nil {
		return nil, err
	}
	finishedAt := in.now
	if in.run.Status == model.FpRunStatusCancelled && in.run.FinishedAt > 0 {
		finishedAt = in.run.FinishedAt
	}
	fields := map[string]any{
		"status":          status,
		"result":          d.Result,
		"p_audit":         d.PAudit,
		"valid_layers":    d.ValidLayers,
		"decision_reason": d.Reason,
		"layer_results":   string(record),
		"purity_flags":    string(flagText),
		"attribution":     out.attribution,
		"mix_estimate":    out.mix,
		"finished_at":     finishedAt,
		"bh_state":        bh,
		"error":           errText,
	}
	return &finalColumns{fields: fields, record: out.record}, nil
}
