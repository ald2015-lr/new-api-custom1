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

// Post-audit pipeline (dr §9): after an e2e or confirm run of a production
// instance is finalized, step A feeds it to the e-value monitor and the
// provisional daily BH pass, step B derives the model's public state
// (RefreshModelState) and step C starts what the run calls for: a confirm
// audit (the confirm queue of dr §10), a channel diagnosis, root notices.

// Events and actions of an incident entry (DT §3.8).
const (
	IncidentEventOpened    = "opened"
	IncidentEventAction    = "action"
	IncidentEventRecovered = "recovered"
	IncidentEventResolved  = "resolved"

	// IncidentActionChannelDiagnosis is recorded by the channel diagnosis
	// only; the others are admin actions.
	IncidentActionChannelDiagnosis  = "channel_diagnosis"
	IncidentActionChannelDisabled   = "channel_disabled"
	IncidentActionChannelRemoved    = "channel_removed"
	IncidentActionRouteChanged      = "route_changed"
	IncidentActionUpstreamContacted = "upstream_contacted"
	IncidentActionOther             = "other"
)

const (
	// stateReasonPurityFlags is the reason of a state_change entry when only
	// the public purity flag set changed (DT §3.7).
	stateReasonPurityFlags = "purity_flags"
	// purityFlagSourcePassive is RunPurityFlag.Source of a passive flag.
	purityFlagSourcePassive = "passive"
	// stateWilsonConf is the confidence of the pass-rate interval.
	stateWilsonConf = 0.95
	// confirmTriggerRefPrefix prefixes the run id in a trigger reference.
	confirmTriggerRefPrefix = "fp_runs:"
	// stateRefreshAttempts bounds the transactions of one refresh that
	// find the pooled estimate of the confirmed runs missing or outdated.
	stateRefreshAttempts = 3
)

// adminIncidentActions are the actions AddIncidentAction accepts.
var adminIncidentActions = []string{IncidentActionChannelDisabled, IncidentActionChannelRemoved, IncidentActionRouteChanged,
	IncidentActionUpstreamContacted, IncidentActionOther}

// confirmTriggers are the triggers of a confirm audit (dr §10).
var confirmTriggers = []string{model.FpTriggerReject, model.FpTriggerConfirmRetry, model.FpTriggerEAlarm, model.FpTriggerPassive,
	model.FpTriggerL1Flag, model.FpTriggerL0Flag, model.FpTriggerManual}

// Console messages of the confirm queue and the incident actions.
var (
	ErrConfirmOnLabInstance = common.NewMessage("Confirm audits do not run on a lab instance")
	errIncidentNotFound     = "Incident {{id}} was not found"
	errIncidentResolved     = "Incident {{id}} is already resolved"
	errIncidentAction       = "Incident action {{kind}} is not supported"
)

// Seams of the channel diagnosis (dr §12), which tests replace.
var (
	// enqueueChannelDiagnosis queues the diagnosis of the model's channels
	// after a finding (trigger reject, pending or inconsistent) of the run
	// triggerRunID, whose batches it reuses. It is called after commit.
	enqueueChannelDiagnosis func(modelKey, trigger string, triggerRunID int64) error
	// dailyChannelDiagnosis queues the daily diagnoses of the UTC day of
	// now, once per day, and returns how many it queued.
	dailyChannelDiagnosis func(ctx context.Context, now int64) (int, error)
)

func init() {
	afterAudit = runAfterAudit
	enqueueChannelDiagnosis = queueChannelDiagnosis
	dailyChannelDiagnosis = DailyChannelDiagnosis
}

// ConfirmJoin is a trigger that joined a confirm run already queued: it is
// kept in the run's progress (progress.joined).
type ConfirmJoin struct {
	Trigger string `json:"trigger"`
	Ref     string `json:"ref,omitempty"`
	At      int64  `json:"at"`
}

// runAfterAudit is the post-audit pipeline of a finished run (dr §9). It
// does nothing for a run that does not count for public state (another
// kind, not succeeded, a lab run or no result), so the maintenance replay
// may call it for any run. The confirms of step C are queued in step A's
// transaction, so they commit with the run's monitored_at: a state refresh
// that fails, or a crash before it, loses none, and the maintenance replay
// of an unmonitored run queues them once. The rest of step C (the REJECT's
// channel diagnosis and the root notices) follows the refresh, whether it
// failed or not, and only after this call ran step A, so a repeated call
// starts nothing twice.
func runAfterAudit(ctx context.Context, runID int64) error {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return err
	}
	if !pipelineRun(run) {
		return nil
	}
	now := CurrentDeps().Now().Unix()
	mon, err := monitorRun(ctx, run, now)
	if err != nil {
		return fmt.Errorf("monitor: %w", err)
	}
	var errs []error
	if err := RefreshModelState(ctx, run.ModelKey, now); err != nil {
		errs = append(errs, fmt.Errorf("model state: %w", err))
	}
	return errors.Join(append(errs, mon.afterCommit())...)
}

// pipelineRun reports whether a run enters the post-audit pipeline.
func pipelineRun(run *model.FpRun) bool {
	return (run.Kind == model.FpRunKindE2E || run.Kind == model.FpRunKindConfirm) && run.Status == model.FpRunStatusSucceeded &&
		run.NetworkPolicy != model.FpNetworkPolicyLab && run.Result != ""
}

// methodDefinitionTx is the definition of the method version named version
// read with tx, or of the active version when version is "" or unknown;
// false when there is none.
func methodDefinitionTx(tx *gorm.DB, version string) (MethodDefinition, bool, error) {
	var v *model.FpMethodVersion
	var err error
	if version != "" {
		if v, err = model.GetFpMethodVersionTx(tx, version); err != nil {
			return MethodDefinition{}, false, err
		}
	}
	if v == nil {
		if v, err = model.GetActiveFpMethodVersionTx(tx); err != nil || v == nil {
			return MethodDefinition{}, false, err
		}
	}
	def, err := LoadMethodDefinition(v)
	if err != nil {
		return MethodDefinition{}, false, &storedDataError{err}
	}
	return def, true, nil
}

// ---------------------------------------------------------------------------
// Step A: monitor and provisional BH (dr §9.1-§9.3)
// ---------------------------------------------------------------------------

// monitorOutcome is what step A did and leaves for after the state
// refresh.
type monitorOutcome struct {
	// monitored: this call ran step A; run is the run as it read it.
	monitored bool
	run       *model.FpRun
	// diagnose: the run is an e2e REJECT, whose channels are diagnosed.
	diagnose bool
	// unresolved: a confirm_retry found the open review's confirms used up,
	// after attempts of them.
	unresolved bool
	attempts   int
	// l1Flags and l0Flags are the run's flag-only L1 and L0 outcomes (e2e
	// runs only); flagsErr is set when its purity flags are unreadable.
	l1Flags, l0Flags []string
	flagsErr         error
	// recheck is the baseline whose drift check a confirm it queued or
	// joined was held for (review re-check guard), queued after commit; 0
	// for none.
	recheck int64
}

// monitorRun runs step A once per run, under the model's status row lock:
// the e-value monitor (e-CUSUM) and the run's provisional BH state for a
// run with a valid layer, "none" otherwise, and the confirms the run calls
// for (queueTriggers). A confirm run that an alarm scheduled resets the
// monitor when it ends PASS or REJECT (dr §9.2); an alarm confirm that
// ended otherwise, or will never be monitored, no longer holds back the
// next alarm.
func monitorRun(ctx context.Context, run *model.FpRun, now int64) (monitorOutcome, error) {
	var out monitorOutcome
	err := model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		out = monitorOutcome{}
		st, err := model.LockFpModelStatus(tx, run.ModelKey, model.FpPathE2E)
		if err != nil {
			return err
		}
		current, err := model.GetFpRunTx(tx, run.Id)
		if err != nil {
			return err
		}
		if current.MonitoredAt != 0 {
			return nil
		}
		def, ok, err := methodDefinitionTx(tx, current.MethodVersion)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("fingerprint: run %d has no method version to monitor it with", current.Id)
		}
		th := def.Thresholds
		eValue, bh, alarm := current.EValue, model.FpBHStateNone, false
		if current.ValidLayers > 0 {
			st.EValue, alarm = judge.UpdateEValue(st.EValue, current.PAudit, th)
			eValue, bh = st.EValue, ""
			if current.BhState != model.FpBHStateHard {
				if bh, err = provisionalBH(tx, current, th); err != nil {
					return err
				}
			}
		}
		alarmPending := st.EAlarmRunId != 0
		switch {
		case st.EAlarmRunId == current.Id:
			if current.Result == judge.ResultPass || current.Result == judge.ResultReject {
				st.EValue = 0
			}
			st.EAlarmRunId = 0
		case alarmPending:
			// The alarm's confirm holds back the next alarm while it is
			// queued or running, and once finished until its own step A
			// (which resets the monitor) has run.
			alarmRun, err := model.GetFpRunTx(tx, st.EAlarmRunId)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if alarmRun == nil || alarmRun.Status != model.FpRunStatusPending && alarmRun.Status != model.FpRunStatusRunning &&
				(!pipelineRun(alarmRun) || alarmRun.MonitoredAt != 0) {
				st.EAlarmRunId, alarmPending = 0, false
			}
		}
		marked, err := model.MarkFpRunMonitoredTx(tx, current.Id, now, eValue, bh)
		if err != nil || !marked {
			return err
		}
		out = monitorOutcome{monitored: true, run: current}
		if err := out.queueTriggers(tx, st, current, def, alarm && !alarmPending, now); err != nil {
			return err
		}
		return model.SaveFpModelStatusTx(tx, st)
	})
	return out, err
}

