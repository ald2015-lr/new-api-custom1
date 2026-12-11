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
	mrand "math/rand/v2"
	"slices"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// Channel diagnosis (dr §12): after a finding, daily or on request, the
// model's channels are probed one by one through their relay adaptor with
// the items its trigger run already exposed, so their answers can be
// compared on the same items. A channel run is judged and logged like an
// audit, with the channel's anonymous label, and never enters the model's
// state.

const (
	// channelDiagWindowSeconds is the send window of a channel run.
	channelDiagWindowSeconds int64 = 20 * 60
	// channelDiagDelaySeconds bounds the uniform delay of a queued channel
	// run's start.
	channelDiagDelaySeconds int64 = 10 * 60
)

// channelDiagTriggers are the triggers of a channel diagnosis.
var channelDiagTriggers = []string{model.FpTriggerReject, model.FpTriggerPending, model.FpTriggerInconsistent, model.FpTriggerDaily,
	model.FpTriggerManual, model.FpTriggerPassive}

// Console messages of the channel diagnosis.
var (
	ErrChannelDiagOnLabInstance = common.NewMessage("Channel diagnosis does not run on a lab instance")
	errNoChannelToDiagnose      = "No channel can be diagnosed for model {{model}}"
	errAuditTargetNotFound      = "Audit target {{id}} was not found"
)

// ChannelDiagRequest asks for the diagnosis of a model's channels.
type ChannelDiagRequest struct {
	ModelKey string
	// Trigger is reject, pending, inconsistent, daily, manual or passive.
	Trigger string
	// TriggerRunID is the e2e or confirm run whose KBF and FC batches the
	// diagnosis reuses; 0 takes the model's latest decided e2e run.
	TriggerRunID int64
	// ChannelIDs optionally names the channels (manual, passive); each must
	// be a candidate.
	ChannelIDs []int
}

// EnqueueChannelDiagnosis queues one pending channel run per channel to
// diagnose (dr §12.1) and returns their ids. It locks the model's status row
// first, so callers on different nodes never queue a channel twice. The
// candidates are the channels Deps.ChannelCandidates lists for the model's
// audit target, by priority and weight (descending), then id. A channel
// with a pending or running channel run of the model, or one already
// diagnosed for the same trigger run, is skipped; at most
// channel_diag_max_channels channels are diagnosed per trigger run (those
// an earlier request queued count, unless their run was cancelled before
// it started), and 0 turns the diagnosis off. Each
// run reuses the trigger run's KBF and FC batches and starts within 10
// minutes. A daily request queues channel_diag_daily_per_model channels,
// those diagnosed longest ago first, once per model and UTC day, and only
// while every reused batch is active or retired. It refuses on a lab
// instance; a manual request that queues nothing is refused with "No
// channel can be diagnosed for model {{model}}".
func EnqueueChannelDiagnosis(req ChannelDiagRequest) ([]int64, error) {
	return queueChannelRuns(req, CurrentDeps().Now().Unix())
}

// queueChannelDiagnosis is the seam the post-audit pipeline calls after a
// finding: silent where no diagnosis can run.
func queueChannelDiagnosis(modelKey, trigger string, triggerRunID int64) error {
	deps := CurrentDeps()
	if deps.E2ELabOrigin != "" || deps.ChannelCandidates == nil || operation_setting.GetFingerprintSetting().ChannelDiagMaxChannels <= 0 {
		return nil
	}
	_, err := EnqueueChannelDiagnosis(ChannelDiagRequest{ModelKey: modelKey, Trigger: trigger, TriggerRunID: triggerRunID})
	return err
}

// DailyChannelDiagnosis queues the daily diagnoses of the UTC day of now
// (dr §11 step 6, §12.3) for every audited model with a fresh baseline, and
// returns how many runs it queued. The maintenance task calls it hourly;
// each model gets its diagnoses once per day, or once per window when it is
// audited every N days (queueChannelRuns). Nothing runs on a lab instance
// or while the diagnosis is not configured or off.
func DailyChannelDiagnosis(ctx context.Context, now int64) (int, error) {
	deps := CurrentDeps()
	s := operation_setting.GetFingerprintSetting()
	if deps.E2ELabOrigin != "" || deps.ChannelCandidates == nil || s.ChannelDiagMaxChannels <= 0 || s.ChannelDiagDailyPerModel <= 0 {
		return 0, nil
	}
	models, err := AuditedModels(now)
	if err != nil {
		return 0, err
	}
	queued := 0
	var errs []error
	for _, m := range models {
		if err := ctx.Err(); err != nil {
			return queued, err
		}
		if m.BaselineID == 0 || m.BaselineStale || m.Skip == AuditGateMethodIncompatible || m.Skip == AuditGateNameInvalidForProtocol {
			continue
		}
		ids, err := queueChannelRuns(ChannelDiagRequest{ModelKey: m.ModelKey, Trigger: model.FpTriggerDaily}, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("model %s: %w", m.ModelKey, err))
			continue
		}
		queued += len(ids)
	}
	return queued, errors.Join(errs...)
}

