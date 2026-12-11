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
	"context"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// Drift checks (dr §13): every active baseline's reference is measured
// again each drift_interval_days, on the reference pool: the L1 recount,
// every KBF item of the baseline once, and a quarter of its FC samples. A
// check that passes keeps the baseline fresh; one that rejects marks it
// stale, and the model's audits stop until a new baseline is registered.
// Each check that sent a request is logged as a drift entry about the
// baseline, never as an audit.

const (
	// driftWindowSeconds is how long a drift run sends: every request is
	// due at its start and paced by the reference concurrency only, and a
	// failed one is retried, and the run is finalized, within this time.
	driftWindowSeconds int64 = 6 * 3600
	// driftRetrySeconds is how long after a check that did not pass the
	// next one is due, and how long a check the reference budget refused
	// waits.
	driftRetrySeconds int64 = 24 * 3600
	// driftFailedRunsLookback bounds the runs read for the drift_failed
	// notice.
	driftFailedRunsLookback = 20
	// driftHardL1Changed is the hard evidence of an L1 recount that differs
	// from the baseline's vector.
	driftHardL1Changed = "l1_changed"
)

// Decisions of a drift entry, for PASS, REJECT and INCONCLUSIVE.
const (
	DriftDecisionFresh        = "fresh"
	DriftDecisionStale        = "stale"
	DriftDecisionInconclusive = "inconclusive"
)

var (
	// errDriftBaselineInactive: the baseline cannot be checked for drift
	// (driftCheckable), so no drift check is queued for it.
	errDriftBaselineInactive = errors.New("fingerprint: the baseline cannot be checked for drift")
	// errDriftPostponed rolls back a drift start the reference budget
	// refused.
	errDriftPostponed = errors.New("fingerprint: the reference budget postponed the drift check")
	// errDriftNotCheckable is the console message of a drift check asked
	// for a baseline that is neither active nor stale (ds §5.1).
	errDriftNotCheckable = "Only an active or stale baseline can be checked for drift"
)

// driftCheckable reports whether a drift check with trigger may check a
// baseline in status: an active one always; a stale one only on root's
// request (POST /baselines/:id/drift; ds §5.1), never by the schedule or a
// review re-check. A check of a stale baseline records in the log whether
// its reference still answers as registered; it leaves the baseline stale
// whatever its result, since only a re-registration whose cost root
// confirmed replaces it (binding decision 4, dr §13.3).
func driftCheckable(status, trigger string) bool {
	return status == model.FpBaselineStatusActive ||
		status == model.FpBaselineStatusStale && trigger == model.FpTriggerManual
}

// RunReferenceTask is the run of the fingerprint_reference system task (dr
// §17): it queues the drift checks that are due, then runs one drift tick.
func RunReferenceTask(ctx context.Context, report func(done, total int)) (TickSummary, error) {
	planned, planErr := PlanDriftChecks(CurrentDeps().Now().Unix())
	summary, err := RunAuditTick(ctx, model.FpRunKindDrift, report)
	summary.RunsPlanned = planned
	if planErr != nil {
		summary.Errors++
		common.SysError(common.LogText("fingerprint drift planning failed: %v", planErr))
	}
	return summary, errors.Join(planErr, err)
}

// PlanDriftChecks queues the due drift checks at now (dr §13.1) and returns
// how many it queued: one per active baseline whose last passed check (else
// its capture) is drift_interval_days old, or whose last check that did not
// pass finished a day ago, and that has none pending or running. It runs
// on a lab instance too, so the lab's baseline stays fresh for its
// evaluation runs; nothing is queued while the feature is off.
func PlanDriftChecks(now int64) (int, error) {
	s := operation_setting.GetFingerprintSetting()
	if !s.Enabled {
		return 0, nil
	}
	baselines, err := model.ListFpBaselinesInStatuses([]string{model.FpBaselineStatusActive})
	if err != nil {
		return 0, err
	}
	queued := 0
	for i := range baselines {
		due, active, err := driftSchedule(model.DB, &baselines[i], driftInterval(s))
		if err != nil {
			return queued, err
		}
		if active != nil || due > now {
			continue
		}
		_, created, err := enqueueDrift(baselines[i].Id, model.FpTriggerScheduled, now)
		if errors.Is(err, errDriftBaselineInactive) {
			continue
		}
		if err != nil {
			return queued, err
		}
		if created {
			queued++
		}
	}
	return queued, nil
}

// EnqueueDriftCheck queues a drift check of the baseline now (dr §18 POST
// /baselines/:id/drift) and returns its run, or the baseline's pending or
// running check with created false. An active or a stale baseline can be
// checked (driftCheckable). An unknown id is refused with "Invalid ID", a
// baseline in any other status with "Only an active or stale baseline can
// be checked for drift".
func EnqueueDriftCheck(baselineID int64) (runID int64, created bool, err error) {
	runID, created, err = enqueueDrift(baselineID, model.FpTriggerManual, CurrentDeps().Now().Unix())
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return 0, false, common.NewMessage("Invalid ID")
	case errors.Is(err, errDriftBaselineInactive):
		return 0, false, common.NewMessage(errDriftNotCheckable)
	}
	return runID, created, err
}