// provisionalBH is the provisional BH state of run (dr §9.3): the daily
// pass over the p-values of the BH runs of its family (bhFamily) that
// finished in its UTC day so far, this run included, decides this run only.
func provisionalBH(tx *gorm.DB, run *model.FpRun, th judge.Thresholds) (string, error) {
	day := BudgetDayStart(run.FinishedAt)
	runs, err := model.ListFpBHRunsTx(tx, day, day+budgetDaySeconds)
	if err != nil {
		return "", err
	}
	relayKeys, err := relayModelKeysTx(tx)
	if err != nil {
		return "", err
	}
	runs = bhFamily(runs, relayKeys, relayKeys[run.ModelKey])
	ps := make([]float64, 0, len(runs)+1)
	self := -1
	for i, r := range runs {
		ps = append(ps, r.PAudit)
		if r.Id == run.Id {
			self = i
		}
	}
	if self < 0 {
		ps, self = append(ps, run.PAudit), len(ps)
	}
	if judge.DailyBH(ps, th)[self] {
		return model.FpBHStateProvisionalDiscovery, nil
	}
	return model.FpBHStateProvisionalDismissed, nil
}

// relayModelKeysTx are the model keys of the audit targets marked relay,
// enabled or not, read with tx.
func relayModelKeysTx(tx *gorm.DB) (map[string]bool, error) {
	targets, err := model.ListFpAuditTargetsTx(tx, false)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for _, t := range targets {
		if t.Relay {
			keys[t.ModelKey] = true
		}
	}
	return keys, nil
}

// bhFamily keeps the runs of one daily BH family: those of relay targets
// (relay true) or those of every other model (relay false). Relay names
// are expected to reject with tiny p-values; pooled with the verified
// names they would turn the marginal rejects of those into discoveries.
func bhFamily(runs []model.FpRun, relayKeys map[string]bool, relay bool) []model.FpRun {
	family := make([]model.FpRun, 0, len(runs))
	for _, r := range runs {
		if relayKeys[r.ModelKey] == relay {
			family = append(family, r)
		}
	}
	return family
}

// bhDismissed reports whether a BH state dismisses a p-value REJECT.
func bhDismissed(state string) bool {
	return state == model.FpBHStateProvisionalDismissed || state == model.FpBHStateDismissed
}

// ---------------------------------------------------------------------------
// The model's runs as the state machine sees them
// ---------------------------------------------------------------------------

// stateRuns is what the state of a model is derived from.
type stateRuns struct {
	baseline *model.FpBaseline
	data     BaselineData
	// def is the method of the newest run, the active one without runs.
	def    MethodDefinition
	target *model.FpAuditTarget
	// baselineKey is the model key whose baseline audits the model
	// (baselineKeyOf its target).
	baselineKey string
	// window is the look-back window of the state in seconds: W days
	// (stateWindowDays; 7 for a model audited daily).
	window int64
	runs   []model.FpRun
	inc    *model.FpIncident
	in     judge.StateInput
}

// loadStateRuns reads with tx what the state of st's model is derived from
// at now (dr §9.5): the audit baseline, the model's audit target, the
// decided runs of the state's window (7 days, longer for a model audited
// every N days under the newest run's method) and of the open review, and
// the latest incident, locked when lockIncident is set. ok is false when
// no method version exists.
func loadStateRuns(tx *gorm.DB, st *model.FpModelStatus, now int64, lockIncident bool) (stateRuns, bool, error) {
	var rs stateRuns
	var err error
	if rs.target, err = model.GetFpAuditTargetByModelTx(tx, st.ModelKey); err != nil {
		return rs, false, err
	}
	rs.baselineKey = baselineKeyOf(rs.target, st.ModelKey)
	if rs.baseline, rs.data, err = selectAuditBaseline(tx, rs.baselineKey); err != nil {
		return rs, false, err
	}
	since := func(days int) int64 {
		since := now - int64(days)*budgetDaySeconds
		if st.ReviewSince > 0 {
			since = min(since, st.ReviewSince)
		}
		return since
	}
	if rs.runs, err = model.ListFpRunsForStateTx(tx, st.ModelKey, model.FpPathE2E, since(judge.ConsistentWindowDays)); err != nil {
		return rs, false, err
	}
	version := ""
	if len(rs.runs) > 0 {
		version = rs.runs[len(rs.runs)-1].MethodVersion
	}
	var ok bool
	if rs.def, ok, err = methodDefinitionTx(tx, version); err != nil || !ok {
		return rs, false, err
	}
	// The newest run, and so the method, are the same over a longer window.
	days := stateWindowDays(rs.def, operation_setting.GetFingerprintSetting(), rs.target)
	if days > judge.ConsistentWindowDays {
		if rs.runs, err = model.ListFpRunsForStateTx(tx, st.ModelKey, model.FpPathE2E, since(days)); err != nil {
			return rs, false, err
		}
	}
	rs.window = int64(days) * budgetDaySeconds
	if rs.inc, err = model.GetLatestFpIncidentTx(tx, st.ModelKey, false); err != nil {
		return rs, false, err
	}
	if rs.inc != nil && lockIncident {
		// Found with a plain read and locked by id: a locking read of a
		// missing row would take a MySQL gap lock.
		if rs.inc, err = model.LockFpIncident(tx, rs.inc.Id); err != nil {
			return rs, false, err
		}
	}
	rs.in = judge.StateInput{Now: now, Runs: make([]judge.RunSummary, 0, len(rs.runs)), Current: st.State,
		BaselineFresh: rs.baseline != nil && baselineFresh(rs.baseline, now, rs.def.Thresholds), WindowDays: days}
	if rs.inc != nil {
		rs.in.IncidentOpen, rs.in.IncidentResolvedAt = rs.inc.ResolvedAt == 0, rs.inc.ResolvedAt
	}
	for _, r := range rs.runs {
		batches, err := runBatchIDs(&r)
		if err != nil {
			return rs, false, err
		}
		rs.in.Runs = append(rs.in.Runs, judge.RunSummary{At: r.FinishedAt, Result: r.Result, BatchIDs: batches,
			Confirm: r.Kind == model.FpRunKindConfirm, BHDismissed: bhDismissed(r.BhState), BaselineID: r.BaselineId, StartedAt: r.StartedAt})
	}
	if audit := rs.def.Suite.Audit; audit != nil && audit.Triggers.ReviewRecheck != nil {
		// The review re-check guard: a review judged against a baseline that
		// went stale ends unconfirmed (judge.StateInput.StaleBaselines),
		// read in one query over the runs' distinct baselines.
		var ids []int64
		for _, r := range rs.runs {
			if r.BaselineId != 0 && !slices.Contains(ids, r.BaselineId) {
				ids = append(ids, r.BaselineId)
			}
		}
		if rs.in.StaleBaselines, err = model.ListFpBaselineStaleAtTx(tx, ids); err != nil {
			return rs, false, err
		}
	}
	return rs, true, nil
}

// runBatchIDs decodes a run's batch_ids.
func runBatchIDs(run *model.FpRun) ([]string, error) {
	ids := []string{}
	if run.BatchIds != "" {
		if err := common.UnmarshalJsonStr(string(run.BatchIds), &ids); err != nil {
			return nil, &storedDataError{fmt.Errorf("batch ids of run %d: %w", run.Id, err)}
		}
	}
	return ids, nil
}

// reviewFirstRun is the id of the oldest REJECT of the open review, or 0.
func (rs *stateRuns) reviewFirstRun(rv judge.ReviewInfo) int64 {
	if !rv.Open || len(rv.Runs) == 0 {
		return 0
	}
	return rs.runs[rv.Runs[0]].Id
}

// ---------------------------------------------------------------------------
// Step B: the model state (dr §9.5)
// ---------------------------------------------------------------------------

// refreshOutcome is what a refresh leaves for after commit.
type refreshOutcome struct {
	// incidentOpened is the incident it opened, confirmingRun the run whose
	// confirmation opened it.
	incidentOpened int64
	confirmingRun  int64
	// pendingRun is the newest REJECT of a review that just became
	// pending_review.
	pendingRun int64
}