// queueChannelRuns is EnqueueChannelDiagnosis at now.
func queueChannelRuns(req ChannelDiagRequest, now int64) ([]int64, error) {
	deps := CurrentDeps()
	if deps.E2ELabOrigin != "" {
		return nil, ErrChannelDiagOnLabInstance
	}
	if req.ModelKey == "" || !slices.Contains(channelDiagTriggers, req.Trigger) || req.TriggerRunID < 0 {
		return nil, fmt.Errorf("fingerprint: invalid channel diagnosis request (model %q, trigger %q)", req.ModelKey, req.Trigger)
	}
	manual := req.Trigger == model.FpTriggerManual
	none := func() ([]int64, error) {
		if manual {
			return nil, common.NewMessage(errNoChannelToDiagnose, map[string]any{"model": req.ModelKey})
		}
		return nil, nil
	}
	s := operation_setting.GetFingerprintSetting()
	if s.ChannelDiagMaxChannels <= 0 || deps.ChannelCandidates == nil {
		return none()
	}
	target, err := model.GetFpAuditTargetByModel(req.ModelKey)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return none()
	}
	// The candidates are read before the transaction: the lister reads the
	// abilities and groups of the main database on its own.
	listed, err := deps.ChannelCandidates(auditGroup(target), cmp.Or(target.PublicName, target.ModelKey))
	if err != nil {
		return nil, err
	}
	candidates := orderChannelCandidates(listed)
	if len(req.ChannelIDs) > 0 {
		var named []ChannelCandidate
		for _, id := range req.ChannelIDs {
			i := slices.IndexFunc(candidates, func(c ChannelCandidate) bool { return c.ID == id })
			if i < 0 {
				return nil, common.NewMessage("Invalid parameters")
			}
			if !slices.ContainsFunc(named, func(c ChannelCandidate) bool { return c.ID == id }) {
				named = append(named, candidates[i])
			}
		}
		candidates = orderChannelCandidates(named)
	}
	if len(candidates) == 0 {
		return none()
	}

	limit := s.ChannelDiagMaxChannels
	daily := req.Trigger == model.FpTriggerDaily
	// The daily diagnosis runs once per UTC day, or once per window of a
	// target audited every N days, on the window's keyed day "diag" or the
	// first day after it that queues one.
	window := AuditWindow{Days: 1, Start: BudgetDayStart(now)}
	if daily {
		limit = min(limit, s.ChannelDiagDailyPerModel)
		def, err := activeAuditMethod(model.DB)
		if err != nil && !errors.Is(err, ErrAuditIncompatible) {
			return nil, err
		}
		if n := auditIntervalDays(def, s, target); n >= 2 {
			key, err := DataSubkey(auditIntervalKeyLabel)
			if err != nil {
				return nil, err
			}
			if window = auditWindowOf(key, target.Id, n, window.Start, windowLabelDiagnosis); window.Day < window.Keyed {
				return none()
			}
		}
	}
	r := newSecretRand()
	var ids []int64
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		ids = nil
		if _, err := model.LockFpModelStatus(tx, req.ModelKey, model.FpPathE2E); err != nil {
			return err
		}
		if daily {
			n, err := model.CountFpRunsCreatedBetweenTx(tx, model.FpRunKindChannel, req.ModelKey, model.FpTriggerDaily, window.Start, window.End())
			if err != nil || n > 0 {
				return err
			}
		}
		trigger, batchIDs, err := channelTriggerBatches(tx, req, daily)
		if err != nil || trigger == nil {
			return err
		}
		ref := confirmTriggerRefPrefix + strconv.FormatInt(trigger.Id, 10)
		skip, diagnosed, err := channelsToSkip(tx, req.ModelKey, ref)
		if err != nil {
			return err
		}
		// The cap holds per trigger run: channels already diagnosed for it
		// count, so two requests for one finding queue at most the cap.
		room := max(min(limit, s.ChannelDiagMaxChannels-diagnosed), 0)
		pick := slices.DeleteFunc(slices.Clone(candidates), func(c ChannelCandidate) bool { return skip[c.ID] })
		if daily {
			if pick, err = oldestDiagnosedFirst(tx, req.ModelKey, pick); err != nil {
				return err
			}
		}
		batchText, err := common.Marshal(batchIDs)
		if err != nil {
			return err
		}
		for _, c := range pick[:min(room, len(pick))] {
			run := &model.FpRun{Kind: model.FpRunKindChannel, Path: model.FpPathChannel, ModelKey: req.ModelKey, AuditTargetId: target.Id,
				ChannelId: c.ID, Status: model.FpRunStatusPending, TriggerKind: req.Trigger, TriggerRef: ref, BatchIds: model.LongText(batchText),
				BudgetLine: model.FpBudgetLineChannelDiag, ScheduledAt: now + r.Int64N(channelDiagDelaySeconds+1), CreatedAt: now,
				LogIndex: model.FpLogIndexNone}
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
	if len(ids) == 0 {
		return none()
	}
	return ids, nil
}