// enqueueDrift queues a drift check with trigger of a baseline it may check
// (driftCheckable) at now, under the baseline's row lock, unless one is
// pending or running; it returns that one then.
func enqueueDrift(baselineID int64, trigger string, now int64) (runID int64, created bool, err error) {
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		runID, created = 0, false
		baseline, err := model.LockFpBaseline(tx, baselineID)
		if err != nil {
			return err
		}
		if !driftCheckable(baseline.Status, trigger) {
			return errDriftBaselineInactive
		}
		active, err := model.ListActiveFpRunsOfModelTx(tx, baseline.ModelKey, []string{model.FpRunKindDrift})
		if err != nil {
			return err
		}
		for _, r := range active {
			if r.BaselineId == baseline.Id {
				runID = r.Id
				return nil
			}
		}
		run := &model.FpRun{Kind: model.FpRunKindDrift, Path: model.FpPathReference, ModelKey: baseline.ModelKey, BaselineId: baseline.Id,
			ReferenceId: baseline.ReferenceId, Status: model.FpRunStatusPending, ScheduledAt: now, TriggerKind: trigger,
			BudgetLine: model.FpBudgetLineDrift, CreatedAt: now, LogIndex: model.FpLogIndexNone}
		if err := model.CreateFpRunTx(tx, run); err != nil {
			return err
		}
		runID, created = run.Id, true
		return nil
	})
	return runID, created, err
}

// driftInterval is drift_interval_days in seconds.
func driftInterval(s *operation_setting.FingerprintSetting) int64 {
	return int64(max(s.DriftIntervalDays, 1)) * secondsPerDay
}

// driftSchedule is when the next drift check of b is due, read with db:
// interval after its last passed check (else its capture), and not before
// a day after its last check that did not pass. active is its pending or
// running check, if any.
func driftSchedule(db *gorm.DB, b *model.FpBaseline, interval int64) (due int64, active *model.FpRun, err error) {
	due = max(b.VerifiedAt, b.CapturedAt) + interval
	runs, err := model.ListFpRunsOfBaselineTx(db, model.FpRunKindDrift, b.Id, 1)
	if err != nil || len(runs) == 0 {
		return due, nil, err
	}
	last := runs[0]
	switch {
	case last.Status == model.FpRunStatusPending || last.Status == model.FpRunStatusRunning:
		return due, &last, nil
	case last.Result != judge.ResultPass:
		due = max(due, max(last.FinishedAt, last.CreatedAt)+driftRetrySeconds)
	}
	return due, nil, nil
}

// driftDueAhead is the expected reference cost of the drift checks that
// may start on the budget day of now (dr §16.3): the pending ones scheduled
// before the day ends whose trigger may check their baseline
// (driftCheckable; root's check of a stale baseline included) and the
// active baselines whose scheduled check falls due by then. An e2e audit's
// reference part leaves room for them. It is read before the audit's start
// transaction.
func driftDueAhead(now int64) (Amount, error) {
	s := operation_setting.GetFingerprintSetting()
	def, err := activeAuditMethod(model.DB)
	if errors.Is(err, ErrAuditIncompatible) {
		return Amount{}, nil
	}
	if err != nil {
		return Amount{}, err
	}
	baselines, err := model.ListFpBaselinesInStatuses([]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return Amount{}, err
	}
	end := BudgetDayStart(now) + budgetDaySeconds
	var total Amount
	for i := range baselines {
		b := &baselines[i]
		due, active, err := driftSchedule(model.DB, b, driftInterval(s))
		if err != nil {
			return Amount{}, err
		}
		switch {
		case active != nil && active.Status == model.FpRunStatusPending && active.ScheduledAt < end && driftCheckable(b.Status, active.TriggerKind):
		case active == nil && due < end && b.Status == model.FpBaselineStatusActive:
		default:
			continue
		}
		var data BaselineData
		if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
			continue
		}
		prof, err := BaselineTokens(b.Id)
		if err != nil {
			return Amount{}, err
		}
		price, _, err := baselineReference(b)
		if err != nil {
			return Amount{}, err
		}
		expected, _, _, _ := EstimateRun(nominalDriftSlots(def, data, s), prof, data.Profile.Limits, 0, price)
		total = total.Add(expected)
	}
	return total, nil
}

