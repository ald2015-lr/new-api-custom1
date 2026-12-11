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
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// Maintenance task (dr §11) and the schedule of the runner's system tasks
// (dr §17).

const (
	// bhFinalDelaySeconds: the final BH pass of a UTC day runs once the day
	// has been over this long.
	bhFinalDelaySeconds = 15 * 60
	// maintenanceListLimit bounds the rows one step reads.
	maintenanceListLimit = 100
	// maintenanceBHTimesLimit bounds the finish times the final BH pass
	// reads to find its days.
	maintenanceBHTimesLimit = 1000
	// maintenanceSettleLimit bounds the runs one maintenance run settles.
	maintenanceSettleLimit = 200
	// orphanHeartbeatSeconds: a running run nobody touched for this long
	// and past its window's grace is finalized as interrupted.
	orphanHeartbeatSeconds = 3600
	// retentionBatch and retentionMaxBatches bound one retention delete.
	retentionBatch      = 1000
	retentionMaxBatches = 50
	// budgetDayRetentionDays: ledger rows older than this are deleted.
	budgetDayRetentionDays = 400
	// baselineAgingDays: a baseline with no passed drift check for longer
	// gets the baseline_aging notice.
	baselineAgingDays = 10
	// bankLowDays: a bank projected to run out sooner gets bank_low.
	bankLowDays = 7
)

// MaintenanceSummary counts what one maintenance run did (dr §11); it is
// the system task's result, well under 1 KiB.
type MaintenanceSummary struct {
	BHDays              int   `json:"bh_days"`
	BHRuns              int   `json:"bh_runs"`
	ModelsRefreshed     int   `json:"models_refreshed"`
	RunsInterrupted     int   `json:"runs_interrupted"`
	CancelledFinalized  int   `json:"cancelled_finalized"`
	RunsMissed          int   `json:"runs_missed"`
	RunsLogged          int   `json:"runs_logged"`
	RunsReplayed        int   `json:"runs_replayed"`
	ChannelDiagnoses    int   `json:"channel_diagnoses"`
	Notices             int   `json:"notices"`
	ProbeResultsDeleted int64 `json:"probe_results_deleted"`
	RunRequestsDeleted  int64 `json:"run_requests_deleted"`
	BudgetDaysDeleted   int64 `json:"budget_days_deleted"`
	RunsSettled         int   `json:"runs_settled"`
	Errors              int   `json:"errors"`
}

// maintenance is one maintenance run.
type maintenance struct {
	ctx     context.Context
	now     int64
	s       *operation_setting.FingerprintSetting
	deps    Deps
	summary MaintenanceSummary
	errs    []error
}

// fail records a failed item; the step goes on with the next one.
func (m *maintenance) fail(err error) {
	if err == nil {
		return
	}
	m.summary.Errors++
	if len(m.errs) < 5 {
		m.errs = append(m.errs, err)
	}
}

// RunMaintenance runs the hourly maintenance (dr §11) at now, each step
// bounded and stopping when ctx ends: the final BH pass of the ended days,
// the state of every audited model, the orphan sweep, the log replay of
// finished runs without their entry, the post-audit replay of unmonitored
// runs, the daily channel diagnosis (not on a lab instance), the notices
// (bank_low, baseline_aging, the baseline_stale reminder,
// lineup_review_pending, budget_confirm_overdraft), the retention and the
// settlement of unsettled runs. A failed item is counted and the step goes
// on; the error returned joins the first failures.
func RunMaintenance(ctx context.Context, now int64) (MaintenanceSummary, error) {
	m := &maintenance{ctx: ctx, now: now, s: operation_setting.GetFingerprintSetting(), deps: CurrentDeps()}
	refreshed := m.finalBH()
	steps := []func(){
		func() { m.refreshStates(refreshed) },
		m.sweepOrphans,
		m.replayLog,
		m.replayPipeline,
		m.dailyDiagnosis,
		m.notices,
		m.retention,
		m.settle,
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return m.summary, err
		}
		step()
	}
	return m.summary, errors.Join(m.errs...)
}