// orderChannelCandidates is the candidates without repeats, by priority
// and weight (descending), then id.
func orderChannelCandidates(candidates []ChannelCandidate) []ChannelCandidate {
	ordered := slices.Clone(candidates)
	slices.SortStableFunc(ordered, func(a, b ChannelCandidate) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(b.Weight, a.Weight), cmp.Compare(a.ID, b.ID))
	})
	return slices.CompactFunc(ordered, func(a, b ChannelCandidate) bool { return a.ID == b.ID })
}

// channelTriggerBatches is the run a diagnosis reuses and its KBF and FC
// batch ids, read with tx: the request's e2e or confirm run of the model,
// else the model's latest decided e2e run. It returns a nil run when there
// is none or it has no such batch, and for a daily request when a reused
// batch is neither active nor retired.
func channelTriggerBatches(tx *gorm.DB, req ChannelDiagRequest, daily bool) (*model.FpRun, []string, error) {
	var trigger *model.FpRun
	var err error
	if req.TriggerRunID > 0 {
		trigger, err = model.GetFpRunTx(tx, req.TriggerRunID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if trigger.ModelKey != req.ModelKey || trigger.Kind != model.FpRunKindE2E && trigger.Kind != model.FpRunKindConfirm {
			return nil, nil, fmt.Errorf("fingerprint: run %d is not an audit of model %s", trigger.Id, req.ModelKey)
		}
	} else if trigger, err = model.GetLatestDecidedFpRunTx(tx, req.ModelKey, model.FpRunKindE2E); err != nil || trigger == nil {
		return nil, nil, err
	}
	ids, err := runBatchIDs(trigger)
	if err != nil {
		return nil, nil, err
	}
	batches, err := model.GetFpProbeBatchesTx(tx, ids)
	if err != nil {
		return nil, nil, err
	}
	var reused []string
	for _, id := range ids {
		b, ok := batches[id]
		if !ok || b.Layer != LayerKBF && b.Layer != LayerFC {
			continue
		}
		if daily && b.Status != model.FpBatchStatusActive && b.Status != model.FpBatchStatusRetired {
			return nil, nil, nil
		}
		reused = append(reused, id)
	}
	if len(reused) == 0 {
		return nil, nil, nil
	}
	return trigger, reused, nil
}

// channelsToSkip are the channels with a pending or running channel run of
// the model and those already diagnosed for the trigger reference ref (a
// run cancelled before it started, for example refused by the budget,
// diagnosed nothing); diagnosed counts the latter.
func channelsToSkip(tx *gorm.DB, modelKey, ref string) (skip map[int]bool, diagnosed int, err error) {
	skip = map[int]bool{}
	active, err := model.ListActiveFpRunsOfModelTx(tx, modelKey, []string{model.FpRunKindChannel})
	if err != nil {
		return nil, 0, err
	}
	for _, r := range active {
		skip[r.ChannelId] = true
	}
	ids, err := model.ListFpChannelIDsByTriggerRefTx(tx, modelKey, ref)
	if err != nil {
		return nil, 0, err
	}
	for _, id := range ids {
		skip[id] = true
	}
	return skip, len(ids), nil
}

// oldestDiagnosedFirst orders the candidates for the daily round robin:
// never diagnosed first, then by their last diagnosis, ties in candidate
// order. A run cancelled before it started is no diagnosis.
func oldestDiagnosedFirst(tx *gorm.DB, modelKey string, candidates []ChannelCandidate) ([]ChannelCandidate, error) {
	latest, err := model.ListLatestFpChannelRunsTx(tx, modelKey, true, false)
	if err != nil {
		return nil, err
	}
	last := map[int]int64{}
	for _, r := range latest {
		last[r.ChannelId] = r.CreatedAt
	}
	ordered := slices.Clone(candidates)
	slices.SortStableFunc(ordered, func(a, b ChannelCandidate) int { return cmp.Compare(last[a.ID], last[b.ID]) })
	return ordered, nil
}

// ---------------------------------------------------------------------------
// Start (dr §12.2)
// ---------------------------------------------------------------------------

// StartChannelRun starts a pending channel run at now (dr §12.2), in one
// transaction that locks the model's status row first: it claims the run,
// passes the gates (feature, lab instance, method, baseline freshness and
// compatibility, target, log gate 0, a priced reference under USD caps),
// re-reads the reused batches under
// lock (active or retired and committed; a revealed batch's layer is
// skipped batch_revealed, any other no_fresh_batch, and a run without a KBF
// or FC layer left is refused no_fresh_batches), plans one L1 round, the
// KBF items and the FC questions on a 20-minute window, admits the run to
// the e2e pool after the day's pending scheduled audits, and writes the
// plan. No batch use is counted: the items were already exposed on the
// end-to-end path. A refusal cancels the run with its reason.
func StartChannelRun(ctx context.Context, runID, now int64) (StartOutcome, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return StartOutcome{}, err
	}
	if run.Status != model.FpRunStatusPending {
		return StartOutcome{Lost: true}, nil
	}
	if run.Kind != model.FpRunKindChannel {
		return StartOutcome{}, fmt.Errorf("fingerprint: run %d of kind %s is not a channel diagnosis", run.Id, run.Kind)
	}
	if err := ctx.Err(); err != nil {
		return StartOutcome{}, err
	}
	if run.ScheduledAt > 0 && run.ScheduledAt < now-channelDiagWindowSeconds {
		return cancelAtStart(run, &startRefusal{reason: AuditGateMissedSchedule})
	}
	key, err := runBaselineKey(model.DB, run)
	if err != nil {
		return StartOutcome{}, err
	}
	prep, err := prepareStart(key)
	if err != nil {
		return startFailure(run, err)
	}
	ahead, err := scheduledAuditsAhead(now)
	if err != nil {
		return StartOutcome{}, err
	}
	start := &channelStart{run: run, s: operation_setting.GetFingerprintSetting(), deps: CurrentDeps(), now: now, prep: prep, ahead: ahead,
		rand: newSecretRand(), skipped: map[string]string{}}
	var out StartOutcome
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		start.tx = tx
		if _, err := model.LockFpModelStatus(tx, run.ModelKey, model.FpPathE2E); err != nil {
			return err
		}
		current, err := model.GetFpRunTx(tx, run.Id)
		if err != nil {
			return err
		}
		if current.Status != model.FpRunStatusPending {
			out.Lost = true
			return nil
		}
		claimed, err := model.ClaimPendingFpRun(tx, current.Id, now)
		if err != nil {
			return err
		}
		if !claimed {
			out.Lost = true
			return nil
		}
		current.Status, current.StartedAt, current.HeartbeatAt = model.FpRunStatusRunning, now, now
		start.run = current
		return start.begin()
	})
	var refusal *startRefusal
	if errors.As(err, &refusal) {
		return cancelAtStart(run, refusal)
	}
	if err != nil {
		return startFailure(run, err)
	}
	if out.Lost {
		return out, nil
	}
	out.Started, out.Skipped, out.Admission = true, start.skipped, start.admission
	return out, nil
}