// nominalDriftSlots are the paid rows of a drift check of a baseline with
// data under def, for a cost estimate: the L1 recount unless it is counted
// free, every KBF item KBFPasses times, and every FC question of the
// baseline driftFCSamples times. They carry layers only.
func nominalDriftSlots(def MethodDefinition, data BaselineData, s *operation_setting.FingerprintSetting) []model.FpRunRequest {
	rule := def.Suite.Audit.Drift
	var slots []model.FpRunRequest
	add := func(layer string, n int) {
		for range max(n, 0) {
			slots = append(slots, model.FpRunRequest{Layer: layer})
		}
	}
	if rule.L1Recount && data.L1 != nil && data.L1.Method != l1MethodCount {
		add(LayerL1, len(driftL1Strings(def, data)))
	}
	if data.KBF != nil {
		add(LayerKBF, data.KBF.Items*max(rule.KBFPasses, 1))
	}
	if data.FC != nil {
		add(LayerFC, len(data.FC.Counts)*driftFCSamples(data, rule, s))
	}
	return slots
}

// driftL1Strings are the method's L1 strings the baseline's vector holds,
// in the method's order.
func driftL1Strings(def MethodDefinition, data BaselineData) []string {
	if data.L1 == nil {
		return nil
	}
	var ids []string
	for _, s := range def.Suite.L1.Strings {
		if _, ok := data.L1.Vector[s.ID]; ok {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// driftFCSamples is the samples per FC question of a drift check:
// FCFraction of the baseline's reference samples (fc_reference_samples when
// the baseline does not state them), at least one.
func driftFCSamples(data BaselineData, rule AuditDriftRule, s *operation_setting.FingerprintSetting) int {
	base := s.FCReferenceSamples
	if data.FC != nil && data.FC.ReferenceSamples > 0 {
		base = data.FC.ReferenceSamples
	}
	return max(int(math.Round(float64(base)*rule.FCFraction)), 1)
}

// ---------------------------------------------------------------------------
// Start (dr §13.1)
// ---------------------------------------------------------------------------

// StartDriftRun starts a pending drift run at now (dr §13.1): §6.2 without
// the status row and the batch draw. In one transaction it claims the run,
// passes the gates (feature, method, the baseline still one the run's
// trigger may check (driftCheckable), its reference priced under USD caps,
// the baseline compatible, log gate 0 with the baseline and no batch),
// plans every
// request at the start (the L1 recount, each KBF item KBFPasses times, each
// FC question driftFCSamples times) on the baseline's reference, and admits
// the run to the reference pool. A refused admission rolls the start back
// and postpones the run by a day (Deferred); another refusal cancels it.
func StartDriftRun(ctx context.Context, runID, now int64) (StartOutcome, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return StartOutcome{}, err
	}
	if run.Status != model.FpRunStatusPending {
		return StartOutcome{Lost: true}, nil
	}
	if run.Kind != model.FpRunKindDrift {
		return StartOutcome{}, fmt.Errorf("fingerprint: run %d of kind %s is not a drift check", run.Id, run.Kind)
	}
	if err := ctx.Err(); err != nil {
		return StartOutcome{}, err
	}
	prep, err := prepareDriftStart(run)
	var stored *storedDataError
	if errors.As(err, &stored) {
		common.SysError(common.LogText("fingerprint drift run %d model %s: the stored data of baseline %d cannot be read", run.Id, run.ModelKey, run.BaselineId))
		return cancelAtStart(run, &startRefusal{reason: AuditStopInternalError})
	}
	if err != nil {
		return StartOutcome{}, err
	}
	start := &driftStart{s: operation_setting.GetFingerprintSetting(), now: now, prep: prep, rand: newSecretRand()}
	var out StartOutcome
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		start.tx = tx
		claimed, err := model.ClaimPendingFpRun(tx, run.Id, now)
		if err != nil {
			return err
		}
		if !claimed {
			out.Lost = true
			return nil
		}
		if start.run, err = model.GetFpRunTx(tx, run.Id); err != nil {
			return err
		}
		return start.begin()
	})
	var refusal *startRefusal
	switch {
	case errors.As(err, &refusal):
		return cancelAtStart(run, refusal)
	case errors.Is(err, errDriftPostponed):
		moved, err := postponeDrift(run.Id, now+driftRetrySeconds)
		if err != nil {
			return StartOutcome{}, err
		}
		return StartOutcome{Deferred: moved, Lost: !moved}, nil
	case err != nil:
		return StartOutcome{}, err
	case out.Lost:
		return out, nil
	}
	if err := NotifyBudgetOverdraft(start.admission); err != nil {
		common.SysError(common.LogText("fingerprint budget overdraft notice of run %d could not be sent: %v", run.Id, err))
	}
	return StartOutcome{Started: true, Admission: start.admission}, nil
}

// postponeDrift moves a pending drift run's start to until; false when it
// is no longer pending.
func postponeDrift(runID, until int64) (bool, error) {
	moved := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, runID)
		if err != nil || run.Status != model.FpRunStatusPending {
			return err
		}
		moved = true
		return model.UpdateFpRunTx(tx, runID, map[string]any{"scheduled_at": until})
	})
	return moved && err == nil, err
}