// statePoolNeeded: the refresh needs the pooled estimate of runIDs, which
// is computed outside the transaction (it reads the runs' answers and
// batches).
type statePoolNeeded struct{ runIDs []int64 }

func (e *statePoolNeeded) Error() string {
	return "fingerprint: the pooled estimate of the confirmed runs is needed"
}

// statePool is the pooled mix estimate and attribution of the runs of a
// confirmed review (dr §8.4, §9.5).
type statePool struct {
	runIDs      []int64
	mix         string
	attribution string
}

// RefreshModelState derives the public state of a model on the e2e path at
// now and stores it (dr §9.5), in one transaction under the model's status
// row lock, retried on a lost log append: the state and reason, the open
// review, the pass counts, the purity flags, the pooled mix and attribution
// and the incident of a confirmed REJECT, the recovery of the incident when
// the state leaves inconsistent, and a state_change entry when the state,
// its reason or the public flag set changed, and after genesis once for a
// state kept unlogged before it. Root notices and channel diagnoses follow
// after commit. Before genesis nothing is appended.
func RefreshModelState(ctx context.Context, modelKey string, now int64) error {
	var pool *statePool
	for attempt := 1; ; attempt++ {
		var out refreshOutcome
		err := retryLogTx(ctx, func(tx *gorm.DB) error {
			out = refreshOutcome{}
			return refreshStateTx(tx, modelKey, now, pool, &out)
		})
		var need *statePoolNeeded
		if errors.As(err, &need) && attempt < stateRefreshAttempts {
			if pool, err = loadStatePool(need.runIDs); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		out.afterCommit(modelKey)
		return nil
	}
}

// refreshStateTx is the transaction of RefreshModelState.
func refreshStateTx(tx *gorm.DB, modelKey string, now int64, pool *statePool, out *refreshOutcome) error {
	st, err := model.LockFpModelStatus(tx, modelKey, model.FpPathE2E)
	if err != nil {
		return err
	}
	rs, ok, err := loadStateRuns(tx, st, now, true)
	if err != nil || !ok {
		return err
	}
	th := rs.def.Thresholds
	state, reason := judge.NextModelState(rs.in, th)
	rv := judge.Review(rs.in, th)

	flags, err := modelPurityFlags(tx, rs.runs, modelKey, now, rs.window)
	if err != nil {
		return err
	}
	names := purityFlagNames(flags)
	var stored []RunPurityFlag
	if st.PurityFlags != "" {
		if err := common.UnmarshalJsonStr(st.PurityFlags, &stored); err != nil {
			return &storedDataError{fmt.Errorf("purity flags of model %s: %w", modelKey, err)}
		}
	}
	logState, err := model.GetFpLogState(tx)
	if err != nil {
		return err
	}
	logged := logState != nil

	inc := rs.inc
	if state == judge.StateInconsistent && reason == model.FpModelStatusReasonConfirmedReject {
		pooled := make([]int64, 0, len(rv.Confirmed))
		for _, i := range rv.Confirmed {
			pooled = append(pooled, rs.runs[i].Id)
		}
		if pool == nil || !slices.Equal(pool.runIDs, pooled) {
			return &statePoolNeeded{runIDs: pooled}
		}
		st.MixEstimate, st.Attribution = pool.mix, pool.attribution
		if inc, err = confirmIncident(tx, rs, rv, inc, modelKey, now, logged, out); err != nil {
			return err
		}
	}
	if st.State == judge.StateInconsistent && state != judge.StateInconsistent && inc != nil && inc.RecoveredAt == 0 {
		if err := recoverIncident(tx, inc, modelKey, now, logged); err != nil {
			return err
		}
	}

	changed := state != st.State || reason != st.Reason
	// No state_change was logged for the model yet: after genesis the first
	// one states the state and flags even when they were stored unlogged
	// before it, coming from no logged state.
	first := logged && st.StateLogIndex < 0
	if changed || first || !slices.Equal(names, purityFlagNames(stored)) {
		if logged {
			from := st.State
			if first {
				from = ""
			}
			body := StateChangeBody{Model: modelKey, Path: model.FpPathE2E, From: from, To: state, Reason: reason,
				PurityFlags: names, At: now, AuditLogIndexes: stateAuditLogIndexes(rs, rv)}
			if rs.in.WindowDays != judge.ConsistentWindowDays {
				body.WindowDays = rs.in.WindowDays
			}
			if !changed && !first {
				body.Reason = stateReasonPurityFlags
			}
			if body.BaselineLogIndex, err = baselineLogIndex(tx, rs.baseline); err != nil {
				return err
			}
			if state == judge.StateInconsistent && inc != nil {
				body.IncidentID = inc.Id
			}
			e, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryStateChange, Body: body, ModelKey: modelKey,
				Subject: "state:" + model.FpPathE2E})
			if err != nil {
				return err
			}
			st.StateLogIndex = e.Index
		}
		if changed {
			st.Since = now
		}
	}
	if state == judge.StatePendingReview && st.State != judge.StatePendingReview && len(rv.Runs) > 0 {
		out.pendingRun = rs.runs[rv.Runs[len(rv.Runs)-1]].Id
	}

	if !rv.Open {
		st.ConfirmAttempts = 0
	}
	st.ReviewSince = rv.Since
	// Runs7d and Pass7d keep their names; they count the state's window.
	runs7d, pass7d := 0, 0
	for _, r := range rs.runs {
		if r.FinishedAt > now-rs.window {
			runs7d++
			if r.Result == judge.ResultPass {
				pass7d++
			}
		}
		st.LastRunAt = max(st.LastRunAt, r.FinishedAt)
	}
	st.Runs7d, st.Pass7d = runs7d, pass7d
	st.WilsonLo, st.WilsonHi = stats.Wilson(pass7d, runs7d, stateWilsonConf)
	flagText, err := common.Marshal(flags)
	if err != nil {
		return err
	}
	if st.Notes, err = stateNotes(tx, st, rs, th, now); err != nil {
		return err
	}
	st.State, st.Reason, st.PurityFlags, st.MethodVersion = state, reason, string(flagText), rs.def.Version
	st.BaselineId, st.BaselineSource, st.BaselineAgeDays = 0, "", 0
	if b := rs.baseline; b != nil {
		st.BaselineId, st.BaselineSource = b.Id, b.SourceType
		st.BaselineAgeDays = float64(max(now-max(b.VerifiedAt, b.CapturedAt), 0)) / float64(budgetDaySeconds)
	}
	return model.SaveFpModelStatusTx(tx, st)
}

// confirmIncident opens the incident of a confirmed REJECT (dr §9.5): with
// the confirmed review's REJECTs and the confirmation as its trigger runs,
// an "opened" action and, after genesis, an "opened" incident entry citing
// their audit entries. While the model's latest incident is still open and
// not recovered, the runs are added to it instead.
func confirmIncident(tx *gorm.DB, rs stateRuns, rv judge.ReviewInfo, inc *model.FpIncident, modelKey string, now int64, logged bool,
	out *refreshOutcome) (*model.FpIncident, error) {
	ids := make([]int64, 0, len(rv.Confirmed))
	trigger := []int64{}
	for _, i := range rv.Confirmed {
		ids = append(ids, rs.runs[i].Id)
		if index := rs.runs[i].LogIndex; index >= 0 {
			trigger = append(trigger, index)
		}
	}
	if inc != nil && inc.ResolvedAt == 0 && inc.RecoveredAt == 0 {
		var known []int64
		if inc.TriggerRunIds != "" {
			if err := common.UnmarshalJsonStr(inc.TriggerRunIds, &known); err != nil {
				return nil, &storedDataError{fmt.Errorf("trigger runs of incident %d: %w", inc.Id, err)}
			}
		}
		for _, id := range ids {
			if !slices.Contains(known, id) {
				known = append(known, id)
			}
		}
		text, err := common.Marshal(known)
		if err != nil {
			return nil, err
		}
		inc.TriggerRunIds = string(text)
		return inc, model.UpdateFpIncidentTx(tx, inc.Id, map[string]any{"trigger_run_ids": inc.TriggerRunIds})
	}
	runsText, err := common.Marshal(ids)
	if err != nil {
		return nil, err
	}
	actions, err := common.Marshal([]map[string]any{{"at": now, "kind": IncidentEventOpened, "runs": ids}})
	if err != nil {
		return nil, err
	}
	inc = &model.FpIncident{ModelKey: modelKey, OpenedAt: now, TriggerRunIds: string(runsText), Actions: model.LongText(actions),
		LogIndexes: "[]"}
	if err := model.CreateFpIncidentTx(tx, inc); err != nil {
		return nil, err
	}
	out.incidentOpened, out.confirmingRun = inc.Id, ids[len(ids)-1]
	if !logged {
		return inc, nil
	}
	return inc, appendIncidentEntry(tx, inc, IncidentBody{IncidentID: inc.Id, Model: modelKey, Event: IncidentEventOpened, At: now,
		TriggerLogIndexes: trigger})
}