// scheduledAuditsAhead is the expected audited-side cost of the scheduled
// e2e audits still pending for the budget day of now (dr §16.3): a channel
// diagnosis is admitted only while they still fit after it. Each run is
// priced at the baseline of its target (the run's model key when the
// target is gone).
func scheduledAuditsAhead(now int64) (Amount, error) {
	def, err := activeAuditMethod(model.DB)
	if errors.Is(err, ErrAuditIncompatible) {
		return Amount{}, nil
	}
	if err != nil {
		return Amount{}, err
	}
	end := BudgetDayStart(now) + budgetDaySeconds
	pending, err := model.ListFpRunsByStatus([]string{model.FpRunKindE2E}, []string{model.FpRunStatusPending}, 0)
	if err != nil {
		return Amount{}, err
	}
	targets, err := model.ListFpAuditTargets(false)
	if err != nil {
		return Amount{}, err
	}
	baselineKeys := make(map[int64]string, len(targets))
	for i := range targets {
		baselineKeys[targets[i].Id] = targets[i].BaselineKey()
	}
	costs := map[string]Amount{}
	var total Amount
	for _, r := range pending {
		if r.TriggerKind != model.FpTriggerScheduled || r.ScheduledAt >= end {
			continue
		}
		key := cmp.Or(baselineKeys[r.AuditTargetId], r.ModelKey)
		cost, ok := costs[key]
		if !ok {
			if cost, _, err = auditExpectedCost(def, key); err != nil {
				return Amount{}, err
			}
			costs[key] = cost
		}
		total = total.Add(cost)
	}
	return total, nil
}