// finalBH runs the final BH pass (dr §9.3) of every UTC day that ended at
// least 15 minutes ago and still has a run with a provisional or empty BH
// state: each of its BH runs becomes discovery or dismissed, and the
// models whose dismissal changed are refreshed. It returns them.
func (m *maintenance) finalBH() map[string]bool {
	refreshed := map[string]bool{}
	times, err := model.ListFpBHPendingFinishTimes(BudgetDayStart(m.now-bhFinalDelaySeconds), maintenanceBHTimesLimit)
	if err != nil {
		m.fail(err)
		return refreshed
	}
	var days []int64
	for _, t := range times {
		if day := BudgetDayStart(t); !slices.Contains(days, day) {
			days = append(days, day)
		}
	}
	changed := map[string]bool{}
	for _, day := range days {
		if m.ctx.Err() != nil {
			break
		}
		n, models, err := finalBHDay(m.ctx, day)
		if err != nil {
			m.fail(fmt.Errorf("final BH of day %s: %w", BudgetDayName(day), err))
			continue
		}
		m.summary.BHDays++
		m.summary.BHRuns += n
		for _, key := range models {
			changed[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		if err := RefreshModelState(m.ctx, key, m.now); err != nil {
			m.fail(fmt.Errorf("model state of %s: %w", key, err))
			continue
		}
		refreshed[key] = true
		m.summary.ModelsRefreshed++
	}
	return refreshed
}

// finalBHDay sets the final BH state of every BH run that finished in the
// UTC day starting at day, in one transaction: one pass per non-empty
// family (bhFamily: the verified names, then the relay names), each under
// the thresholds of the method of the day's last run. It returns how many
// runs changed and the models whose dismissal changed.
func finalBHDay(ctx context.Context, day int64) (int, []string, error) {
	n := 0
	var models []string
	err := model.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, models = 0, nil
		runs, err := model.ListFpBHRunsTx(tx, day, day+budgetDaySeconds)
		if err != nil || len(runs) == 0 {
			return err
		}
		def, ok, err := methodDefinitionTx(tx, runs[len(runs)-1].MethodVersion)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("fingerprint: no method version to run the final BH pass with")
		}
		relayKeys, err := relayModelKeysTx(tx)
		if err != nil {
			return err
		}
		for _, relay := range []bool{false, true} {
			family := bhFamily(runs, relayKeys, relay)
			if len(family) == 0 {
				continue
			}
			ps := make([]float64, len(family))
			for i, r := range family {
				ps[i] = r.PAudit
			}
			discoveries := judge.DailyBH(ps, def.Thresholds)
			for i, r := range family {
				state := model.FpBHStateDismissed
				if discoveries[i] {
					state = model.FpBHStateDiscovery
				}
				updated, err := model.SetFpRunBHStateTx(tx, r.Id, state)
				if err != nil {
					return err
				}
				if !updated {
					continue
				}
				n++
				if bhDismissed(r.BhState) != bhDismissed(state) && !slices.Contains(models, r.ModelKey) {
					models = append(models, r.ModelKey)
				}
			}
		}
		return nil
	})
	return n, models, err
}

// refreshStates refreshes the state of every audited model the final BH
// pass did not refresh already (dr §11 step 2): the 7-day window ages,
// baselines go stale, passive flags expire.
func (m *maintenance) refreshStates(done map[string]bool) {
	models, err := AuditedModels(m.now)
	if err != nil {
		m.fail(err)
		return
	}
	for _, am := range models {
		if m.ctx.Err() != nil {
			return
		}
		if done[am.ModelKey] {
			continue
		}
		done[am.ModelKey] = true
		if err := RefreshModelState(m.ctx, am.ModelKey, m.now); err != nil {
			m.fail(fmt.Errorf("model state of %s: %w", am.ModelKey, err))
			continue
		}
		m.summary.ModelsRefreshed++
	}
}