// recoverIncident marks the incident recovered when the state leaves
// inconsistent, with a "recovered" action and incident entry (spec §1.2(6)).
func recoverIncident(tx *gorm.DB, inc *model.FpIncident, modelKey string, now int64, logged bool) error {
	if _, err := model.MarkFpIncidentRecoveredTx(tx, inc.Id, now); err != nil {
		return err
	}
	inc.RecoveredAt = now
	if err := model.AppendFpIncidentActionTx(tx, inc.Id, map[string]any{"at": now, "kind": IncidentEventRecovered}); err != nil {
		return err
	}
	if !logged {
		return nil
	}
	return appendIncidentEntry(tx, inc, IncidentBody{IncidentID: inc.Id, Model: modelKey, Event: IncidentEventRecovered, At: now})
}

// appendIncidentEntry appends an incident entry and adds its index to the
// incident's log_indexes, in tx, which holds the incident row.
func appendIncidentEntry(tx *gorm.DB, inc *model.FpIncident, body IncidentBody) error {
	e, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryIncident, Body: body, ModelKey: inc.ModelKey,
		Subject: "incident:" + strconv.FormatInt(inc.Id, 10)})
	if err != nil {
		return err
	}
	indexes := []int64{}
	if strings.TrimSpace(inc.LogIndexes) != "" {
		if err := common.UnmarshalJsonStr(inc.LogIndexes, &indexes); err != nil {
			return &storedDataError{fmt.Errorf("log indexes of incident %d: %w", inc.Id, err)}
		}
	}
	text, err := common.Marshal(append(indexes, e.Index))
	if err != nil {
		return err
	}
	inc.LogIndexes = string(text)
	return model.UpdateFpIncidentTx(tx, inc.Id, map[string]any{"log_indexes": inc.LogIndexes})
}

// stateAuditLogIndexes are the audit entries a state_change cites: the
// newest run's and those of the open review's REJECTs, logged ones only.
func stateAuditLogIndexes(rs stateRuns, rv judge.ReviewInfo) []int64 {
	indexes := []int64{}
	add := func(index int64) {
		if index >= 0 && !slices.Contains(indexes, index) {
			indexes = append(indexes, index)
		}
	}
	if len(rs.runs) > 0 {
		add(rs.runs[len(rs.runs)-1].LogIndex)
	}
	for _, i := range rv.Runs {
		add(rs.runs[i].LogIndex)
	}
	return indexes
}

// baselineLogIndex is the entry of the newest logged revision of b: its own
// when it is logged, else the latest logged baseline of its model and
// source; -1 when there is none.
func baselineLogIndex(tx *gorm.DB, b *model.FpBaseline) (int64, error) {
	if b == nil {
		return model.FpLogIndexNone, nil
	}
	if b.LogIndex >= 0 {
		return b.LogIndex, nil
	}
	latest, err := model.GetLatestLoggedFpBaseline(tx, b.ModelKey, b.SourceType, 0)
	if err != nil || latest == nil {
		return model.FpLogIndexNone, err
	}
	return latest.LogIndex, nil
}

// modelPurityFlags are the model's purity flags at now (DP §10): the latest
// value of each flag raised by a run of the state's window of window
// seconds (source audit) and the flags of the model's unexpired passive
// alarms (source passive), ordered by name and source. They name no
// channel.
func modelPurityFlags(tx *gorm.DB, runs []model.FpRun, modelKey string, now, window int64) ([]RunPurityFlag, error) {
	latest := map[string]RunPurityFlag{}
	for _, r := range runs {
		if r.FinishedAt <= now-window || r.PurityFlags == "" {
			continue
		}
		var flags []RunPurityFlag
		if err := common.UnmarshalJsonStr(r.PurityFlags, &flags); err != nil {
			return nil, &storedDataError{fmt.Errorf("purity flags of run %d: %w", r.Id, err)}
		}
		for _, f := range flags {
			f.Source = purityFlagSourceAudit
			if f.Since == 0 {
				f.Since = r.FinishedAt
			}
			latest[f.Name] = f
		}
	}
	flags := slices.Collect(maps.Values(latest))
	passive, err := model.ListActiveFpPassiveFlagsTx(tx, modelKey, now)
	if err != nil {
		return nil, err
	}
	for _, f := range passive {
		flags = append(flags, RunPurityFlag{Name: f.Name, Source: purityFlagSourcePassive, Since: f.Since})
	}
	slices.SortFunc(flags, func(a, b RunPurityFlag) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Source, b.Source))
	})
	return flags, nil
}

// purityFlagNames is the sorted set of flag names: the public flag set.
func purityFlagNames(flags []RunPurityFlag) []string {
	names := []string{}
	for _, f := range flags {
		if !slices.Contains(names, f.Name) {
			names = append(names, f.Name)
		}
	}
	slices.Sort(names)
	return names
}

// bankNote is the level of a model's bank for one layer: the batches an
// audit may still draw and the days their remaining uses last.
type bankNote struct {
	Eligible int `json:"eligible"`
	Days     int `json:"days"`
}

// budgetNote is the e2e pool of a UTC budget day: its spend, its open
// reservations and its cap.
type budgetNote struct {
	Day      string `json:"day"`
	Spent    Amount `json:"spent"`
	Reserved Amount `json:"reserved"`
	Cap      Amount `json:"cap"`
}

// modelBankLevels are the levels of the model's KBF and FC banks, read with
// db: the batches its baseline data lists that an audit may still draw under
// bank, and the days they last at rate audits a day (bankLevel).
func modelBankLevels(db *gorm.DB, modelKey string, data BaselineData, bank BankSuite, rate float64, now int64) (map[string]bankNote, error) {
	levels := map[string]bankNote{}
	for _, layer := range []string{LayerKBF, LayerFC} {
		candidates, err := auditBatchCandidates(db, modelKey, layer, data)
		if err != nil {
			return nil, err
		}
		eligible, days := bankLevel(candidates, bank, rate, now)
		levels[layer] = bankNote{Eligible: eligible, Days: days}
	}
	return levels, nil
}

// stateNotes are the status row's admin notes at now (dr §2.2); keys it
// does not write are kept:
//   - indistinguishable_from (spec §8.4): the models of the claimed model's
//     vendor family among the baseline's discriminators that its
//     calibration cannot tell apart from it;
//   - skipped_layers, the layer availability (spec §5.5): the layers the
//     newest audit could not use, with their reason codes;
//   - bank: the levels of the KBF and FC banks under the active method,
//     left out when no method with an audit suite is active;
//   - budget: the e2e pool of the current UTC budget day against its cap.
func stateNotes(tx *gorm.DB, st *model.FpModelStatus, rs stateRuns, th judge.Thresholds, now int64) (string, error) {
	notes := map[string]any{}
	if st.Notes != "" && common.UnmarshalJsonStr(st.Notes, &notes) != nil {
		notes = map[string]any{}
	}
	target := rs.target
	indistinguishable := []string{}
	if b := rs.baseline; b != nil {
		family := rs.data.Vendor
		if target != nil && target.Family != "" {
			family = target.Family
		}
		var sameFamily []string
		for _, d := range rs.data.Discriminators {
			if d.Vendor == family && d.ModelKey != "" {
				sameFamily = append(sameFamily, d.ModelKey)
			}
		}
		var report CalibrationReport
		matrix := judge.DistinguishMatrix{}
		if b.Calibration != "" && common.UnmarshalJsonStr(string(b.Calibration), &report) == nil && report.Distinguish != nil {
			matrix[rs.baselineKey] = report.Distinguish
		}
		indistinguishable = judge.IndistinguishableFrom(rs.baselineKey, sameFamily, matrix, th)
	}
	notes["indistinguishable_from"] = indistinguishable

	// An unreadable record leaves the note empty: the notes are advisory.
	skipped := map[string]string{}
	if len(rs.runs) > 0 {
		newest, err := model.GetFpRunTx(tx, rs.runs[len(rs.runs)-1].Id)
		if err != nil {
			return "", err
		}
		var record AuditRecord
		if newest.LayerResults != "" && common.UnmarshalJsonStr(string(newest.LayerResults), &record) == nil && record.Skipped != nil {
			skipped = record.Skipped
		}
	}
	notes["skipped_layers"] = skipped

	s := operation_setting.GetFingerprintSetting()
	delete(notes, "bank")
	if def, err := activeAuditMethod(tx); err == nil && rs.baseline != nil {
		rate, err := baselineAuditRate(tx, def, s, rs.baselineKey)
		if err != nil {
			return "", err
		}
		levels, err := modelBankLevels(tx, rs.baselineKey, rs.data, def.Suite.Bank, rate, now)
		if err != nil {
			return "", err
		}
		notes["bank"] = levels
	} else if err != nil && !errors.Is(err, ErrAuditIncompatible) {
		return "", err
	}

	day := BudgetDayStart(now)
	budget := budgetNote{Day: BudgetDayName(day), Cap: CurrentBudgetCaps(s).E2E}
	rows, err := model.ListFpBudgetDaysTx(tx, day, day)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.Pool == model.FpBudgetPoolE2E {
			budget.Spent = Amount{Tokens: row.SpentTokens, USD: row.SpentUsd}
			budget.Reserved = Amount{Tokens: row.ReservedTokens, USD: row.ReservedUsd}
		}
	}
	notes["budget"] = budget
	text, err := common.Marshal(notes)
	return string(text), err
}