// channelStart is one channel run's start transaction.
type channelStart struct {
	tx    *gorm.DB
	run   *model.FpRun
	s     *operation_setting.FingerprintSetting
	deps  Deps
	now   int64
	prep  auditStartPrep
	ahead Amount
	rand  *mrand.Rand

	def      MethodDefinition
	baseline *model.FpBaseline
	data     BaselineData
	target   *model.FpAuditTarget
	// baselineKey is the model key whose baseline and batches the run uses
	// (baselineKeyOf its target).
	baselineKey string
	batches     map[string]*model.FpProbeBatch
	contents    map[string]BatchContent
	skipped     map[string]string

	admission Admission
}

// begin runs the gates and writes the plan of the claimed run.
func (c *channelStart) begin() error {
	run := c.run
	if !c.s.Enabled {
		return refuse(AuditGateDisabled)
	}
	if c.deps.E2ELabOrigin != "" {
		return refuse(AuditGateLabInstance)
	}
	var err error
	if c.def, err = activeAuditMethod(c.tx); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible)
		}
		return err
	}
	// The target is loaded first because it names the baseline key; its
	// refusal keeps its place in the gate order.
	if run.AuditTargetId > 0 {
		c.target, err = model.GetFpAuditTargetTx(c.tx, run.AuditTargetId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	c.baselineKey = baselineKeyOf(c.target, run.ModelKey)
	if c.baseline, c.data, err = selectAuditBaseline(c.tx, c.baselineKey); err != nil {
		return err
	}
	if c.baseline == nil {
		return refuse(AuditGateNoBaseline)
	}
	if c.baseline.Id != c.prep.baselineID {
		return errStartRaced
	}
	if !baselineFresh(c.baseline, c.now, c.def.Thresholds) {
		return refuse(AuditGateBaselineStale)
	}
	if err := auditCompatible(c.tx, c.def, c.data); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible)
		}
		return err
	}
	l1Strings := (&auditStart{def: c.def, data: c.data}).l1Strings()
	if c.def.Suite.Audit.ChannelDiag.L1Rounds > 0 && len(l1Strings) < c.def.Suite.Audit.L1.StringsPerRound {
		return refuse(AuditGateMethodIncompatible)
	}
	if c.target == nil || !c.target.Enabled || c.target.ModelKey != run.ModelKey {
		return refuse(AuditGateTargetDisabled)
	}
	if nameInvalidForProtocol(c.target, c.data) {
		return refuse(AuditGateNameInvalidForProtocol)
	}
	if _, err := AuditLogRefs(c.tx, c.def.Version, c.baseline.Id, nil); err != nil {
		if errors.Is(err, ErrAuditNotLoggable) {
			return refuse(AuditGateLogNotReady)
		}
		return err
	}
	if referenceUnpriced(c.s, c.prep.price) {
		return refuse(AuditGateReferenceUnpriced, referenceUnpricedNotice(c.baseline.ReferenceId, c.baselineKey))
	}
	if err := c.lockBatches(); err != nil {
		return err
	}
	return c.plan(l1Strings)
}

