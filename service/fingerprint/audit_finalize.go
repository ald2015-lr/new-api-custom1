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
	"github.com/QuantumNous/new-api/setting/operation_setting"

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

// ErrAuditRunIncomplete: FinalizeAuditRun was asked to finalize a running
// run that is neither complete nor stopped, nor past its window's grace.
var ErrAuditRunIncomplete = errors.New("fingerprint: the run is still sending its requests")

// FinalizeAuditRun finalizes a run (dr §8): a running run that is complete,
// stopped or past its window's grace, a run root cancelled after it
// started, or a finished run whose audit entry is still missing (the
// maintenance replay; its stored columns are kept). A running run that is
// still sending is refused with ErrAuditRunIncomplete. A run that is already
// final and logged is left alone, so a retried or concurrent finalize writes
// and logs it once.
func FinalizeAuditRun(ctx context.Context, runID int64) error {
	_, err := finalizeAuditRun(ctx, runID, "", true)
	return err
}

// FinalizeAuditRunStopped finalizes a running run as stopped with reason,
// whatever its slots have done: the orphan sweep of the maintenance task
// finalizes a run nobody advances any more with AuditStopInterrupted (dr
// §11 step 3). The run finishes failed and INCONCLUSIVE with reason as its
// decision reason, and is logged when it sent a probe. A run stopped or
// cancelled before keeps its own reason; any other run is finalized as
// FinalizeAuditRun does.
func FinalizeAuditRunStopped(ctx context.Context, runID int64, reason string) error {
	if reason == "" {
		return errors.New("fingerprint: a stopped finalize needs its stop reason")
	}
	_, err := finalizeAuditRun(ctx, runID, reason, false)
	return err
}