// driftStartPrep is what a drift start reads before its transaction: the
// baseline (nil when it is gone), its data, token means and reference
// price, and its KBF and FC batches opened in memory, in the baseline's
// order (discarded batches left out).
type driftStartPrep struct {
	baseline *model.FpBaseline
	data     BaselineData
	profile  BaselineTokenProfile
	price    Price
	batches  []*model.FpProbeBatch
	contents map[string]BatchContent
}

func prepareDriftStart(run *model.FpRun) (driftStartPrep, error) {
	var prep driftStartPrep
	baseline, err := model.GetFpBaseline(run.BaselineId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return prep, nil
	}
	if err != nil {
		return prep, err
	}
	if err := common.UnmarshalJsonStr(string(baseline.Data), &prep.data); err != nil {
		return prep, &storedDataError{err}
	}
	prep.baseline = baseline
	if prep.profile, err = BaselineTokens(baseline.Id); err != nil {
		return prep, err
	}
	if prep.price, _, err = baselineReference(baseline); err != nil {
		return prep, err
	}
	prep.contents = map[string]BatchContent{}
	var lists [][]string
	if prep.data.KBF != nil {
		lists = append(lists, prep.data.KBF.BatchIDs)
	}
	if prep.data.FC != nil {
		lists = append(lists, prep.data.FC.BatchIDs)
	}
	for i, ids := range lists {
		layer := LayerKBF
		if prep.data.KBF == nil || i == 1 {
			layer = LayerFC
		}
		for _, id := range ids {
			if _, seen := prep.contents[id]; seen {
				continue
			}
			batch, err := model.GetFpProbeBatchByBatchID(id)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return prep, err
			}
			if batch.Layer != layer || batch.Status == model.FpBatchStatusDiscarded {
				continue
			}
			content, err := OpenBatch(batch)
			if err != nil {
				return prep, &storedDataError{err}
			}
			prep.batches, prep.contents[id] = append(prep.batches, batch), content
		}
	}
	return prep, nil
}

// driftStart is one drift run's start transaction.
type driftStart struct {
	tx   *gorm.DB
	run  *model.FpRun
	s    *operation_setting.FingerprintSetting
	now  int64
	prep driftStartPrep
	rand *mrand.Rand

	def       MethodDefinition
	admission Admission
}

// begin runs the gates and writes the plan of the claimed run.
func (d *driftStart) begin() error {
	if !d.s.Enabled {
		return refuse(AuditGateDisabled)
	}
	var err error
	if d.def, err = activeAuditMethod(d.tx); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible)
		}
		return err
	}
	baseline, err := model.LockFpBaseline(d.tx, d.run.BaselineId)
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && d.prep.baseline == nil {
		return refuse(AuditGateNoBaseline)
	}
	if err != nil {
		return err
	}
	switch {
	case driftCheckable(baseline.Status, d.run.TriggerKind):
	case baseline.Status == model.FpBaselineStatusStale:
		return refuse(AuditGateBaselineStale)
	default:
		return refuse(AuditGateNoBaseline)
	}
	if referenceUnpriced(d.s, d.prep.price) {
		return refuse(AuditGateReferenceUnpriced, referenceUnpricedNotice(baseline.ReferenceId, baseline.ModelKey))
	}
	if err := auditCompatible(d.tx, d.def, d.prep.data); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible)
		}
		return err
	}
	if _, err := AuditLogRefs(d.tx, d.def.Version, baseline.Id, nil); err != nil {
		if errors.Is(err, ErrAuditNotLoggable) {
			return refuse(AuditGateLogNotReady)
		}
		return err
	}
	return d.plan(baseline)
}