// lockBatches re-reads the run's reused batches under lock (dr §12.2): a
// batch the baseline lists that is active or retired and committed is
// used, a revealed one skips its layer batch_revealed and any other
// no_fresh_batch. With neither a KBF nor an FC batch left the run is
// refused no_fresh_batches.
func (c *channelStart) lockBatches() error {
	c.batches, c.contents = map[string]*model.FpProbeBatch{}, map[string]BatchContent{}
	ids, err := runBatchIDs(c.run)
	if err != nil {
		return err
	}
	listed := map[string][]string{}
	if c.data.KBF != nil {
		listed[LayerKBF] = c.data.KBF.BatchIDs
	}
	if c.data.FC != nil {
		listed[LayerFC] = c.data.FC.BatchIDs
	}
	for _, id := range ids {
		batch, err := model.LockFpProbeBatch(c.tx, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		layer := batch.Layer
		if layer != LayerKBF && layer != LayerFC || c.batches[layer] != nil {
			continue
		}
		usable := (batch.Status == model.FpBatchStatusActive || batch.Status == model.FpBatchStatusRetired) && batch.CommitLogIndex >= 0 &&
			batch.ModelKey == c.baselineKey && slices.Contains(listed[layer], id)
		switch {
		case batch.Status == model.FpBatchStatusRevealed:
			c.skipped[layer] = AuditSkipBatchRevealed
		case !usable:
			c.skipped[layer] = AuditSkipNoFreshBatch
		default:
			content, err := OpenBatch(batch)
			if err != nil {
				return err
			}
			c.batches[layer], c.contents[layer] = batch, content
			delete(c.skipped, layer)
		}
	}
	for _, layer := range []string{LayerKBF, LayerFC} {
		if _, used := c.batches[layer]; !used && c.skipped[layer] == "" {
			c.skipped[layer] = AuditSkipNoFreshBatch
		}
	}
	if len(c.batches) == 0 {
		return refuse(AuditGateNoFreshBatches)
	}
	return nil
}

// plan plans the run (AuditChannelDiagRule), admits it to the budget, fixes
// the seed and writes the run.
func (c *channelStart) plan(l1Strings []string) error {
	run, suite := c.run, *c.def.Suite.Audit
	rule := suite.ChannelDiag
	in := PlanInput{Kind: run.Kind, Start: c.now, Window: channelDiagWindowSeconds, StreamShare: suite.Schedule.StreamShare}
	if rule.L1Rounds > 0 {
		in.L1Strings, in.L1Rounds = l1Strings, rule.L1Rounds
	}
	if content, ok := c.contents[LayerKBF]; ok {
		items, err := content.KBFItems()
		if err != nil {
			return err
		}
		for _, item := range items {
			in.KBFItems = append(in.KBFItems, item.ID)
		}
		in.KBFRounds = max(rule.KBFRounds, 1)
	}
	if content, ok := c.contents[LayerFC]; ok {
		questions, err := content.FCQuestions()
		if err != nil {
			return err
		}
		for _, q := range questions {
			in.FCQuestions = append(in.FCQuestions, q.ID)
		}
		in.FCSamples = max(rule.FCSamples, 1)
	}
	rows, err := BuildAuditPlan(in, suite, c.rand)
	if err != nil {
		return err
	}
	var est RunEstimate
	est.Expected, est.Worst, _, _ = EstimateRun(rows, c.prep.profile, c.data.Profile.Limits, c.def.Suite.Lineup.References, c.prep.price)
	est.Ahead = c.ahead
	run.BudgetLine = model.FpBudgetLineChannelDiag
	if c.admission, err = AdmitRun(c.tx, run, est); err != nil {
		return err
	}
	if !c.admission.Admitted {
		return refuse(AuditGateBudget)
	}
	for i := range rows {
		rows[i].RunId = run.Id
	}
	if err := model.InsertFpRunRequests(c.tx, rows); err != nil {
		return err
	}
	planHash, err := AuditPlanHash(rows, c.now)
	if err != nil {
		return err
	}
	var batchIDs, roots []string
	for _, layer := range []string{LayerKBF, LayerFC} {
		if b, ok := c.batches[layer]; ok {
			batchIDs, roots = append(batchIDs, b.BatchId), append(roots, b.MerkleRoot)
		}
	}
	seed := FormatAuditSeed(AuditSeed(run.Id, roots, c.now))
	spec := AuditedSpec(c.data, c.target)
	record := AuditRecord{
		Version: AuditRecordVersionV1, Seed: seed, PlanHash: planHash, WindowStart: c.now, WindowEnd: c.now + channelDiagWindowSeconds,
		Protocol: spec.Protocol, Modes: AuditModes{L1: suite.L1.Evidence, Lineup: suite.Lineup.Evidence, L0: suite.L0.Evidence},
		Requests: AuditRequestStats{Planned: len(rows)},
		Budget:   &AuditBudget{Reserved: c.admission.Reserved, RefReserved: c.admission.RefReserved},
	}
	if len(c.skipped) > 0 {
		record.Skipped = c.skipped
	}
	recordText, err := common.Marshal(record)
	if err != nil {
		return err
	}
	batchText, err := common.Marshal(batchIDs)
	if err != nil {
		return err
	}
	progressText, err := common.Marshal(map[string]any{"planned": len(rows)})
	if err != nil {
		return err
	}
	return model.UpdateFpRunTx(c.tx, run.Id, map[string]any{
		"window_end":     c.now + channelDiagWindowSeconds,
		"seed":           seed,
		"plan_hash":      planHash,
		"batch_ids":      string(batchText),
		"baseline_id":    c.baseline.Id,
		"reference_id":   c.baseline.ReferenceId,
		"method_version": c.def.Version,
		"progress":       string(progressText),
		"layer_results":  string(recordText),
	})
}

// ---------------------------------------------------------------------------
// Results (dr §12.3)
// ---------------------------------------------------------------------------

// channelIncidentAction prepares, in the finalize transaction of a channel
// run that ended REJECT, the incident action of the model's open incident
// (dr §12.3): it locks the incident, after the budget rows, and labels the
// channel. The returned write-back, called once the run's audit entry is
// appended, adds the action to the incident and appends its incident entry
// with the label and the run's entry index, never the channel id. Without
// an open incident it returns nil. A label that cannot be made fails the
// finalize.
func channelIncidentAction(tx *gorm.DB, run *model.FpRun, now int64) (func(tx *gorm.DB, e AppendedEntry) error, error) {
	latest, err := model.GetLatestFpIncidentTx(tx, run.ModelKey, false)
	if err != nil || latest == nil || latest.ResolvedAt != 0 {
		return nil, err
	}
	inc, err := model.LockFpIncident(tx, latest.Id)
	if err != nil {
		return nil, err
	}
	if inc.ResolvedAt != 0 {
		return nil, nil
	}
	label, err := ChannelLabel(tx, run.ChannelId)
	if err != nil {
		return nil, err
	}
	return func(tx *gorm.DB, e AppendedEntry) error {
		action := map[string]any{"at": now, "kind": IncidentEventAction, "action": IncidentActionChannelDiagnosis, "run_id": run.Id,
			"channel_label": label, "result": run.Result}
		if err := model.AppendFpIncidentActionTx(tx, inc.Id, action); err != nil {
			return err
		}
		return appendIncidentEntry(tx, inc, IncidentBody{IncidentID: inc.Id, Model: run.ModelKey, Event: IncidentEventAction, At: now,
			Action: IncidentActionChannelDiagnosis, ChannelLabel: label, AuditLogIndex: e.Index, Result: run.Result})
	}, nil
}

// notifyChannelReject sends the channel_reject notice of a channel run that
// ended REJECT, after its finalize committed; a failure is logged.
func notifyChannelReject(runID int64) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		common.SysError(common.LogText("fingerprint channel run %d could not be read for its notice: %v", runID, err))
		return
	}
	if run.Result != judge.ResultReject {
		return
	}
	subject := "channel:" + strconv.Itoa(run.ChannelId) + ":" + run.ModelKey
	params := map[string]any{"Model": run.ModelKey, "Channel": run.ChannelId, "Run": run.Id}
	if _, err := NotifyRoot(NoticeChannelReject, subject, params); err != nil {
		common.SysError(common.LogText("fingerprint channel_reject notice of run %d could not be sent: %v", run.Id, err))
	}
}