// finalizeAuditRun finalizes a run with stop as the stop reason of a running
// run that has none; requireComplete refuses a running run that is still
// sending. It reports whether this call wrote the run's final columns (the
// post-audit pipeline runs only then).
//
// The judgement, the final columns, the settlement and, for a run that is
// loggable once its lost requests are counted, the audit entry are written in
// one transaction that holds the run row (dr §8.6): the transaction
// AppendForSubject runs, retried the same way on model.IsFpLogRetryable,
// whose append is skipped for a run that gets no entry. The rows the
// judgement reads are read inside it, so the record, the probe count and the
// entry's results digest describe the same rows. A channel run's REJECT
// records its incident action in that transaction and notifies root after
// it (dr §12.3); a drift run is finalized by finalizeDrift (dr §13.3).
func finalizeAuditRun(ctx context.Context, runID int64, stop string, requireComplete bool) (bool, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return false, err
	}
	if run.Kind == model.FpRunKindDrift {
		return finalizeDrift(ctx, run, stop, requireComplete)
	}
	if !slices.Contains([]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel}, run.Kind) {
		return false, ErrAuditFinalizeUnsupported
	}
	if !finalizable(run) && (!finished(run) || run.LogIndex >= 0 || !auditLoggable(run)) {
		return false, nil
	}
	var in *finalizeInput
	var rc *auditRunCtx
	if finalizable(run) {
		loaded, loadedCtx, err := loadFinalizeInput(run)
		if err != nil {
			return false, err
		}
		in, rc = &loaded, loadedCtx
	}
	now := CurrentDeps().Now().Unix()
	wrote := false
	err = retryLogTx(ctx, func(tx *gorm.DB) error {
		wrote = false
		locked, err := model.LockFpRun(tx, runID)
		if err != nil {
			return err
		}
		if locked.LogIndex >= 0 {
			return nil
		}
		switch {
		case finalizable(locked) && in == nil:
			return fmt.Errorf("fingerprint: run %d became finalizable while it was read", runID)
		case finalizable(locked):
			if wrote, err = finalizeLocked(tx, *in, rc, locked, stop, requireComplete, now); err != nil {
				return err
			}
		case finished(locked):
			// The replay of a finished run keeps its stored columns.
			if _, err := model.SkipPlannedFpRunRequests(tx, runID); err != nil {
				return err
			}
			if _, err := SettleRun(tx, runID, now); err != nil {
				return err
			}
		default:
			return fmt.Errorf("fingerprint: run %d is %s and cannot be finalized", runID, locked.Status)
		}
		current, err := model.GetFpRunTx(tx, runID)
		if err != nil || !auditLoggable(current) {
			return err
		}
		var incident func(tx *gorm.DB, e AppendedEntry) error
		if current.Kind == model.FpRunKindChannel && current.Result == judge.ResultReject {
			// Its incident row is locked after the budget rows and before
			// the log state (dr §2.3, §12.3).
			if incident, err = channelIncidentAction(tx, current, now); err != nil {
				return err
			}
		}
		var record AuditRecord
		if current.LayerResults != "" {
			if err := common.UnmarshalJsonStr(string(current.LayerResults), &record); err != nil {
				return fmt.Errorf("fingerprint: decode the record of run %d: %w", runID, err)
			}
		}
		rows, err := model.ListFpProbeResultsTx(tx, runID, "", "")
		if err != nil {
			return err
		}
		a, err := NewAuditEntry(tx, current, record, rows)
		if err != nil {
			return err
		}
		e, err := AppendLogEntryTx(tx, a)
		if err != nil {
			return err
		}
		if err := model.UpdateFpRunTx(tx, runID, map[string]any{"log_index": e.Index}); err != nil {
			return err
		}
		if incident != nil {
			return incident(tx, e)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if wrote && run.Kind == model.FpRunKindChannel {
		notifyChannelReject(runID)
	}
	return wrote, nil
}

// finalizeLocked writes the final columns of a run whose row tx holds:
// it charges the rows whose outcome was lost, reads the run's rows and
// results, judges them (and attributes a REJECT), writes the columns, skips
// the remaining planned rows and settles the run. It reports whether it
// wrote the columns.
func finalizeLocked(tx *gorm.DB, in finalizeInput, rc *auditRunCtx, locked *model.FpRun, stop string, requireComplete bool, now int64) (bool, error) {
	in, err := finalizeRows(tx, in, rc, locked, stop, requireComplete, now)
	if err != nil {
		return false, err
	}
	out := judgeAudit(in)
	if out.decision.Result == judge.ResultReject {
		attr, err := loadAttributionInput(tx, in)
		if err != nil {
			return false, err
		}
		out.attribute(in, attr)
	}
	if err := finalizeWrite(tx, in, out); err != nil {
		return false, err
	}
	return true, nil
}

// finalizeRows completes in for the judgement of a run whose row tx holds:
// the run, its record and progress, its stop reason (cancelled for a run
// root cancelled, else its stored stop, else stop), and, after the rows
// whose outcome was lost are charged, its rows and its results of the
// run's source. requireComplete refuses a running run that is neither
// stopped, done, nor past its window's grace with ErrAuditRunIncomplete.
func finalizeRows(tx *gorm.DB, in finalizeInput, rc *auditRunCtx, locked *model.FpRun, stop string, requireComplete bool, now int64) (finalizeInput, error) {
	runID := locked.Id
	rows, err := model.ListFpRunRequestsTx(tx, runID)
	if err != nil {
		return in, err
	}
	in.run, in.now, in.progress = locked, now, decodeAuditProgress(locked)
	in.record = AuditRecord{}
	if locked.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(locked.LayerResults), &in.record); err != nil {
			return in, fmt.Errorf("fingerprint: decode the record of run %d: %w", runID, err)
		}
	}
	switch {
	case locked.Status == model.FpRunStatusCancelled:
		in.stop = AuditStopCancelled
	case in.progress.Stopped != "":
		in.stop = in.progress.Stopped
	default:
		in.stop = stop
	}
	timeout := int64(max(operation_setting.GetFingerprintSetting().AuditRequestTimeoutSeconds, 1))
	if requireComplete && in.stop == "" && now <= locked.WindowEnd+auditGraceSeconds(timeout) {
		if done, _ := auditSlotsDone(rows, in.record, in.def.Suite.Lineup.Turns); !done {
			return in, ErrAuditRunIncomplete
		}
	}
	recovered, err := rc.recoverSentTx(tx, rows, now)
	if err != nil {
		return in, err
	}
	if recovered > 0 {
		if rows, err = model.ListFpRunRequestsTx(tx, runID); err != nil {
			return in, err
		}
		if in.run, err = model.GetFpRunTx(tx, runID); err != nil {
			return in, err
		}
	}
	in.requests = rows
	if in.results, err = model.ListFpProbeResultsTx(tx, runID, "", in.source); err != nil {
		return in, err
	}
	return in, nil
}