// plan plans the run, admits it to the reference pool, fixes the seed and
// writes the run.
func (d *driftStart) plan(baseline *model.FpBaseline) error {
	run, data, suite := d.run, d.prep.data, *d.def.Suite.Audit
	rule := suite.Drift
	in := PlanInput{Kind: run.Kind, Start: d.now}
	if rule.L1Recount {
		if in.L1Strings = driftL1Strings(d.def, data); len(in.L1Strings) > 0 {
			in.L1Rounds, suite.L1.StringsPerRound = 1, len(in.L1Strings)
		}
	}
	var batchIDs, roots []string
	kbfSeen, fcSeen := map[string]bool{}, map[string]bool{}
	for _, batch := range d.prep.batches {
		content := d.prep.contents[batch.BatchId]
		used := false
		switch batch.Layer {
		case LayerKBF:
			items, err := content.KBFItems()
			if err != nil {
				return err
			}
			for _, item := range items {
				if !kbfSeen[item.ID] {
					kbfSeen[item.ID], used = true, true
					in.KBFItems = append(in.KBFItems, item.ID)
				}
			}
		case LayerFC:
			questions, err := content.FCQuestions()
			if err != nil {
				return err
			}
			for _, q := range questions {
				if _, measured := data.FC.Counts[q.ID]; measured && !fcSeen[q.ID] {
					fcSeen[q.ID], used = true, true
					in.FCQuestions = append(in.FCQuestions, q.ID)
				}
			}
		}
		if used {
			batchIDs, roots = append(batchIDs, batch.BatchId), append(roots, batch.MerkleRoot)
		}
	}
	if len(in.KBFItems) == 0 && len(in.FCQuestions) == 0 {
		return refuse(AuditGateNoFreshBatches)
	}
	if len(in.KBFItems) > 0 {
		in.KBFRounds = max(rule.KBFPasses, 1)
	}
	if len(in.FCQuestions) > 0 {
		in.FCSamples = driftFCSamples(data, rule, d.s)
	}
	rows, err := BuildAuditPlan(in, suite, d.rand)
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].SlotRole = model.FpSlotRoleReference
	}
	counted := data.L1 != nil && data.L1.Method == l1MethodCount
	paid := slices.DeleteFunc(slices.Clone(rows), func(r model.FpRunRequest) bool { return counted && r.Layer == LayerL1 })
	var est RunEstimate
	est.RefExpected, est.RefWorst, _, _ = EstimateRun(paid, d.prep.profile, data.Profile.Limits, 0, d.prep.price)
	run.BudgetLine = model.FpBudgetLineDrift
	if d.admission, err = AdmitRun(d.tx, run, est); err != nil {
		return err
	}
	if !d.admission.Admitted {
		return errDriftPostponed
	}
	for i := range rows {
		rows[i].RunId = run.Id
	}
	if err := model.InsertFpRunRequests(d.tx, rows); err != nil {
		return err
	}
	planHash, err := AuditPlanHash(rows, d.now)
	if err != nil {
		return err
	}
	seed := FormatAuditSeed(AuditSeed(run.Id, roots, d.now))
	windowEnd := d.now + driftWindowSeconds
	record := AuditRecord{
		Version: AuditRecordVersionV1, Seed: seed, PlanHash: planHash, WindowStart: d.now, WindowEnd: windowEnd,
		Protocol: ReferenceSpec(data).Protocol, Requests: AuditRequestStats{Planned: len(rows)},
		Budget: &AuditBudget{RefReserved: d.admission.RefReserved},
	}
	recordText, err := common.Marshal(record)
	if err != nil {
		return err
	}
	if batchIDs == nil {
		batchIDs = []string{}
	}
	batchText, err := common.Marshal(batchIDs)
	if err != nil {
		return err
	}
	progressText, err := common.Marshal(map[string]any{"planned": len(rows)})
	if err != nil {
		return err
	}
	return model.UpdateFpRunTx(d.tx, run.Id, map[string]any{
		"window_end":     windowEnd,
		"seed":           seed,
		"plan_hash":      planHash,
		"batch_ids":      string(batchText),
		"reference_id":   baseline.ReferenceId,
		"method_version": d.def.Version,
		"progress":       string(progressText),
		"layer_results":  string(recordText),
	})
}

// ---------------------------------------------------------------------------
// Finalize and logging (dr §13.2, §13.3)
// ---------------------------------------------------------------------------

// finalizeDrift finalizes a drift run as finalizeAuditRun does an audit: a
// running run that is complete, stopped or past its window's grace, a run
// root cancelled after it started, or a finished run whose drift entry is
// missing (the maintenance replay). One transaction, retried like every log
// append, holds the run row, then its rows, then the baseline row (dr
// §2.3): it judges the run (judgeDrift), writes its final columns, settles
// it on the reference pool, marks the baseline verified on PASS or stale
// on REJECT, and, when the run sent a request, appends its drift entry
// about the baseline and writes the entry's index back on the run. A run
// whose stored data cannot be read is finalized INCONCLUSIVE with its stop
// reason. After commit a staled baseline gets its baseline_stale notice and
// its model's state is refreshed; a second INCONCLUSIVE check in a row
// sends drift_failed.
func finalizeDrift(ctx context.Context, run *model.FpRun, stop string, requireComplete bool) (bool, error) {
	if !finalizable(run) && (!finished(run) || run.LogIndex >= 0 || run.ProbesSent == 0) {
		return false, nil
	}
	var in *finalizeInput
	unreadable := false
	rc := &auditRunCtx{run: run, source: sourceDrift, firstSent: map[int64]int64{}}
	if finalizable(run) {
		err := rc.load()
		var stored *storedDataError
		switch {
		case errors.As(err, &stored):
			unreadable = true
			common.SysError(common.LogText("fingerprint drift run %d model %s: its stored data cannot be read", run.Id, run.ModelKey))
			rc = &auditRunCtx{run: run, source: sourceDrift, firstSent: rc.firstSent}
			if baseline, err := model.GetFpBaseline(run.BaselineId); err == nil {
				if price, _, err := baselineReference(baseline); err == nil {
					rc.price = price
				}
			}
		case err != nil:
			return false, err
		default:
			in = &finalizeInput{run: run, def: rc.def, suite: rc.suite, baseline: rc.baseline, data: rc.data, seed: rc.seed,
				source: rc.source, batchIDs: rc.batchIDs, fcQuestions: rc.fc}
		}
	}
	now := CurrentDeps().Now().Unix()
	wrote, staled := false, false
	err := retryLogTx(ctx, func(tx *gorm.DB) error {
		wrote, staled = false, false
		locked, err := model.LockFpRun(tx, run.Id)
		if err != nil {
			return err
		}
		if locked.LogIndex >= 0 {
			return nil
		}
		switch {
		case finalizable(locked) && unreadable:
			if err := finalizeDriftUnreadable(tx, rc, locked, stop, now); err != nil {
				return err
			}
			wrote = true
		case finalizable(locked) && in == nil:
			return fmt.Errorf("fingerprint: run %d became finalizable while it was read", run.Id)
		case finalizable(locked):
			if wrote, staled, err = finalizeDriftLocked(tx, *in, rc, locked, stop, requireComplete, now); err != nil {
				return err
			}
		case finished(locked):
			// The replay of a finished run keeps its stored columns.
			if _, err := model.SkipPlannedFpRunRequests(tx, run.Id); err != nil {
				return err
			}
			if _, err := SettleRun(tx, run.Id, now); err != nil {
				return err
			}
		default:
			return fmt.Errorf("fingerprint: run %d is %s and cannot be finalized", run.Id, locked.Status)
		}
		current, err := model.GetFpRunTx(tx, run.Id)
		if err != nil || current.ProbesSent == 0 {
			return err
		}
		a, err := NewDriftEntry(tx, current)
		if err != nil {
			return err
		}
		e, err := AppendLogEntryTx(tx, a)
		if err != nil {
			return err
		}
		return model.UpdateFpRunTx(tx, run.Id, map[string]any{"log_index": e.Index})
	})
	if err != nil {
		return false, err
	}
	if wrote {
		afterDrift(ctx, run.Id, staled, now)
	}
	return wrote, nil
}