// ChannelDiagnosis is one channel run of a model as the admin views list
// it (dr §12.3): the latest of each channel (ListChannelDiagnoses), or the
// runs an audit queued (ListChannelRunsOfTrigger). It is root-only: it
// names the channel.
type ChannelDiagnosis struct {
	ChannelID      int               `json:"channel_id"`
	ChannelName    string            `json:"channel_name"`
	RunID          int64             `json:"run_id"`
	Trigger        string            `json:"trigger"`
	Status         string            `json:"status"`
	Result         string            `json:"result"`
	DecisionReason string            `json:"decision_reason"`
	PAudit         *float64          `json:"p_audit"`
	KBFP           *float64          `json:"kbf_p"`
	FCP            *float64          `json:"fc_p"`
	L1Outcome      string            `json:"l1_outcome,omitempty"`
	PurityFlags    []string          `json:"purity_flags"`
	Skipped        map[string]string `json:"skipped,omitempty"`
	ScheduledAt    int64             `json:"scheduled_at"`
	FinishedAt     int64             `json:"finished_at"`
}

// ListChannelDiagnoses lists the latest channel run of each channel of the
// audit target's model, by channel id (dr §12.3): its result, layer
// p-values (null for an invalid layer), L1 outcome and purity flags. An
// unknown target is refused with "Audit target {{id}} was not found".
func ListChannelDiagnoses(targetID int64) ([]ChannelDiagnosis, error) {
	target, err := model.GetFpAuditTarget(targetID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage(errAuditTargetNotFound, map[string]any{"id": targetID})
	}
	if err != nil {
		return nil, err
	}
	runs, err := model.ListLatestFpChannelRunsTx(model.DB, target.ModelKey, false, true)
	if err != nil {
		return nil, err
	}
	out := make([]ChannelDiagnosis, 0, len(runs))
	for _, run := range runs {
		out = append(out, channelDiagnosisOf(run))
	}
	return out, nil
}