// sweepOrphans finalizes, as interrupted, the running runs nobody advanced
// for an hour that are past their window's grace, finalizes the runs root
// cancelled while they ran that no tick finalized within an hour (their
// finalize settles them, see model.ListUnsettledFinishedFpRuns), and
// cancels the pending e2e, confirm and channel runs whose window passed
// unstarted (dr §11 step 3). It reads heartbeat_at, never the progress
// JSON. A pending drift run has no window to miss: it waits for the
// reference task, which postpones it while the budget refuses it.
func (m *maintenance) sweepOrphans() {
	running, err := model.ListFpRunsByStatus(auditTickKinds, []string{model.FpRunStatusRunning}, 0)
	if err != nil {
		m.fail(err)
		return
	}
	grace := auditGraceSeconds(int64(m.s.AuditRequestTimeoutSeconds))
	for _, r := range running {
		if m.ctx.Err() != nil {
			return
		}
		if r.HeartbeatAt >= m.now-orphanHeartbeatSeconds || r.WindowEnd+grace >= m.now {
			continue
		}
		if err := FinalizeAuditRunStopped(m.ctx, r.Id, AuditStopInterrupted); err != nil {
			m.fail(fmt.Errorf("interrupted run %d: %w", r.Id, err))
			continue
		}
		m.summary.RunsInterrupted++
	}
	cancelled, err := model.ListFpRunsCancelledWhileRunning(auditTickKinds, 0)
	if err != nil {
		m.fail(err)
		return
	}
	for _, r := range cancelled {
		if m.ctx.Err() != nil {
			return
		}
		if r.HeartbeatAt >= m.now-orphanHeartbeatSeconds {
			continue
		}
		wrote, err := finalizeAuditRun(m.ctx, r.Id, "", false)
		if err != nil {
			m.fail(fmt.Errorf("cancelled run %d: %w", r.Id, err))
			continue
		}
		if wrote {
			m.summary.CancelledFinalized++
		}
	}
	pending, err := model.ListFpRunsByStatus([]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel},
		[]string{model.FpRunStatusPending}, 0)
	if err != nil {
		m.fail(err)
		return
	}
	for _, r := range pending {
		opts, _ := auditRunOptions(&r)
		if r.ScheduledAt <= 0 || r.ScheduledAt+auditRunWindow(&r, m.s, opts) >= m.now {
			continue
		}
		cancelled, err := model.CancelFpRun(r.Id, AuditGateMissedSchedule)
		if err != nil {
			m.fail(fmt.Errorf("missed run %d: %w", r.Id, err))
			continue
		}
		if cancelled {
			m.summary.RunsMissed++
		}
	}
}

// replayLog appends the entry of finished runs that sent probes and are
// not logged yet (dr §11 step 4), through their finalize. Before genesis no
// run can have sent a probe, so there is nothing to do.
func (m *maintenance) replayLog() {
	if ready, err := LogInitialized(); err != nil || !ready {
		m.fail(err)
		return
	}
	runs, err := model.ListUnloggedFinishedFpRuns(maintenanceListLimit)
	if err != nil {
		m.fail(err)
		return
	}
	for _, r := range runs {
		if m.ctx.Err() != nil {
			return
		}
		if err := FinalizeAuditRun(m.ctx, r.Id); err != nil {
			m.fail(fmt.Errorf("log replay of run %d: %w", r.Id, err))
			continue
		}
		m.summary.RunsLogged++
	}
}

// replayPipeline runs the post-audit pipeline of finished e2e and confirm
// runs whose monitor step never ran (dr §11 step 5): a crash between their
// finalize and the pipeline.
func (m *maintenance) replayPipeline() {
	if afterAudit == nil {
		return
	}
	runs, err := model.ListUnmonitoredFpRuns(maintenanceListLimit)
	if err != nil {
		m.fail(err)
		return
	}
	for _, r := range runs {
		if m.ctx.Err() != nil {
			return
		}
		if err := afterAudit(m.ctx, r.Id); err != nil {
			m.fail(fmt.Errorf("post-audit replay of run %d: %w", r.Id, err))
			continue
		}
		m.summary.RunsReplayed++
	}
}

// dailyDiagnosis queues the day's channel diagnoses (dr §11 step 6, §12.3);
// not on a lab instance.
func (m *maintenance) dailyDiagnosis() {
	if m.deps.E2ELabOrigin != "" {
		return
	}
	n, err := dailyChannelDiagnosis(m.ctx, m.now)
	m.fail(err)
	m.summary.ChannelDiagnoses += n
}

// notify sends a root notice and counts it.
func (m *maintenance) notify(kind, subject string, params map[string]any) {
	sent, err := NotifyRoot(kind, subject, params)
	if err != nil {
		m.fail(fmt.Errorf("%s notice: %w", kind, err))
		return
	}
	if sent {
		m.summary.Notices++
	}
}