// finalizeDriftLocked judges and finalizes a drift run whose row tx holds,
// after its rows and before the budget rows locking the baseline row; it
// reports whether it wrote the columns and whether it moved the baseline to
// stale.
func finalizeDriftLocked(tx *gorm.DB, in finalizeInput, rc *auditRunCtx, locked *model.FpRun, stop string, requireComplete bool, now int64) (bool, bool, error) {
	in, err := finalizeRows(tx, in, rc, locked, stop, requireComplete, now)
	if err != nil {
		return false, false, err
	}
	baseline, err := model.LockFpBaseline(tx, locked.BaselineId)
	if err != nil {
		return false, false, err
	}
	out := judgeDrift(in)
	if err := finalizeWrite(tx, in, out); err != nil {
		return false, false, err
	}
	staled := false
	switch out.decision.Result {
	case judge.ResultPass:
		if baseline.Status == model.FpBaselineStatusActive {
			err = model.UpdateFpBaselineVerifiedTx(tx, baseline.Id, now, locked.Id)
		}
	case judge.ResultReject:
		staled, err = model.MarkFpBaselineStaleTx(tx, baseline.Id, model.FpBaselineStaleReasonDriftReject, now)
	}
	return true, staled, err
}

// finalizeDriftUnreadable finalizes, in tx which holds its row, a drift run
// whose method, baseline or batches cannot be read: INCONCLUSIVE with
// reason cancelled for a run root cancelled, else its stored stop, else
// stop, else internal_error; its lost rows are charged the least estimate
// of a request, it is settled, and its remaining planned rows skipped.
func finalizeDriftUnreadable(tx *gorm.DB, rc *auditRunCtx, locked *model.FpRun, stop string, now int64) error {
	rows, err := model.ListFpRunRequestsTx(tx, locked.Id)
	if err != nil {
		return err
	}
	if _, err := rc.recoverSentTx(tx, rows, now); err != nil {
		return err
	}
	status, reason := model.FpRunStatusFailed, AuditStopInternalError
	finishedAt := now
	switch progress := decodeAuditProgress(locked); {
	case locked.Status == model.FpRunStatusCancelled:
		status, reason = model.FpRunStatusCancelled, AuditStopCancelled
		if locked.FinishedAt > 0 {
			finishedAt = locked.FinishedAt
		}
	case progress.Stopped != "":
		reason = progress.Stopped
	case stop != "":
		reason = stop
	}
	var record AuditRecord
	if locked.LayerResults == "" || common.UnmarshalJsonStr(string(locked.LayerResults), &record) != nil {
		record = AuditRecord{Version: AuditRecordVersionV1, Seed: locked.Seed, PlanHash: locked.PlanHash}
	}
	record.Stop = reason
	record.Decision = judge.Decision{Result: judge.ResultInconclusive, PAudit: 1, HardEvidence: []string{}, Reason: reason}
	text, err := common.Marshal(record)
	if err != nil {
		return err
	}
	fields := map[string]any{"status": status, "result": judge.ResultInconclusive, "p_audit": 1.0, "valid_layers": 0,
		"decision_reason": reason, "layer_results": string(text), "finished_at": finishedAt, "bh_state": model.FpBHStateNone, "error": reason}
	if err := model.UpdateFpRunTx(tx, locked.Id, fields); err != nil {
		return err
	}
	if _, err := model.SkipPlannedFpRunRequests(tx, locked.Id); err != nil {
		return err
	}
	_, err = SettleRun(tx, locked.Id, now)
	return err
}