// ListChannelRunsOfTrigger lists the channel runs that the e2e or confirm
// run queued (trigger_ref fp_runs:<id>, of the run's model), by id, as
// ListChannelDiagnoses shows a channel's latest run. It is root-only: it
// names the channels.
func ListChannelRunsOfTrigger(run *model.FpRun) ([]ChannelDiagnosis, error) {
	runs, err := model.ListFpChannelRunsByTriggerRefTx(model.DB, run.ModelKey, confirmTriggerRefPrefix+strconv.FormatInt(run.Id, 10))
	if err != nil {
		return nil, err
	}
	out := make([]ChannelDiagnosis, 0, len(runs))
	for _, r := range runs {
		out = append(out, channelDiagnosisOf(r))
	}
	return out, nil
}

// channelDiagnosisOf is the admin view of channel run run (its layer
// results loaded): the channel's name, the result, the layer p-values
// (null for an invalid layer), L1 outcome, skipped layers and purity flags.
func channelDiagnosisOf(run model.FpRun) ChannelDiagnosis {
	d := ChannelDiagnosis{ChannelID: run.ChannelId, RunID: run.Id, Trigger: run.TriggerKind, Status: run.Status, Result: run.Result,
		DecisionReason: run.DecisionReason, PurityFlags: []string{}, ScheduledAt: run.ScheduledAt, FinishedAt: run.FinishedAt}
	if channel, err := model.GetChannelById(run.ChannelId, false); err == nil {
		d.ChannelName = channel.Name
	}
	if run.ValidLayers > 0 {
		p := run.PAudit
		d.PAudit = &p
	}
	var record AuditRecord
	if run.LayerResults != "" && common.UnmarshalJsonStr(string(run.LayerResults), &record) == nil {
		if record.KBF != nil && !record.KBF.Result.Inconclusive {
			p := record.KBF.Result.P
			d.KBFP = &p
		}
		if record.FC != nil && !record.FC.Result.Inconclusive {
			p := record.FC.Result.P
			d.FCP = &p
		}
		if record.L1 != nil {
			d.L1Outcome = string(record.L1.Result.Outcome)
		}
		d.Skipped = record.Skipped
	}
	var flags []RunPurityFlag
	if run.PurityFlags != "" && common.UnmarshalJsonStr(run.PurityFlags, &flags) == nil {
		for _, f := range flags {
			d.PurityFlags = append(d.PurityFlags, f.Name)
		}
	}
	return d
}