// finalizeWrite writes the run's final columns of out, skips its remaining
// planned rows and settles it, in tx, which holds the run row.
func finalizeWrite(tx *gorm.DB, in finalizeInput, out auditOutcome) error {
	final, err := out.columns(in)
	if err != nil {
		return err
	}
	if err := model.UpdateFpRunTx(tx, in.run.Id, final); err != nil {
		return err
	}
	if _, err := model.SkipPlannedFpRunRequests(tx, in.run.Id); err != nil {
		return err
	}
	_, err = SettleRun(tx, in.run.Id, in.now)
	return err
}

// finalizable reports whether a run's final columns are still to write:
// it runs, or root cancelled it after it started and it has no result yet
// (a settlement alone does not finalize it).
func finalizable(run *model.FpRun) bool {
	return run.Status == model.FpRunStatusRunning ||
		run.Status == model.FpRunStatusCancelled && run.StartedAt > 0 && run.Result == "" && run.LogIndex < 0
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

// failAuditRun fails a running run internal_error after its third failed
// finalize (dr §6.6), without a log entry: the maintenance replay logs a
// run that sent probes later. It charges the rows whose outcome was lost
// (at their worst case when the run's batches still open), settles the run
// and skips its planned rows.
func failAuditRun(runID, now int64) error {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	rc := &auditRunCtx{run: run, source: runSource(run), firstSent: map[int64]int64{}}
	if err := rc.load(); err != nil {
		// Its stored data does not read: lost rows are charged the least
		// estimate of a request, at the reference's price when it reads.
		rc = &auditRunCtx{run: run, source: rc.source, firstSent: rc.firstSent}
		if baseline, err := model.GetFpBaseline(run.BaselineId); err == nil {
			if price, _, err := baselineReference(baseline); err == nil {
				rc.price = price
			}
		}
	}
	return model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, runID)
		if err != nil {
			return err
		}
		if run.Status != model.FpRunStatusRunning {
			return nil
		}
		rows, err := model.ListFpRunRequestsTx(tx, runID)
		if err != nil {
			return err
		}
		if _, err := rc.recoverSentTx(tx, rows, now); err != nil {
			return err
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

// finalizeInput is everything the judgement of a run reads. The method,
// baseline, batches and L1 library are loaded before the finalize
// transaction; the run, its record, rows and results inside it.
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
	// catalogue are the active and stale baselines of every model, l1Library
	// the L1 library built from them (dr §7.1).
	catalogue []model.FpBaseline
	l1Library judge.L1Library
	// stop is the run's stop reason ("" for a run that completed).
	stop string
	// framed: the usage_inconsistent rule had a token framing.
	framed bool
	now    int64
}

// loadFinalizeInput reads what the judgement of a run needs beyond its own
// rows: the run's context (method, baseline, opened batches and request
// specs, which price the rows whose outcome was lost) and the catalogue of
// active and stale baselines with the L1 library built from it.
func loadFinalizeInput(run *model.FpRun) (finalizeInput, *auditRunCtx, error) {
	rc := &auditRunCtx{run: run, source: runSource(run), firstSent: map[int64]int64{}}
	if err := rc.load(); err != nil {
		return finalizeInput{}, nil, err
	}
	catalogue, err := model.ListFpBaselinesInStatuses([]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return finalizeInput{}, nil, err
	}
	in := finalizeInput{run: run, def: rc.def, suite: rc.suite, baseline: rc.baseline, data: rc.data, seed: rc.seed, source: rc.source,
		batchIDs: rc.batchIDs, fcQuestions: rc.fc, catalogue: catalogue, l1Library: auditL1Library(rc.baseline, rc.data, catalogue)}
	if auditTokenFraming != nil {
		_, in.framed = auditTokenFraming(in.data, in.def.Suite.Passive)
	}
	return in, rc, nil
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
	if in.suite.FillerRule != nil {
		sent := 0
		for _, row := range planned {
			if row.SlotRole == model.FpSlotRoleFiller && (row.Status == model.FpRunRequestStatusAnswered ||
				row.Status == model.FpRunRequestStatusFailed && row.SentAt > 0) {
				sent++
			}
		}
		r.Requests.FillersSent = &sent
	}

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
		result := judge.JudgeL1(in.data.ModelKey, in.l1Library, vectors)
		mode := cmp.Or(r.Modes.L1, in.suite.L1.Evidence)
		r.L1 = &AuditL1{Mode: mode, Rounds: vectors, Result: result, Retries: retries}
		if mode == AuditModeHard {
			hard = append(hard, result.HardEvidence())
		}
	}
	// KBF (dr §7.2): an item without an answer is an invalid observation.
	if rows := layerRows(planned, LayerKBF); len(rows) > 0 && in.data.KBF != nil {
		kbf := &AuditKBF{BatchID: in.batchIDs[LayerKBF]}
		out.kbfObs = kbfObservations(rows, resultByID)
		for _, obs := range out.kbfObs {
			if obs.Round == judge.KBFSecondRound && obs.Valid {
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
		fc := &AuditFC{BatchID: in.batchIDs[LayerFC]}
		out.fcObs, fc.Answered = fcObservations(rows, resultByID, in.fcQuestions)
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

// kbfObservations are the KBF observations of a run's planned KBF rows in
// planned order; an item without a valid answer is an invalid observation.
func kbfObservations(rows []model.FpRunRequest, resultByID map[int64]model.FpProbeResult) []judge.KBFObs {
	obs := make([]judge.KBFObs, 0, len(rows))
	for _, row := range rows {
		res, ok := resultByID[row.ResultId]
		obs = append(obs, judge.KBFObs{ItemID: row.ProbeId, Round: row.Round, RequestID: row.Seq, Valid: ok && res.Valid,
			Match: ok && res.Valid && res.Match == model.FpMatchYes})
	}
	return obs
}

// fcObservations counts the categories of the valid answers of a run's
// planned FC rows per question, every question of questions included, and
// the valid answers per question.
func fcObservations(rows []model.FpRunRequest, resultByID map[int64]model.FpProbeResult, questions map[string]probe.FCQuestion) (judge.FCCounts, map[string]int) {
	counts, answered := judge.FCCounts{}, map[string]int{}
	for q := range questions {
		counts[q] = map[string]int{}
	}
	for _, row := range rows {
		res, ok := resultByID[row.ResultId]
		if !ok || !res.Valid {
			continue
		}
		if counts[row.ProbeId] == nil {
			counts[row.ProbeId] = map[string]int{}
		}
		counts[row.ProbeId][res.Category]++
		answered[row.ProbeId]++
	}
	return counts, answered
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

// auditL1Library is the L1 library an audit's L1 layer is judged with (dr
// §7.1): every active or stale baseline's vector and its discriminators'
// vectors, as the calibration builds it, family the vendor. JudgeL1 keeps
// the first entry of a model key, so the run's own baseline comes first,
// then official before other measurements, a model's own baseline before a
// discriminator measurement of it, and newer before older. A baseline whose
// data does not read is left out.
func auditL1Library(own *model.FpBaseline, ownData BaselineData, catalogue []model.FpBaseline) judge.L1Library {
	type candidate struct {
		entry      judge.L1LibraryEntry
		official   bool
		discerning bool // a discriminator's vector, not the model's own baseline
		baselineID int64
	}
	var lib judge.L1Library
	if ownData.L1 != nil && ownData.L1.Vector != nil {
		lib.Entries = append(lib.Entries, judge.L1LibraryEntry{ModelKey: ownData.ModelKey, Family: cmp.Or(ownData.L1.Family, ownData.Vendor), Vector: ownData.L1.Vector})
	}
	var candidates []candidate
	addDiscriminators := func(b *model.FpBaseline, data BaselineData) {
		for _, d := range data.Discriminators {
			if d.L1 != nil && d.L1.Vector != nil && d.ModelKey != "" {
				candidates = append(candidates, candidate{judge.L1LibraryEntry{ModelKey: d.ModelKey, Family: cmp.Or(d.L1.Family, d.Vendor), Vector: d.L1.Vector},
					d.SourceType == SourceTypeOfficial, true, b.Id})
			}
		}
	}
	if own != nil {
		addDiscriminators(own, ownData)
	}
	for i := range catalogue {
		b := &catalogue[i]
		if own != nil && b.Id == own.Id {
			continue
		}
		var data BaselineData
		if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
			common.SysError(common.LogText("fingerprint: baseline %d data cannot be read; it is left out of the L1 library", b.Id))
			continue
		}
		if data.L1 != nil && data.L1.Vector != nil {
			candidates = append(candidates, candidate{judge.L1LibraryEntry{ModelKey: b.ModelKey, Family: cmp.Or(data.L1.Family, data.Vendor), Vector: data.L1.Vector},
				b.SourceType == SourceTypeOfficial, false, b.Id})
		}
		addDiscriminators(b, data)
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		rank := func(c candidate) int {
			r := 0
			if !c.official {
				r += 2
			}
			if c.discerning {
				r++
			}
			return r
		}
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.baselineID, a.baselineID))
	})
	for _, c := range candidates {
		lib.Entries = append(lib.Entries, c.entry)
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

// loadAttributionInput reads the attribution library (dr §8.4) with tx: the
// claimed model's reference counts and each discriminator's substitution
// answers from the baseline's registration run, and the distinguishability
// rows of the claimed model's baseline and of the audit baseline of each
// discriminator model in the catalogue (official first, dr §5.2). A
// calibration report that does not read leaves that model's row out: it
// can only keep the attribution from naming a model.
func loadAttributionInput(tx *gorm.DB, in finalizeInput) (attributionInput, error) {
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
			source := sourceSubstitute + "disc_" + strconv.FormatInt(d.ReferenceID, 10)
			rows, err := model.ListFpProbeResultsTx(tx, in.data.RunID, LayerFC, source)
			if err != nil {
				return a, err
			}
			if pool := fcAnswerPool(rows, source); len(pool) > 0 {
				counts := judge.FCCounts{}
				for q, answers := range pool {
					counts[q] = map[string]int{}
					for _, answer := range answers {
						counts[q][answer]++
					}
				}
				a.library[d.ModelKey] = counts
			}
		}
		if _, seen := a.matrix[d.ModelKey]; !seen {
			var own []model.FpBaseline
			for _, b := range in.catalogue {
				if b.ModelKey == d.ModelKey {
					own = append(own, b)
				}
			}
			if row := distinguish(auditBaseline(own)); row != nil {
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
func (out *auditOutcome) columns(in finalizeInput) (map[string]any, error) {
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
	case in.run.Kind == model.FpRunKindChannel || in.run.Kind == model.FpRunKindDrift:
		// Never in the model's monitoring (dr §12.2, §13.3).
		bh = model.FpBHStateNone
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
	return fields, nil
}