// judgeDrift judges a drift run from its inputs (dr §13.2); it reads no
// database. KBF is the binomial test of the registered p0 against the
// reference values, FC the permutation test of the new answers against the
// baseline's counts over the planned questions, and any valid L1 recount
// that differs from the baseline's vector is hard evidence l1_changed. A
// stopped run is INCONCLUSIVE with its stop reason.
func judgeDrift(in finalizeInput) auditOutcome {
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
	r.Requests = requestStats(in.requests, 0)
	drift := &AuditDrift{}
	var layers []judge.LayerP
	var hard []string
	if rows := layerRows(planned, LayerL1); len(rows) > 0 && in.data.L1 != nil {
		l1 := &AuditDriftL1{Planned: len(rows), Recount: map[string]int{}, Changed: []string{}}
		for _, row := range rows {
			res, ok := resultByID[row.ResultId]
			if !ok || !res.Valid {
				continue
			}
			l1.Valid++
			l1.Recount[row.ProbeId] = res.InputTokens
			if want, ok := in.data.L1.Vector[row.ProbeId]; ok && want != res.InputTokens && !slices.Contains(l1.Changed, row.ProbeId) {
				l1.Changed = append(l1.Changed, row.ProbeId)
			}
		}
		slices.Sort(l1.Changed)
		if len(l1.Changed) > 0 {
			hard = append(hard, driftHardL1Changed)
		}
		drift.L1 = l1
	}
	if rows := layerRows(planned, LayerKBF); len(rows) > 0 && in.data.KBF != nil {
		out.kbfObs = kbfObservations(rows, resultByID)
		kbf := &AuditKBF{Result: judge.JudgeKBF(in.data.KBF.P0, out.kbfObs, th)}
		r.KBF = kbf
		layers = append(layers, kbf.Result.Layer())
		remeasured := judge.KBFP0(kbf.Result.K, kbf.Result.N, th)
		if math.IsNaN(remeasured) || math.IsInf(remeasured, 0) {
			remeasured = 1
		}
		drift.KBF = &DriftKBF{P0Registered: in.data.KBF.P0, K: kbf.Result.K, N: kbf.Result.N, P0Remeasured: remeasured}
	}
	if rows := layerRows(planned, LayerFC); len(rows) > 0 && in.data.FC != nil {
		questions := map[string]probe.FCQuestion{}
		for _, row := range rows {
			if q, ok := in.fcQuestions[row.ProbeId]; ok {
				questions[row.ProbeId] = q
			}
		}
		fc := &AuditFC{}
		out.fcObs, fc.Answered = fcObservations(rows, resultByID, questions)
		fc.Result = judge.JudgeFC(fcReference(in.data.FC, questions), out.fcObs, questions, th, in.seed)
		r.FC = fc
		layers = append(layers, fc.Result.Layer())
	}
	if in.stop != "" {
		out.decision = judge.Decision{Result: judge.ResultInconclusive, PAudit: 1, HardEvidence: []string{}, Reason: in.stop}
		r.Stop = in.stop
	} else {
		out.decision = judge.Decide(layers, hard, th)
	}
	r.Decision = out.decision
	r.Drift = drift
	return out
}