// afterCommit sends what the refresh leaves for after its commit: the
// incident_opened notice and the channel diagnoses of a new incident and
// of a review that became pending (dr §9.5). Failures are logged: the state
// is stored.
func (out refreshOutcome) afterCommit(modelKey string) {
	if out.incidentOpened > 0 {
		if _, err := NotifyRoot(NoticeIncidentOpened, "incident:"+strconv.FormatInt(out.incidentOpened, 10),
			map[string]any{"Id": out.incidentOpened, "Model": modelKey, "Path": model.FpPathE2E}); err != nil {
			common.SysError(common.LogText("fingerprint incident_opened notice of incident %d could not be sent: %v", out.incidentOpened, err))
		}
		startChannelDiagnosis(modelKey, model.FpTriggerInconsistent, out.confirmingRun)
	}
	if out.pendingRun > 0 {
		startChannelDiagnosis(modelKey, model.FpTriggerPending, out.pendingRun)
	}
}

// startChannelDiagnosis queues a channel diagnosis through the seam and
// logs a failure.
func startChannelDiagnosis(modelKey, trigger string, runID int64) {
	if enqueueChannelDiagnosis == nil {
		return
	}
	if err := enqueueChannelDiagnosis(modelKey, trigger, runID); err != nil {
		common.SysError(common.LogText("fingerprint channel diagnosis of model %s (%s, run %d) could not be queued: %v", modelKey, trigger, runID, err))
	}
}

// loadStatePool computes the pooled estimate of the runs of a confirmed
// review (dr §8.4, §9.5), outside any transaction: the mix estimate over
// their pooled KBF observations (their batches never overlap) and the
// attribution over their pooled FC answers (the union of their questions),
// with the confirming run, the last of runIDs, as the reference for the
// baseline, method and seed. Rows removed by the retention are missing
// from the pool. The attribution is {top, posterior} when it names a
// model, else {"determined": false}.
func loadStatePool(runIDs []int64) (*statePool, error) {
	pool := &statePool{runIDs: runIDs}
	undetermined, err := common.Marshal(map[string]any{"determined": false})
	if err != nil {
		return nil, err
	}
	pool.attribution = string(undetermined)
	if len(runIDs) == 0 {
		return pool, nil
	}
	var confirming finalizeInput
	var kbf []judge.KBFObs
	fc, questions := judge.FCCounts{}, map[string]probe.FCQuestion{}
	for _, id := range runIDs {
		run, err := model.GetFpRun(id)
		if err != nil {
			return nil, err
		}
		in, _, err := loadFinalizeInput(run)
		if err != nil {
			return nil, err
		}
		requests, err := model.ListFpRunRequests(id)
		if err != nil {
			return nil, err
		}
		results, err := model.ListFpProbeResults(id, "", in.source)
		if err != nil {
			return nil, err
		}
		resultByID := map[int64]model.FpProbeResult{}
		for _, res := range results {
			resultByID[res.Id] = res
		}
		planned := plannedRows(requests)
		kbf = append(kbf, kbfObservations(layerRows(planned, LayerKBF), resultByID)...)
		counts, _ := fcObservations(layerRows(planned, LayerFC), resultByID, in.fcQuestions)
		for q, cats := range counts {
			if fc[q] == nil {
				fc[q] = map[string]int{}
			}
			for c, n := range cats {
				fc[q][c] += n
			}
		}
		maps.Copy(questions, in.fcQuestions)
		confirming = in
	}
	confirming.fcQuestions = questions
	a, err := loadAttributionInput(model.DB, confirming)
	if err != nil {
		return nil, err
	}
	out := auditOutcome{kbfObs: kbf, fcObs: fc}
	top, named := "", false
	if len(a.library) > 0 && len(fc) > 0 {
		post := judge.AttributeFC(a.library, fc, questions, confirming.suite.Attribution.Alpha)
		if top, named = judge.MostLikelyModel(post, a.matrix, confirming.def.Thresholds); named {
			text, err := common.Marshal(map[string]any{"top": top, "posterior": post})
			if err != nil {
				return nil, err
			}
			pool.attribution = string(text)
		}
	}
	out.estimateMix(confirming, top, named)
	pool.mix = out.mix
	return pool, nil
}

// ---------------------------------------------------------------------------
// Step C: triggers (dr §9.6)
// ---------------------------------------------------------------------------

// queueTriggers queues, in step A's transaction tx that holds st, the
// model's status row, the confirms the monitored run calls for (dr §9.6):
// the confirm of an e2e REJECT; another confirm after an inconclusive
// confirm while the review stays open, unless the review's confirms are
// used up; the confirm of an e-value alarm; and for a flag-only L1 or L0
// outcome of an e2e run one confirm within the shared cooldown. They commit
// with the run's monitored_at. It notes in out what follows after the
// state refresh: the REJECT's channel diagnosis, the notices and the review
// re-check a confirm was held for (enqueueConfirmTx), queued after commit.
// A confirm run's own flags start nothing; a lab instance queues no
// confirm. Under the review re-check guard of def, the run's method, a
// confirm that ended PASS or REJECT and left a review open (it started
// before the review's first REJECT finished, so it was never held for that
// review's re-check, or it opened the review itself) is retried like an
// inconclusive one.
func (out *monitorOutcome) queueTriggers(tx *gorm.DB, st *model.FpModelStatus, run *model.FpRun, def MethodDefinition, alarm bool, now int64) error {
	lab := CurrentDeps().E2ELabOrigin != ""
	ref := confirmTriggerRefPrefix + strconv.FormatInt(run.Id, 10)
	enqueue := func(trigger string) (confirmQueued, error) {
		if lab {
			return confirmQueued{}, nil
		}
		q, err := enqueueConfirmTx(tx, st, ConfirmRequest{ModelKey: run.ModelKey, Trigger: trigger, TriggerRef: ref}, now)
		if q.recheck != 0 {
			out.recheck = q.recheck
		}
		return q, err
	}
	if run.Kind == model.FpRunKindE2E && run.Result == judge.ResultReject {
		out.diagnose = true
		if _, err := enqueue(model.FpTriggerReject); err != nil {
			return err
		}
	}
	guarded := def.Suite.Audit != nil && def.Suite.Audit.Triggers.ReviewRecheck != nil
	conclusive := run.Result == judge.ResultPass || run.Result == judge.ResultReject
	if run.Kind == model.FpRunKindConfirm && (run.Result == judge.ResultInconclusive || guarded && conclusive) {
		review, _, err := confirmReview(tx, st, now)
		if err != nil {
			return err
		}
		if review.Open {
			q, err := enqueue(model.FpTriggerConfirmRetry)
			if err != nil {
				return err
			}
			out.unresolved, out.attempts = q.capped, q.attempts
		}
	}
	if alarm {
		if _, err := enqueue(model.FpTriggerEAlarm); err != nil {
			return err
		}
	}
	if run.Kind != model.FpRunKindE2E || run.PurityFlags == "" {
		return nil
	}
	var flags []RunPurityFlag
	if err := common.UnmarshalJsonStr(run.PurityFlags, &flags); err != nil {
		// Unreadable flags start nothing; the monitor step still commits.
		out.flagsErr = &storedDataError{fmt.Errorf("purity flags of run %d: %w", run.Id, err)}
		return nil
	}
	for _, f := range flags {
		switch f.Name {
		case FlagL1Mismatch, FlagL1MixedRouting:
			out.l1Flags = append(out.l1Flags, f.Name)
		case FlagL0Failed, FlagL0Mismatch:
			out.l0Flags = append(out.l0Flags, f.Name)
		}
	}
	var err error
	switch {
	case len(out.l1Flags) > 0:
		_, err = enqueue(model.FpTriggerL1Flag)
	case len(out.l0Flags) > 0:
		_, err = enqueue(model.FpTriggerL0Flag)
	}
	return err
}