// notices sends the time-driven root notices (dr §11 step 7).
func (m *maintenance) notices() {
	models, err := AuditedModels(m.now)
	if err != nil {
		m.fail(err)
		return
	}
	def, defErr := activeAuditMethod(model.DB)
	// bankChecked are the baseline keys whose bank was checked in this
	// pass: the targets sharing a baseline share its bank and its notice.
	bankChecked := map[string]bool{}
	for _, am := range models {
		if m.ctx.Err() != nil {
			return
		}
		baseline, data, err := SelectAuditBaseline(am.BaselineKey)
		if err != nil {
			m.fail(err)
			continue
		}
		if baseline == nil {
			continue
		}
		// baseline_aging: no passed drift check for more than 10 days.
		if age := m.now - max(baseline.VerifiedAt, baseline.CapturedAt); baseline.Status == model.FpBaselineStatusActive &&
			age > baselineAgingDays*budgetDaySeconds {
			m.notify(NoticeBaselineAging, "baseline:"+strconv.FormatInt(baseline.Id, 10),
				map[string]any{"Id": baseline.Id, "Model": am.BaselineKey, "Days": age / budgetDaySeconds})
		}
		// A target skipped for another reason leaves the bank to a later
		// target of the same baseline.
		if defErr != nil || am.Skip != "" && am.Skip != AuditGateBankLow || bankChecked[am.BaselineKey] {
			continue
		}
		rate, err := baselineAuditRate(model.DB, def, m.s, am.BaselineKey)
		if err != nil {
			m.fail(err)
			continue
		}
		levels, err := modelBankLevels(model.DB, am.BaselineKey, data, def.Suite.Bank, rate, m.now)
		if err != nil {
			m.fail(err)
			continue
		}
		bankChecked[am.BaselineKey] = true
		for _, layer := range []string{LayerKBF, LayerFC} {
			if level := levels[layer]; level.Eligible < auditBatchMinPerLayer || level.Days < bankLowDays {
				m.notify(NoticeBankLow, "bank:"+layer+":"+am.BaselineKey,
					map[string]any{"Model": am.BaselineKey, "Layer": layer, "Eligible": level.Eligible, "Days": level.Days})
			}
		}
	}
	// baseline_stale: the reminder of every baseline a drift check made
	// stale, at most weekly; it also sends a notice the drift finalize
	// could not deliver.
	stale, err := model.ListFpBaselinesInStatuses([]string{model.FpBaselineStatusStale})
	if err != nil {
		m.fail(err)
	}
	for _, b := range stale {
		if m.ctx.Err() != nil {
			return
		}
		if b.StaleReason == model.FpBaselineStaleReasonDriftReject {
			m.notify(NoticeBaselineStale, baselineSubject(b.Id),
				map[string]any{"Id": b.Id, "Model": b.ModelKey, "Source": b.SourceType, "Reason": b.StaleReason})
		}
	}
	// lineup_review_pending: LINEUP drafts waiting for the spot check.
	drafts, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusDraft, 0)
	if err != nil {
		m.fail(err)
	} else {
		count := 0
		for _, b := range drafts {
			if b.Layer == LayerLineup && b.ReviewedAt <= 0 {
				count++
			}
		}
		if count > 0 {
			m.notify(NoticeLineupReviewPending, "lineup", map[string]any{"Count": count})
		}
	}
	// budget_confirm_overdraft: confirms took the e2e pool past its cap
	// today or yesterday.
	today := BudgetDayStart(m.now)
	rows, err := model.ListFpBudgetDays(today-budgetDaySeconds, today)
	if err != nil {
		m.fail(err)
		return
	}
	caps := CurrentBudgetCaps(m.s)
	for _, row := range rows {
		if row.Pool != model.FpBudgetPoolE2E {
			continue
		}
		over := overdraft(Amount{Tokens: row.SpentTokens + row.ReservedTokens, USD: row.SpentUsd + row.ReservedUsd}, caps.E2E)
		if !over.IsZero() {
			day := BudgetDayName(row.DayStart)
			m.notify(NoticeBudgetConfirmOverdraft, "budget:"+model.FpBudgetPoolE2E+":"+day,
				map[string]any{"Pool": model.FpBudgetPoolE2E, "Day": day, "Over": budgetOverText(over)})
		}
	}
	fillerMaintenanceNotices(m)
}