// NewDriftEntry is the drift entry of a finished drift run (dr §13.3, DT
// §3.9), subject baseline:<id>: the baseline and method entries it cites,
// the KBF and FC layers with the L1 recount as a hard layer, p_drift when a
// layer was valid, the decision (fresh, stale or inconclusive) and the KBF
// self-agreement. Every read uses tx.
func NewDriftEntry(tx *gorm.DB, run *model.FpRun) (LogAppend, error) {
	if run.Kind != model.FpRunKindDrift {
		return LogAppend{}, fmt.Errorf("fingerprint: a %s run is not logged as a drift entry", run.Kind)
	}
	var decision string
	switch run.Result {
	case judge.ResultPass:
		decision = DriftDecisionFresh
	case judge.ResultReject:
		decision = DriftDecisionStale
	case judge.ResultInconclusive:
		decision = DriftDecisionInconclusive
	default:
		return LogAppend{}, fmt.Errorf("fingerprint: drift run %d has no result (%q)", run.Id, run.Result)
	}
	refs, err := resolveAuditRefs(tx, run.MethodVersion, run.BaselineId, nil, run.StartedAt, false)
	if err != nil {
		return LogAppend{}, err
	}
	var record AuditRecord
	if run.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(run.LayerResults), &record); err != nil {
			return LogAppend{}, fmt.Errorf("fingerprint: decode the record of run %d: %w", run.Id, err)
		}
	}
	layers, err := auditLayers(AuditRecord{KBF: record.KBF, FC: record.FC})
	if err != nil {
		return LogAppend{}, err
	}
	body := DriftBody{Model: run.ModelKey, SourceType: refs.BaselineSource, BaselineLogIndex: refs.BaselineLogIndex,
		MethodVersion: run.MethodVersion, MethodLogIndex: refs.MethodLogIndex, RunID: run.Id, CheckedAt: run.FinishedAt,
		Layers: layers, Decision: decision, TriggerKind: run.TriggerKind}
	if record.Drift != nil {
		if l1 := record.Drift.L1; l1 != nil {
			detail, err := common.Marshal(l1)
			if err != nil {
				return LogAppend{}, err
			}
			body.Layers = append(body.Layers, AuditLayer{Layer: LayerL1, Role: AuditModeHard, Valid: l1.Valid > 0, N: l1.Valid, Detail: detail})
		}
		body.KBF = record.Drift.KBF
	}
	if body.Layers == nil {
		body.Layers = []AuditLayer{}
	}
	if run.ValidLayers > 0 {
		p := run.PAudit
		body.PDrift = &p
	}
	return LogAppend{Type: LogEntryDrift, Body: body, ModelKey: run.ModelKey, Subject: baselineSubject(run.BaselineId)}, nil
}

// afterDrift does what a finalized drift check calls for after its
// transaction committed, for the baseline's model and every audit target
// sharing the baseline (targetsSharingBaseline): the holds of their
// confirms on the review re-check of the baseline end
// (resolveRecheckHolds); for a baseline it moved to stale, the
// baseline_stale notice and the refresh of the state of every enabled
// sharing target (no registration run is created: re-registration needs
// the admin's cost approval); for the second INCONCLUSIVE check in a row,
// the drift_failed notice. Failures are logged: the run is stored.
func afterDrift(ctx context.Context, runID int64, staled bool, now int64) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		common.SysError(common.LogText("fingerprint drift run %d could not be read after its finalize: %v", runID, err))
		return
	}
	targets, err := targetsSharingBaseline(model.DB, run.ModelKey, false)
	if err != nil {
		common.SysError(common.LogText("fingerprint audit targets of model %s could not be read after drift run %d: %v", run.ModelKey, run.Id, err))
	}
	// The baseline's own key covers a confirm created without a target.
	keys := []string{run.ModelKey}
	for _, t := range targets {
		if !slices.Contains(keys, t.ModelKey) {
			keys = append(keys, t.ModelKey)
		}
	}
	for _, key := range keys {
		if err := resolveRecheckHolds(ctx, key, run.BaselineId, now); err != nil {
			common.SysError(common.LogText("fingerprint confirms of model %s held for the review re-check of baseline %d could not be released: %v",
				key, run.BaselineId, err))
		}
	}
	subject := baselineSubject(run.BaselineId)
	switch {
	case run.Result == judge.ResultReject && staled:
		baseline, err := model.GetFpBaseline(run.BaselineId)
		if err != nil {
			common.SysError(common.LogText("fingerprint baseline %d could not be read after drift run %d: %v", run.BaselineId, run.Id, err))
			return
		}
		params := map[string]any{"Id": baseline.Id, "Model": baseline.ModelKey, "Source": baseline.SourceType,
			"Reason": model.FpBaselineStaleReasonDriftReject}
		if _, err := NotifyRoot(NoticeBaselineStale, subject, params); err != nil {
			common.SysError(common.LogText("fingerprint baseline_stale notice of baseline %d could not be sent: %v", baseline.Id, err))
		}
		for _, t := range targets {
			if !t.Enabled {
				continue
			}
			if err := RefreshModelState(ctx, t.ModelKey, now); err != nil {
				common.SysError(common.LogText("fingerprint model state of %s could not be refreshed after drift run %d: %v", t.ModelKey, run.Id, err))
			}
		}
	case run.Result == judge.ResultInconclusive:
		runs, err := model.ListFpRunsOfBaselineTx(model.DB, model.FpRunKindDrift, run.BaselineId, driftFailedRunsLookback)
		if err != nil {
			common.SysError(common.LogText("fingerprint drift runs of baseline %d could not be read: %v", run.BaselineId, err))
			return
		}
		runs = slices.DeleteFunc(runs, func(r model.FpRun) bool { return r.Result == "" })
		if len(runs) < 2 || runs[0].Id != run.Id || runs[1].Result != judge.ResultInconclusive {
			return
		}
		params := map[string]any{"Id": run.BaselineId, "Model": run.ModelKey, "Run": run.Id, "Class": run.DecisionReason}
		if _, err := NotifyRoot(NoticeDriftFailed, subject, params); err != nil {
			common.SysError(common.LogText("fingerprint drift_failed notice of baseline %d could not be sent: %v", run.BaselineId, err))
		}
	}
}