// afterCommit sends what step A leaves for after the state refresh: the
// channel diagnosis of an e2e REJECT, the confirm_unresolved notice once
// the review's confirms are used up, and an l1_flag or l0_flag notice per
// layer with a flag-only outcome. Nothing when this call did not run step
// A.
func (out monitorOutcome) afterCommit() error {
	if !out.monitored {
		return nil
	}
	key, runID := out.run.ModelKey, out.run.Id
	errs := []error{out.flagsErr}
	if out.recheck != 0 {
		// A failure leaves the held confirm's start to queue it.
		if _, err := queueRecheckDrift(out.recheck, CurrentDeps().Now().Unix()); err != nil {
			errs = append(errs, fmt.Errorf("review re-check of baseline %d: %w", out.recheck, err))
		}
	}
	if out.diagnose {
		startChannelDiagnosis(key, model.FpTriggerReject, runID)
	}
	if out.unresolved {
		if _, err := NotifyRoot(NoticeConfirmUnresolved, "model:"+key,
			map[string]any{"Model": key, "Run": runID, "Attempts": out.attempts}); err != nil {
			errs = append(errs, err)
		}
	}
	for _, layer := range []struct {
		kind  string
		names []string
	}{{NoticeL1Flag, out.l1Flags}, {NoticeL0Flag, out.l0Flags}} {
		if len(layer.names) == 0 {
			continue
		}
		names := slices.Sorted(slices.Values(layer.names))
		if _, err := NotifyRoot(layer.kind, "model:"+key,
			map[string]any{"Model": key, "Run": runID, "Outcome": strings.Join(names, ",")}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Confirm queue (dr §10)
// ---------------------------------------------------------------------------

// ConfirmRequest asks for a confirm audit of a model.
type ConfirmRequest struct {
	ModelKey string
	// Trigger is reject, confirm_retry, e_alarm, passive, l1_flag, l0_flag
	// or manual.
	Trigger    string
	TriggerRef string
	// Deadline is informational; the start is scheduled within the hour.
	Deadline int64
}

// confirmQueued is what enqueueConfirmTx did.
type confirmQueued struct {
	runID   int64
	created bool
	// capped: a confirm_retry found the review's confirms used up. Nothing
	// was queued then, nor for an l1_flag or l0_flag trigger within the
	// cooldown (run id 0 in both cases).
	capped   bool
	attempts int
	// recheck is the baseline whose drift check the confirm was held for,
	// to queue after commit (queueRecheckDrift); 0 when it was not held.
	recheck int64
}

// EnqueueConfirmAudit creates, or joins, the model's pending confirm run
// (dr §10), in one transaction under the model's status row lock, so two
// nodes never create two confirms. A pending or running confirm of the
// model is joined: the trigger is added to its progress.joined and
// created is false. Otherwise a pending confirm run is created, scheduled
// a secret uniform delay of ConfirmDelayMinutes ahead and never before a
// running e2e run's window ends, addressed to the open review's first
// REJECT. Reject and confirm_retry triggers count against the review's
// ConfirmMaxPerReview; a confirm_retry past it, and an l1_flag or l0_flag
// trigger within LayerFlagCooldownHours of the last one, queue nothing
// (run id 0). It refuses on a lab instance.
func EnqueueConfirmAudit(req ConfirmRequest) (runID int64, created bool, err error) {
	if CurrentDeps().E2ELabOrigin != "" {
		return 0, false, ErrConfirmOnLabInstance
	}
	if req.ModelKey == "" || !slices.Contains(confirmTriggers, req.Trigger) {
		return 0, false, fmt.Errorf("fingerprint: invalid confirm request (model %q, trigger %q)", req.ModelKey, req.Trigger)
	}
	if len(req.TriggerRef) > 64 {
		return 0, false, errors.New("fingerprint: a confirm trigger reference has at most 64 bytes")
	}
	now := CurrentDeps().Now().Unix()
	var q confirmQueued
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		st, err := model.LockFpModelStatus(tx, req.ModelKey, model.FpPathE2E)
		if err != nil {
			return err
		}
		if q, err = enqueueConfirmTx(tx, st, req, now); err != nil || q.runID == 0 {
			return err
		}
		return model.SaveFpModelStatusTx(tx, st)
	})
	if err == nil && q.recheck != 0 {
		// A failure leaves the held confirm's start to queue it.
		if _, qerr := queueRecheckDrift(q.recheck, now); qerr != nil {
			common.SysError(common.LogText("fingerprint review re-check of baseline %d for confirm run %d could not be queued: %v",
				q.recheck, q.runID, qerr))
		}
	}
	return q.runID, q.created, err
}

// enqueueConfirmTx is the confirm queue of EnqueueConfirmAudit in tx, which
// holds st, the model's status row: it updates st's confirm bookkeeping and
// leaves saving it to the caller. The post-audit pipeline calls it in its
// monitor step, so a run's confirms commit with its monitored_at. Whatever
// the trigger, a confirm it creates or joins while pending is held for the
// review re-check of the open review (holdForRecheck); the baseline whose
// drift check the caller queues after commit is q.recheck.
func enqueueConfirmTx(tx *gorm.DB, st *model.FpModelStatus, req ConfirmRequest, now int64) (confirmQueued, error) {
	var q confirmQueued
	triggers, err := activeAuditTriggers(tx)
	if err != nil {
		return q, err
	}
	flag := req.Trigger == model.FpTriggerL1Flag || req.Trigger == model.FpTriggerL0Flag
	if flag && st.L1FlagAt > 0 && now-st.L1FlagAt < int64(triggers.LayerFlagCooldownHours)*3600 {
		return q, nil
	}
	joined, err := joinConfirm(tx, req, now)
	if err != nil {
		return q, err
	}
	if joined == 0 && req.Trigger == model.FpTriggerConfirmRetry && st.ConfirmAttempts >= triggers.ConfirmMaxPerReview {
		q.capped, q.attempts = true, st.ConfirmAttempts
		return q, nil
	}
	// The open review: a new confirm is addressed to its first REJECT, and
	// its REJECTs' baselines decide the confirm's review re-check.
	rs, ok, err := loadStateRuns(tx, st, now, false)
	if err != nil {
		return q, err
	}
	var review judge.ReviewInfo
	if ok {
		review = judge.Review(rs.in, rs.def.Thresholds)
	}
	if joined > 0 {
		q.runID = joined
	} else {
		if q.runID, err = createConfirm(tx, req, rs.reviewFirstRun(review), triggers, now); err != nil {
			return q, err
		}
		q.created = true
		if req.Trigger == model.FpTriggerReject || req.Trigger == model.FpTriggerConfirmRetry {
			st.ConfirmAttempts++
		}
	}
	if ok {
		if q.recheck, err = holdForRecheck(tx, q.runID, &rs, review, now); err != nil {
			return q, err
		}
	}
	switch {
	case flag:
		st.L1FlagAt = now
	case req.Trigger == model.FpTriggerEAlarm:
		st.EAlarmRunId = q.runID
	}
	q.attempts = st.ConfirmAttempts
	return q, nil
}

// activeAuditTriggers are the confirm triggers of the active method's audit
// suite read with tx, the default suite's without a compatible one.
func activeAuditTriggers(tx *gorm.DB) (AuditTriggers, error) {
	def, err := activeAuditMethod(tx)
	if errors.Is(err, ErrAuditIncompatible) {
		return DefaultAuditSuite().Triggers, nil
	}
	if err != nil {
		return AuditTriggers{}, err
	}
	return def.Suite.Audit.Triggers, nil
}

// joinConfirm adds the trigger to the model's pending or running confirm
// and returns its id, or 0 when there is none. The run row is locked before
// its progress is read, the lock under which a tick merges the progress it
// writes (model.TouchFpRun), so neither overwrites the other.
func joinConfirm(tx *gorm.DB, req ConfirmRequest, now int64) (int64, error) {
	active, err := model.ListActiveFpRunsOfModelTx(tx, req.ModelKey, []string{model.FpRunKindConfirm})
	if err != nil || len(active) == 0 {
		return 0, err
	}
	run, err := model.LockFpRun(tx, active[0].Id)
	if err != nil {
		return 0, err
	}
	if run.Status != model.FpRunStatusPending && run.Status != model.FpRunStatusRunning {
		// It finished since it was listed: a new confirm is queued.
		return 0, nil
	}
	progress := decodeAuditProgress(run)
	progress.Joined = append(progress.Joined, ConfirmJoin{Trigger: req.Trigger, Ref: req.TriggerRef, At: now})
	text, err := common.Marshal(progress)
	if err != nil {
		return 0, err
	}
	return run.Id, model.UpdateFpRunTx(tx, run.Id, map[string]any{"progress": string(text)})
}

// createConfirm inserts the pending confirm run of a request, addressed to
// the open review's first REJECT confirmOf (0 for none).
func createConfirm(tx *gorm.DB, req ConfirmRequest, confirmOf int64, triggers AuditTriggers, now int64) (int64, error) {
	target, err := model.GetFpAuditTargetByModelTx(tx, req.ModelKey)
	if err != nil {
		return 0, err
	}
	targetID := int64(0)
	if target != nil {
		targetID = target.Id
	}
	scheduled, err := confirmScheduledAt(tx, req.ModelKey, triggers, now)
	if err != nil {
		return 0, err
	}
	run := &model.FpRun{Kind: model.FpRunKindConfirm, Path: model.FpPathE2E, ModelKey: req.ModelKey, AuditTargetId: targetID,
		Status: model.FpRunStatusPending, TriggerKind: req.Trigger, TriggerRef: req.TriggerRef, ConfirmOf: confirmOf,
		ScheduledAt: scheduled, CreatedAt: now, LogIndex: model.FpLogIndexNone}
	if err := model.CreateFpRunTx(tx, run); err != nil {
		return 0, err
	}
	return run.Id, nil
}

// confirmScheduledAt is the start of a confirm queued at now (dr §10): a
// secret uniform delay of ConfirmDelayMinutes ahead, and never before a
// running e2e run of the model ends its window.
func confirmScheduledAt(tx *gorm.DB, modelKey string, triggers AuditTriggers, now int64) (int64, error) {
	lo, hi := int64(triggers.ConfirmDelayMinutes[0])*60, int64(triggers.ConfirmDelayMinutes[1])*60
	scheduled := now + lo + newSecretRand().Int64N(max(hi-lo, 0)+1)
	running, err := model.ListActiveFpRunsOfModelTx(tx, modelKey, []string{model.FpRunKindE2E})
	if err != nil {
		return 0, err
	}
	for _, r := range running {
		if r.Status == model.FpRunStatusRunning {
			scheduled = max(scheduled, r.WindowEnd+60)
		}
	}
	return scheduled, nil
}

// confirmReview is the open review of st's model as a confirm start reads
// it with tx (its BatchIDs are the confirm exclusion set, dr §6.3), and the
// runs it was replayed from.
func confirmReview(tx *gorm.DB, st *model.FpModelStatus, now int64) (judge.ReviewInfo, []model.FpRun, error) {
	rs, ok, err := loadStateRuns(tx, st, now, false)
	if err != nil || !ok {
		return judge.ReviewInfo{}, rs.runs, err
	}
	return judge.Review(rs.in, rs.def.Thresholds), rs.runs, nil
}

// ---------------------------------------------------------------------------
// Review re-check guard (an operator decision beyond the phase-2 design)
// ---------------------------------------------------------------------------

// Outcomes of a review re-check (ReviewRecheck.Outcome). A drift check that
// ended without deciding gives its own end instead: inconclusive, reject (a
// baseline no longer active is not marked stale), cancelled or failed.
const (
	RecheckOutcomePass  = "pass"
	RecheckOutcomeStale = "baseline_stale"
	// RecheckOutcomeMissing: no drift check of the baseline was queued
	// since the hold, and none can be (the baseline is no longer active).
	RecheckOutcomeMissing = "missing"
	// RecheckOutcomeTimeout: the check did not end within
	// recheckTimeoutSeconds of the hold (its drift run is still pending or
	// running, or none could be queued), for example while the reference
	// task is paused.
	RecheckOutcomeTimeout = "timeout"
)

const (
	// recheckPollSeconds is how far a held confirm's start moves each time
	// it finds its re-check undecided; the end of the drift check releases
	// it sooner (afterDrift).
	recheckPollSeconds int64 = 3600
	// recheckTimeoutSeconds bounds a hold: an hour for the reference task to
	// start the check, its send window, and an hour to finalize it. A check
	// still undecided then falls back to the confirm, like any undecidable
	// end.
	recheckTimeoutSeconds = driftWindowSeconds + 2*recheckPollSeconds
)

// ReviewRecheck is the hold of a confirm on the drift check of the baseline
// its review's REJECT was judged against (progress.recheck): while Outcome
// is empty the confirm does not start and holds back no e2e run.
type ReviewRecheck struct {
	BaselineID int64 `json:"baseline_id"`
	// RunID is the REJECT the confirm was held for.
	RunID int64 `json:"run_id"`
	// Since: a capture or passed drift check of the baseline at or after
	// Since, the REJECT run's start less the reuse window, decides it.
	Since int64 `json:"since"`
	At    int64 `json:"at"`
	// Outcome is how the re-check ended, with the drift run that ended it
	// and that run's reason, at ResolvedAt.
	Outcome    string `json:"outcome,omitempty"`
	DriftRunID int64  `json:"drift_run_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	ResolvedAt int64  `json:"resolved_at,omitempty"`
}

// heldForRecheck reports whether a confirm run waits for its review
// re-check.
func heldForRecheck(run *model.FpRun) bool {
	hold := decodeAuditProgress(run).Recheck
	return hold != nil && hold.Outcome == ""
}

// holdForRecheck holds the pending confirm confirmID that a trigger queued
// or joined, in tx which holds the model's status row, under the review
// re-check guard of rs.def, the method of the model's state: when review,
// the open review replayed from rs, has a REJECT judged against an active
// baseline that was neither captured nor passed a drift check at most
// ReuseHours before that REJECT started, and the confirm was not held
// before, the confirm's progress records the hold on the oldest such REJECT
// and its start moves recheckPollSeconds ahead. A running confirm cannot be
// held; it does not decide a review whose first REJECT finished after it
// started (judge.RunSummary.StartedAt). It returns the baseline whose drift
// check (queueRecheckDrift) is queued after commit, or 0.
func holdForRecheck(tx *gorm.DB, confirmID int64, rs *stateRuns, review judge.ReviewInfo, now int64) (int64, error) {
	audit := rs.def.Suite.Audit
	if audit == nil || audit.Triggers.ReviewRecheck == nil || !review.Open {
		return 0, nil
	}
	reuse := int64(audit.Triggers.ReviewRecheck.ReuseHours) * 3600
	// A locking read: the latest progress, whatever snapshot tx holds.
	confirm, err := model.LockFpRun(tx, confirmID)
	if err != nil {
		return 0, err
	}
	progress := decodeAuditProgress(confirm)
	if confirm.Status != model.FpRunStatusPending || progress.Recheck != nil {
		return 0, nil
	}
	baselines := map[int64]*model.FpBaseline{}
	for _, i := range review.Runs {
		reject := &rs.runs[i]
		baseline, read := baselines[reject.BaselineId]
		if !read {
			baseline, err = model.GetFpBaselineTx(tx, reject.BaselineId)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return 0, err
			}
			baselines[reject.BaselineId] = baseline
		}
		since := reject.StartedAt - reuse
		if baseline == nil || baseline.Status != model.FpBaselineStatusActive || max(baseline.VerifiedAt, baseline.CapturedAt) >= since {
			continue
		}
		progress.Recheck = &ReviewRecheck{BaselineID: baseline.Id, RunID: reject.Id, Since: since, At: now}
		text, err := common.Marshal(progress)
		if err != nil {
			return 0, err
		}
		err = model.UpdateFpRunTx(tx, confirm.Id, map[string]any{"progress": string(text), "scheduled_at": now + recheckPollSeconds})
		return baseline.Id, err
	}
	return 0, nil
}

// queueRecheckDrift queues the review re-check of a baseline at now: a
// drift check with trigger review_recheck, or, when one is already pending,
// that one, which becomes the re-check (trigger review_recheck, due now).
// One check per baseline serves every held confirm. A baseline that is no
// longer active gets none (0, nil).
func queueRecheckDrift(baselineID, now int64) (int64, error) {
	runID, created, err := enqueueDrift(baselineID, model.FpTriggerReviewRecheck, now)
	if errors.Is(err, errDriftBaselineInactive) {
		return 0, nil
	}
	if err != nil || created {
		return runID, err
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		run, err := model.LockFpRun(tx, runID)
		if err != nil || run.Status != model.FpRunStatusPending {
			return err
		}
		return model.UpdateFpRunTx(tx, runID, map[string]any{"trigger_kind": model.FpTriggerReviewRecheck,
			"scheduled_at": min(run.ScheduledAt, now)})
	})
	return runID, err
}

// recheckVerdict reads with db how the re-check of hold ended at now: stale
// when the baseline was marked stale, with the drift check that marked it;
// pass when it was captured or passed a drift check at or after
// hold.Since; else the end of its latest drift check that finished after
// the hold, with that run and its reason. Until recheckTimeoutSeconds after
// the hold it is "" while a drift check of the baseline is pending or
// running (driftRunID is that check) or none was queued since the hold
// (driftRunID 0: the confirm's start queues one); then timeout. It is
// missing when none can be queued, the baseline being no longer active.
func recheckVerdict(db *gorm.DB, hold ReviewRecheck, now int64) (outcome string, driftRunID int64, reason string, err error) {
	baseline, err := model.GetFpBaselineTx(db, hold.BaselineID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RecheckOutcomeMissing, 0, "no_baseline", nil
	}
	if err != nil {
		return "", 0, "", err
	}
	runs, err := model.ListFpRunsOfBaselineTx(db, model.FpRunKindDrift, baseline.Id, driftFailedRunsLookback)
	if err != nil {
		return "", 0, "", err
	}
	switch {
	case baseline.StaleAt > 0:
		// The drift check that marked it stale, when one did.
		for _, r := range runs {
			if r.Result == judge.ResultReject && r.FinishedAt == baseline.StaleAt {
				driftRunID = r.Id
				break
			}
		}
		return RecheckOutcomeStale, driftRunID, baseline.StaleReason, nil
	case max(baseline.VerifiedAt, baseline.CapturedAt) >= hold.Since:
		return RecheckOutcomePass, baseline.DriftRunId, "", nil
	}
	expired := now >= hold.At+recheckTimeoutSeconds
	for _, r := range runs {
		switch {
		case (r.Status == model.FpRunStatusPending || r.Status == model.FpRunStatusRunning) && expired:
			return RecheckOutcomeTimeout, r.Id, r.Status, nil
		case r.Status == model.FpRunStatusPending || r.Status == model.FpRunStatusRunning:
			return "", r.Id, "", nil
		case r.FinishedAt < hold.At:
			continue
		case r.Status == model.FpRunStatusSucceeded && r.Result == judge.ResultPass:
			return RecheckOutcomePass, r.Id, "", nil
		case r.Status == model.FpRunStatusSucceeded && r.Result != "":
			return strings.ToLower(r.Result), r.Id, r.DecisionReason, nil
		default:
			return r.Status, r.Id, cmp.Or(r.DecisionReason, r.Error), nil
		}
	}
	switch {
	case baseline.Status != model.FpBaselineStatusActive:
		return RecheckOutcomeMissing, 0, "baseline_" + baseline.Status, nil
	case expired:
		return RecheckOutcomeTimeout, 0, "not_queued", nil
	}
	return "", 0, "", nil
}

// resolveRecheckTx ends the hold of the pending confirm whose row tx holds,
// after the model's status row, once its re-check is decided at now, and
// returns the outcome ("" while it is not): stale cancels the confirm with
// reason baseline_stale, since the review it was queued for ends
// unconfirmed (the REJECT's reference moved); any other outcome, a timeout
// included, schedules it as the confirm queue does (confirmScheduledAt), so
// an undecidable check falls back to the confirm. The outcome is kept in
// the confirm's progress.
func resolveRecheckTx(tx *gorm.DB, confirm *model.FpRun, now int64) (string, error) {
	progress := decodeAuditProgress(confirm)
	hold := progress.Recheck
	if hold == nil || hold.Outcome != "" {
		return "", nil
	}
	outcome, driftRunID, reason, err := recheckVerdict(tx, *hold, now)
	if err != nil || outcome == "" {
		return "", err
	}
	hold.Outcome, hold.DriftRunID, hold.Reason, hold.ResolvedAt = outcome, driftRunID, reason, now
	text, err := common.Marshal(progress)
	if err != nil {
		return "", err
	}
	fields := map[string]any{"progress": string(text)}
	if outcome == RecheckOutcomeStale {
		fields["status"], fields["decision_reason"], fields["finished_at"] = model.FpRunStatusCancelled, AuditGateBaselineStale, now
	} else {
		triggers, err := activeAuditTriggers(tx)
		if err != nil {
			return "", err
		}
		if fields["scheduled_at"], err = confirmScheduledAt(tx, confirm.ModelKey, triggers, now); err != nil {
			return "", err
		}
	}
	if outcome != RecheckOutcomePass && outcome != RecheckOutcomeStale {
		common.SysLog(common.LogText("fingerprint confirm run %d of model %s: the review re-check of baseline %d ended %s (%s); the confirm runs",
			confirm.Id, confirm.ModelKey, hold.BaselineID, outcome, reason))
	}
	return outcome, model.UpdateFpRunTx(tx, confirm.Id, fields)
}

// resolveRecheckHolds ends the holds of the model's pending confirms on the
// re-check of baselineID that are decided at now, each in a transaction of
// its own under the model's status row lock, then the confirm's row lock.
func resolveRecheckHolds(ctx context.Context, modelKey string, baselineID, now int64) error {
	confirms, err := model.ListActiveFpRunsOfModelTx(model.DB, modelKey, []string{model.FpRunKindConfirm})
	if err != nil {
		return err
	}
	var errs []error
	for i := range confirms {
		if hold := decodeAuditProgress(&confirms[i]).Recheck; hold == nil || hold.Outcome != "" || hold.BaselineID != baselineID {
			continue
		}
		errs = append(errs, model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if _, err := model.LockFpModelStatus(tx, modelKey, model.FpPathE2E); err != nil {
				return err
			}
			locked, err := model.LockFpRun(tx, confirms[i].Id)
			if err != nil || locked.Status != model.FpRunStatusPending {
				return err
			}
			_, err = resolveRecheckTx(tx, locked, now)
			return err
		}))
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Incident actions (dr §18 service side)
// ---------------------------------------------------------------------------

// AddIncidentAction records an admin action on an incident (dr §18): action
// is one of channel_disabled, channel_removed, route_changed,
// upstream_contacted or other, and note must pass ValidatePublicNote; a
// refused note refuses the request and nothing is written. The action is
// added to the incident and, after genesis, logged as an incident entry
// with event "action".
func AddIncidentAction(ctx context.Context, incidentID int64, action, note string, now int64) error {
	if !slices.Contains(adminIncidentActions, action) {
		return common.NewMessage(errIncidentAction, map[string]any{"kind": action})
	}
	if err := ValidatePublicNote(note); err != nil {
		return err
	}
	return retryLogTx(ctx, func(tx *gorm.DB) error {
		inc, err := lockIncident(tx, incidentID)
		if err != nil {
			return err
		}
		if err := model.AppendFpIncidentActionTx(tx, inc.Id,
			map[string]any{"at": now, "kind": IncidentEventAction, "action": action, "note": note}); err != nil {
			return err
		}
		return appendIncidentEntryIfLogged(tx, inc, IncidentBody{IncidentID: inc.Id, Model: inc.ModelKey, Event: IncidentEventAction,
			At: now, Action: action, Note: note})
	})
}

// ResolveIncident marks an incident handled (dr §18): note, when given,
// must pass ValidatePublicNote. It sets resolved_at, adds a "resolved"
// action and, after genesis, a "resolved" incident entry, then refreshes
// the model's state: a resolved incident lets an inconsistent model clear.
func ResolveIncident(ctx context.Context, incidentID int64, note string, now int64) error {
	if note != "" {
		if err := ValidatePublicNote(note); err != nil {
			return err
		}
	}
	var modelKey string
	err := retryLogTx(ctx, func(tx *gorm.DB) error {
		inc, err := lockIncident(tx, incidentID)
		if err != nil {
			return err
		}
		if inc.ResolvedAt != 0 {
			return common.NewMessage(errIncidentResolved, map[string]any{"id": incidentID})
		}
		modelKey = inc.ModelKey
		if _, err := model.ResolveFpIncidentTx(tx, inc.Id, now); err != nil {
			return err
		}
		action := map[string]any{"at": now, "kind": IncidentEventResolved}
		if note != "" {
			action["note"] = note
		}
		if err := model.AppendFpIncidentActionTx(tx, inc.Id, action); err != nil {
			return err
		}
		return appendIncidentEntryIfLogged(tx, inc, IncidentBody{IncidentID: inc.Id, Model: inc.ModelKey, Event: IncidentEventResolved,
			At: now, Note: note})
	})
	if err != nil {
		return err
	}
	return RefreshModelState(ctx, modelKey, now)
}

// lockIncident locks an incident for an admin change in the canonical lock
// order (dr §2.3): its model's status row first, so a concurrent state
// refresh of the model, which locks both in that order, sees the change
// whole; then the incident. It refuses with "Incident {{id}} was not
// found".
func lockIncident(tx *gorm.DB, id int64) (*model.FpIncident, error) {
	notFound := common.NewMessage(errIncidentNotFound, map[string]any{"id": id})
	found, err := model.GetFpIncidentTx(tx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := model.LockFpModelStatus(tx, found.ModelKey, model.FpPathE2E); err != nil {
		return nil, err
	}
	inc, err := model.LockFpIncident(tx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	if inc.ModelKey != found.ModelKey {
		return nil, fmt.Errorf("fingerprint: incident %d changed its model while it was locked", id)
	}
	return inc, nil
}

// appendIncidentEntryIfLogged appends an incident entry after genesis.
func appendIncidentEntryIfLogged(tx *gorm.DB, inc *model.FpIncident, body IncidentBody) error {
	state, err := model.GetFpLogState(tx)
	if err != nil || state == nil {
		return err
	}
	return appendIncidentEntry(tx, inc, body)
}