// bankLevel counts the batches an audit may still draw from candidates at
// now and the days they last at rate scheduled audits a day (auditRate):
// the days their remaining uses last, but no more than the days until the
// last of them reaches its age limit. At a low rate batches retire by age
// before they are used up, so the notice warns then too; it changes no
// audit.
func bankLevel(candidates []model.FpProbeBatch, bank BankSuite, rate float64, now int64) (eligible, days int) {
	remaining := 0
	lastExpiry := now
	for _, b := range candidates {
		if !BatchEligible(b, bank.MaxUses, bank.MaxDays, now) {
			continue
		}
		eligible++
		uses, maxDays := bank.MaxUses, bank.MaxDays
		if b.MaxUses > 0 {
			uses = b.MaxUses
		}
		if b.MaxDays > 0 {
			maxDays = b.MaxDays
		}
		remaining += max(uses-b.Uses, 0)
		lastExpiry = max(lastExpiry, b.ActivatedAt+int64(max(maxDays, 1))*budgetDaySeconds)
	}
	byUses := int(math.Floor(float64(remaining) / max(rate, 1e-6)))
	return eligible, min(byUses, int((lastExpiry-now)/budgetDaySeconds))
}

// retention deletes, in bounded batches, the probe results of audit runs
// that finished more than probe_result_retention_days ago, the request rows
// of runs that finished more than run_request_retention_days ago, and the
// ledger rows older than 400 days (dr §11 step 8). Registration rows, and
// the rows of a run still waiting for its log entry, are kept.
func (m *maintenance) retention() {
	purge := func(cut int64, del func(int64, int) (int64, error)) int64 {
		var total int64
		for range retentionMaxBatches {
			if m.ctx.Err() != nil {
				break
			}
			n, err := del(cut, retentionBatch)
			total += n
			if err != nil {
				m.fail(err)
				break
			}
			if n < retentionBatch {
				break
			}
		}
		return total
	}
	m.summary.ProbeResultsDeleted = purge(m.now-int64(m.s.ProbeResultRetentionDays)*budgetDaySeconds,
		model.DeleteFpAuditProbeResultsFinishedBefore)
	m.summary.RunRequestsDeleted = purge(m.now-int64(m.s.RunRequestRetentionDays)*budgetDaySeconds,
		model.DeleteFpRunRequestsOfRunsFinishedBefore)
	n, err := model.DeleteFpBudgetDaysBefore(BudgetDayStart(m.now) - budgetDayRetentionDays*budgetDaySeconds)
	m.fail(err)
	m.summary.BudgetDaysDeleted = n
}

// settle books the finished runs left unsettled into the ledger (dr §11
// step 9, §16.5), each in a transaction of its own.
func (m *maintenance) settle() {
	ids, err := model.ListUnsettledFinishedFpRuns(maintenanceSettleLimit)
	if err != nil {
		m.fail(err)
		return
	}
	for _, id := range ids {
		if m.ctx.Err() != nil {
			return
		}
		settled := false
		err := model.DB.WithContext(m.ctx).Transaction(func(tx *gorm.DB) error {
			var err error
			settled, err = SettleRun(tx, id, m.now)
			return err
		})
		if err != nil {
			m.fail(fmt.Errorf("settle run %d: %w", id, err))
			continue
		}
		if settled {
			m.summary.RunsSettled++
		}
	}
}

// ---------------------------------------------------------------------------
// System task schedule (dr §17)
// ---------------------------------------------------------------------------

const (
	auditTaskFastInterval    = 15 * time.Second
	auditTaskE2EIdleInterval = 10 * time.Minute
	auditTaskHourly          = time.Hour
	// auditTaskDueAheadSeconds: the e2e task ticks fast while a run is due
	// this soon.
	auditTaskDueAheadSeconds = 600
	// auditTaskEnabledTTL and auditTaskDueTTL are how long the cached
	// answers of the e2e task hold.
	auditTaskEnabledTTL = 60
	auditTaskDueTTL     = 15
)

// auditTaskCache holds the cached answers of the e2e task's schedule.
var auditTaskCache struct {
	sync.Mutex
	entries map[string]auditTaskCacheEntry
}

type auditTaskCacheEntry struct {
	at    int64
	value bool
}

// cachedTaskAnswer answers query at most once per ttl seconds; a failed
// query is logged and answers false until the ttl passes.
func cachedTaskAnswer(key string, ttl, now int64, query func() (bool, error)) bool {
	auditTaskCache.Lock()
	defer auditTaskCache.Unlock()
	if e, ok := auditTaskCache.entries[key]; ok && now >= e.at && now-e.at < ttl {
		return e.value
	}
	value, err := query()
	if err != nil {
		common.SysError(common.LogText("fingerprint task schedule query %s failed: %v", key, err))
		value = false
	}
	if auditTaskCache.entries == nil {
		auditTaskCache.entries = map[string]auditTaskCacheEntry{}
	}
	auditTaskCache.entries[key] = auditTaskCacheEntry{at: now, value: value}
	return value
}

// resetAuditTaskCache drops the cached answers.
func resetAuditTaskCache() {
	auditTaskCache.Lock()
	auditTaskCache.entries = nil
	auditTaskCache.Unlock()
}

// AuditTaskEnabled is Enabled() of the runner's system task of taskType
// (dr §17): every one needs the feature on; the e2e audit task also needs
// an enabled audit target or an active e2e run (cached for a minute), the
// confirm and channel diagnosis tasks an active run of their kind.
func AuditTaskEnabled(taskType string) bool {
	if !operation_setting.GetFingerprintSetting().Enabled {
		return false
	}
	now := CurrentDeps().Now().Unix()
	active := func(kind string) bool {
		on, err := model.HasActiveFpRuns([]string{kind})
		if err != nil {
			common.SysError(common.LogText("fingerprint task schedule query %s failed: %v", taskType, err))
		}
		return on
	}
	switch taskType {
	case model.SystemTaskTypeFingerprintE2E:
		return cachedTaskAnswer("enabled:e2e", auditTaskEnabledTTL, now, func() (bool, error) {
			targets, err := model.ListFpAuditTargets(true)
			if err != nil || len(targets) > 0 {
				return len(targets) > 0, err
			}
			return model.HasActiveFpRuns([]string{model.FpRunKindE2E})
		})
	case model.SystemTaskTypeFingerprintConfirm:
		return active(model.FpRunKindConfirm)
	case model.SystemTaskTypeFingerprintChannelDiag:
		return active(model.FpRunKindChannel)
	case model.SystemTaskTypeFingerprintReference, model.SystemTaskTypeFingerprintMaintenance:
		return true
	}
	return false
}

// AuditTaskInterval is Interval() of the runner's system task of taskType
// (dr §17): the e2e audit task ticks every 15 s while an e2e run is running
// or due within 10 minutes (cached for 15 s) and every 10 minutes
// otherwise; the confirm and channel diagnosis tasks every 15 s; the
// reference task every 15 s while a drift run is running or due (a manual
// check starts within a minute; cached for 15 s) and hourly otherwise; the
// maintenance task hourly.
func AuditTaskInterval(taskType string) time.Duration {
	now := CurrentDeps().Now().Unix()
	switch taskType {
	case model.SystemTaskTypeFingerprintE2E:
		if cachedTaskAnswer("due:e2e", auditTaskDueTTL, now, func() (bool, error) {
			return model.HasDueFpRuns([]string{model.FpRunKindE2E}, now+auditTaskDueAheadSeconds)
		}) {
			return auditTaskFastInterval
		}
		return auditTaskE2EIdleInterval
	case model.SystemTaskTypeFingerprintConfirm, model.SystemTaskTypeFingerprintChannelDiag:
		return auditTaskFastInterval
	case model.SystemTaskTypeFingerprintReference:
		if cachedTaskAnswer("due:drift", auditTaskDueTTL, now, func() (bool, error) {
			return model.HasDueFpRuns([]string{model.FpRunKindDrift}, now)
		}) {
			return auditTaskFastInterval
		}
		return auditTaskHourly
	}
	return auditTaskHourly
}
