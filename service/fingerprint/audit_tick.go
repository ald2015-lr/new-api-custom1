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
	mrand "math/rand/v2"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The tick engine (dr §6.6): one tick of one run kind starts the due
// pending runs, advances the running ones slot by slot and finalizes those
// that are complete. Every slot is claimed in the database before its
// request is sent and charged in one transaction after it, so a crash or a
// lost lease loses nothing but in-flight answers; the next tick charges
// such a slot its worst case and plans it again.

const (
	// auditTickMaxDuration is how long one tick picks slots; in-flight
	// requests are then waited for, bounded by their own deadlines.
	auditTickMaxDuration = 5 * time.Minute
	// auditTouchSeconds is the least time between two heartbeats of a run.
	auditTouchSeconds = 30
	// auditDueAheadSeconds is how far ahead a tick lists due slots, and
	// auditDueListLimit how many it lists at once.
	auditDueAheadSeconds = 60
	auditDueListLimit    = 500
	// A slot more than auditLateSlotSeconds late is moved to a uniform time
	// in the next auditRetimeSeconds, so a gap never becomes a burst.
	auditLateSlotSeconds = 30
	auditRetimeSeconds   = 60
	// auditFinalizeMaxFailures consecutive finalize failures fail a run.
	auditFinalizeMaxFailures = 3
	// auditGraceMinSeconds is the least time after its window end a run
	// waits for its last slots.
	auditGraceMinSeconds = 1800
	// auditStaleExtraSeconds is added to the request timeout before a sent
	// slot without an outcome counts as interrupted.
	auditStaleExtraSeconds = 60
	// auditRunListLimit bounds the runs one tick starts or advances.
	auditRunListLimit = 200
	// failureInternal is the failure class of a slot whose dispatch failed
	// inside the runner (a panic, a request that could not be built).
	failureInternal FailureClass = "internal"
	// failureInterrupted is the failure class of a slot whose outcome was
	// lost (a crash or a lost lease while it was sent).
	failureInterrupted FailureClass = "interrupted"
	// siteRequestIDMaxBytes is the size of fp_run_requests.site_request_id;
	// a longer or malformed id is not kept.
	siteRequestIDMaxBytes = 64
)

// auditTickKinds are the run kinds RunAuditTick advances.
var auditTickKinds = []string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift}

// Seams of the runner: tests replace them, and the token framing is filled
// by the passive part.
var (
	// afterAudit is the post-audit pipeline of a finalized e2e or confirm
	// run (dr §9): monitor, BH, model state and triggers. It runs after the
	// finalize transaction commits, never inside it.
	afterAudit func(ctx context.Context, runID int64) error
	// auditTokenFraming is the token framing of a baseline (dr §7.6) under
	// the run's method passive suite (nil: the method has none): the exact
	// local count of an answer text, or false when the baseline has none;
	// the usage_inconsistent rule is off without it.
	auditTokenFraming func(data BaselineData, suite *PassiveSuite) (func(text string) (int, bool), bool)
)

// auditSleep waits d or until ctx ends. Tests replace it to advance a fake
// clock instead of waiting.
var auditSleep = func(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// auditedExecutor is the audited side of an e2e or confirm run, built
// once per run and tick: the audit account's end-to-end executor.
type auditedExecutor interface {
	ProbeExecutor
	ListModels(ctx context.Context) ([]string, FailureClass, error)
	Close()
}

// newAuditedExecutor builds the audited executor of a run.
var newAuditedExecutor = func(acc *model.FpAuditAccount, s *operation_setting.FingerprintSetting, d Deps, profile ClientProfile) (auditedExecutor, E2ETarget, error) {
	executor, target, err := NewAuditAccountExecutor(acc, s, d, profile)
	if err != nil {
		return nil, target, err
	}
	return executor, target, nil
}

// TickSummary is what one tick did; it is the system task's result.
type TickSummary struct {
	Kind        string `json:"kind"`
	DaysPlanned int    `json:"days_planned,omitempty"`
	// RunsPlanned are the drift checks the reference task queued.
	RunsPlanned   int `json:"runs_planned,omitempty"`
	RunsStarted   int `json:"runs_started"`
	RunsDeferred  int `json:"runs_deferred,omitempty"`
	RunsCancelled int `json:"runs_cancelled,omitempty"`
	SlotsSent     int `json:"slots_sent"`
	SlotsAnswered int `json:"slots_answered"`
	RunsFinalized int `json:"runs_finalized"`
	Stops         int `json:"stops"`
	Errors        int `json:"errors,omitempty"`
}

// auditProgress is a running run's progress JSON (fp_runs.progress),
// written with its heartbeat.
type auditProgress struct {
	Planned  int            `json:"planned"`
	Sent     int            `json:"sent"`
	Answered int            `json:"answered"`
	Invalid  int            `json:"invalid"`
	Failed   int            `json:"failed"`
	Skipped  int            `json:"skipped"`
	ByLayer  map[string]int `json:"by_layer,omitempty"`
	NextDue  int64          `json:"next_due,omitempty"`
	// PausedUntil is set while 429 answers pause the run; RateLimited are
	// the times of its recent 429 answers.
	PausedUntil int64   `json:"paused_until,omitempty"`
	RateLimited []int64 `json:"rate_limited,omitempty"`
	// Stopped is the stop reason of a stopped run, StopClass and StopStatus
	// the failure class and HTTP status that stopped it.
	Stopped    string `json:"stopped,omitempty"`
	StopClass  string `json:"stop_class,omitempty"`
	StopStatus int    `json:"stop_status,omitempty"`
	// ModelsChecked: the run's model was found in the site's model list.
	ModelsChecked bool `json:"models_checked,omitempty"`
	// FinalizeFailures counts the consecutive failed finalizes.
	FinalizeFailures int `json:"finalize_failures,omitempty"`
	// Eval are an evaluation run's start options.
	Eval *AuditRunOptions `json:"eval,omitempty"`
	// Joined are the triggers that joined a pending or running confirm run
	// (dr §10).
	Joined []ConfirmJoin `json:"joined,omitempty"`
	// Recheck is a confirm run's hold on its review re-check.
	Recheck *ReviewRecheck `json:"recheck,omitempty"`
}

// decodeAuditProgress reads a run's progress JSON; an unreadable one is
// treated as empty.
func decodeAuditProgress(run *model.FpRun) auditProgress {
	var p auditProgress
	if run.Progress != "" && common.UnmarshalJsonStr(run.Progress, &p) != nil {
		return auditProgress{}
	}
	return p
}

// RunAuditTick runs one tick of kind (e2e, confirm, channel or drift): on
// the e2e tick of a production instance it plans the audit days first;
// then it starts the due pending runs, advances the running ones until
// about auditTickMaxDuration has passed, and finalizes the complete ones.
// report receives the progress of the tick. ctx ends only when the task
// loses its lease; every run resumes at the next tick.
func RunAuditTick(ctx context.Context, kind string, report func(done, total int)) (TickSummary, error) {
	if !slices.Contains(auditTickKinds, kind) {
		return TickSummary{}, fmt.Errorf("fingerprint: no audit tick for run kind %q", kind)
	}
	t := &auditTick{ctx: ctx, kind: kind, deps: CurrentDeps(), s: operation_setting.GetFingerprintSetting(), report: report,
		rand: newSecretRand(), summary: TickSummary{Kind: kind}}
	t.deadline = t.deps.Now().Add(auditTickMaxDuration)
	t.auditSem = make(chan struct{}, max(t.s.AuditConcurrency, 1))
	t.refSem = make(chan struct{}, max(t.s.RegistrationConcurrency, 1))
	return t.run()
}

// auditTick is one tick.
type auditTick struct {
	ctx      context.Context
	kind     string
	deps     Deps
	s        *operation_setting.FingerprintSetting
	deadline time.Time
	report   func(done, total int)

	randMu sync.Mutex
	rand   *mrand.Rand

	auditSem, refSem chan struct{}
	wg               sync.WaitGroup

	summary                       TickSummary
	sent, answered, stops, errors atomic.Int64
	firstErr                      atomic.Pointer[error]
}

func (t *auditTick) now() int64 { return t.deps.Now().Unix() }

// jitter is a secret uniform integer in [0, n].
func (t *auditTick) jitter(n int64) int64 {
	t.randMu.Lock()
	defer t.randMu.Unlock()
	return t.rand.Int64N(n + 1)
}

// fail counts an error of the tick; the first is returned.
func (t *auditTick) fail(err error) {
	if err == nil {
		return
	}
	t.errors.Add(1)
	t.firstErr.CompareAndSwap(nil, &err)
}

// picking reports whether the tick may pick another slot.
func (t *auditTick) picking() bool {
	return t.ctx.Err() == nil && t.deps.Now().Before(t.deadline) && operation_setting.GetFingerprintSetting().Enabled
}

func (t *auditTick) run() (TickSummary, error) {
	if t.s.Enabled {
		if t.kind == model.FpRunKindE2E && t.deps.E2ELabOrigin == "" {
			days, err := PlanAuditDays(t.now())
			t.fail(err)
			t.summary.DaysPlanned = len(days)
		}
		t.startDue()
	}
	runs, err := model.ListFpRunsByStatus([]string{t.kind}, []string{model.FpRunStatusRunning}, auditRunListLimit)
	if err != nil {
		return t.finish(), err
	}
	contexts := t.open(runs)
	if t.s.Enabled {
		t.recoverStale(contexts)
		t.dispatchLoop(contexts)
	}
	t.wg.Wait()
	for _, rc := range contexts {
		rc.close()
	}
	t.finalizeComplete(runs, contexts)
	return t.finish(), nil
}

// finish fills the counters into the summary.
func (t *auditTick) finish() TickSummary {
	t.summary.SlotsSent = int(t.sent.Load())
	t.summary.SlotsAnswered = int(t.answered.Load())
	t.summary.Stops = int(t.stops.Load())
	t.summary.Errors = int(t.errors.Load())
	if err := t.firstErr.Load(); err != nil {
		common.SysError(common.LogText("fingerprint %s tick: %d errors, the first: %v", t.kind, t.summary.Errors, *err))
	}
	return t.summary
}

// startDue starts the due pending runs of the tick's kind.
func (t *auditTick) startDue() {
	starter := StartAuditRun
	switch t.kind {
	case model.FpRunKindChannel:
		starter = StartChannelRun
	case model.FpRunKindDrift:
		starter = StartDriftRun
	}
	now := t.now()
	runs, err := model.ListDuePendingFpRuns([]string{t.kind}, now, auditRunListLimit)
	if err != nil {
		t.fail(err)
		return
	}
	for i, run := range runs {
		if t.ctx.Err() != nil {
			return
		}
		out, err := starter(t.ctx, run.Id, t.now())
		if err != nil {
			t.fail(fmt.Errorf("start run %d: %w", run.Id, err))
			continue
		}
		switch {
		case out.Started:
			t.summary.RunsStarted++
		case out.Deferred:
			t.summary.RunsDeferred++
		case out.Cancelled:
			t.summary.RunsCancelled++
		}
		if t.report != nil {
			t.report(i+1, len(runs))
		}
	}
}

// auditRunCtx is what one tick holds about one running run: its method,
// baseline, opened batches (decrypted in memory for the tick only) and
// executors.
type auditRunCtx struct {
	tick     *auditTick
	run      *model.FpRun
	source   string
	def      MethodDefinition
	suite    AuditSuite
	baseline *model.FpBaseline
	data     BaselineData
	record   AuditRecord
	seed     uint64
	spec     AuditRequestSpec
	refSpec  AuditRequestSpec
	price    Price

	l1       map[string]probe.L1String
	kbf      map[string]KBFBankItem
	fc       map[string]probe.FCQuestion
	sessions map[string]LineupSession
	// fillers are the run's opened filler items by probe id; an item that
	// was wiped is missing.
	fillers map[string]FillerItem

	// loaded: load read the run's method, baseline, batches and price, so
	// its requests can be rebuilt and priced.
	loaded   bool
	batchIDs map[string]string

	exec    ProbeExecutor
	closers []func()
	account *model.FpAuditAccount
	origin  E2ETarget

	refOnce sync.Once
	ref     *model.FpReference
	refExec ProbeExecutor
	refErr  error

	mu        sync.Mutex
	progress  auditProgress
	stopped   bool
	cancelled bool
	lastTouch int64
	firstSent map[int64]int64
}

// usable reports whether the tick may dispatch the run's slots.
func (rc *auditRunCtx) usable() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return !rc.stopped && !rc.cancelled && rc.exec != nil
}

// close releases the run's executors.
func (rc *auditRunCtx) close() {
	for _, c := range rc.closers {
		c()
	}
	rc.closers = nil
}

// open loads the context of each running run. A run whose context cannot
// be loaded is left for the next tick; a run that stops while opening (its
// account, groups or model fail the checks) gets no context to dispatch.
func (t *auditTick) open(runs []model.FpRun) map[int64]*auditRunCtx {
	contexts := map[int64]*auditRunCtx{}
	for _, run := range runs {
		if t.ctx.Err() != nil {
			break
		}
		rc, err := t.openRun(run.Id)
		if err != nil {
			t.fail(fmt.Errorf("open run %d: %w", run.Id, err))
			continue
		}
		if rc != nil {
			contexts[run.Id] = rc
		}
	}
	return contexts
}

// openRun loads one running run. It returns nil without an error for a run
// that is no longer running.
func (t *auditTick) openRun(runID int64) (*auditRunCtx, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return nil, err
	}
	if run.Status != model.FpRunStatusRunning {
		return nil, nil
	}
	rc := &auditRunCtx{tick: t, run: run, source: runSource(run), progress: decodeAuditProgress(run), firstSent: map[int64]int64{}}
	rc.stopped = rc.progress.Stopped != ""
	if rc.stopped || !t.s.Enabled {
		return rc, nil
	}
	if err := rc.load(); err != nil {
		var stored *storedDataError
		if errors.As(err, &stored) {
			// Bad stored JSON fails the run; it is never a panic (dr §20).
			common.SysError(common.LogText("fingerprint audit run %d (%s) model %s: its stored data cannot be read", run.Id, run.Kind, run.ModelKey))
			rc.stop(AuditStopInternalError, StopDetail{}, failureInternal, 0)
			return rc, nil
		}
		return nil, err
	}
	if err := rc.openExecutors(); err != nil {
		rc.close()
		return nil, err
	}
	return rc, nil
}

// storedDataError marks stored JSON of a run, its baseline or its batches
// that cannot be read: the run fails internal_error.
type storedDataError struct{ err error }

func (e *storedDataError) Error() string { return e.err.Error() }
func (e *storedDataError) Unwrap() error { return e.err }

// runSource is the fp_probe_results source of a run's answers.
func runSource(run *model.FpRun) string {
	switch run.Kind {
	case model.FpRunKindChannel:
		return sourceChannel
	case model.FpRunKindDrift:
		return sourceDrift
	}
	return sourceAudited
}

// load reads the run's method, baseline, record and batches.
func (rc *auditRunCtx) load() error {
	run := rc.run
	version, err := model.GetFpMethodVersion(run.MethodVersion)
	if err != nil {
		return err
	}
	if version == nil {
		return &storedDataError{fmt.Errorf("method version %s does not exist", run.MethodVersion)}
	}
	if rc.def, err = LoadMethodDefinition(version); err != nil {
		return &storedDataError{err}
	}
	if rc.def.Suite.Audit == nil {
		return &storedDataError{fmt.Errorf("method version %s has no audit suite", run.MethodVersion)}
	}
	rc.suite = *rc.def.Suite.Audit
	if rc.baseline, err = model.GetFpBaseline(run.BaselineId); err != nil {
		return err
	}
	if err := common.UnmarshalJsonStr(string(rc.baseline.Data), &rc.data); err != nil {
		return &storedDataError{err}
	}
	if run.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(run.LayerResults), &rc.record); err != nil {
			return &storedDataError{err}
		}
	}
	if rc.seed, err = strconv.ParseUint(run.Seed, 16, 64); err != nil {
		return &storedDataError{fmt.Errorf("seed %q: %w", run.Seed, err)}
	}
	rc.l1 = map[string]probe.L1String{}
	for _, s := range rc.def.Suite.L1.Strings {
		rc.l1[s.ID] = s
	}
	batches, err := loadRunBatches(run)
	if err != nil {
		return err
	}
	rc.kbf, rc.fc, rc.sessions = map[string]KBFBankItem{}, map[string]probe.FCQuestion{}, map[string]LineupSession{}
	rc.batchIDs = map[string]string{}
	for _, b := range batches {
		rc.batchIDs[b.row.Layer] = b.row.BatchId
		content := b.content
		items, err := content.KBFItems()
		if err == nil {
			for _, item := range items {
				rc.kbf[item.ID] = item
			}
		}
		questions, err := content.FCQuestions()
		if err == nil {
			for _, q := range questions {
				rc.fc[q.ID] = q
			}
		}
		sessions, err := content.LineupSessions()
		if err == nil {
			for _, s := range sessions {
				rc.sessions[s.ID] = s
			}
		}
	}
	var target *model.FpAuditTarget
	switch {
	case run.AuditTargetId > 0:
		target, err = model.GetFpAuditTarget(run.AuditTargetId)
	case run.Kind != model.FpRunKindDrift:
		target, err = model.GetFpAuditTargetByModel(run.ModelKey)
	}
	if err != nil {
		return err
	}
	rc.refSpec = ReferenceSpec(rc.data)
	rc.spec = rc.refSpec
	if target != nil && run.Kind != model.FpRunKindDrift {
		rc.spec = AuditedSpec(rc.data, target)
	}
	price, _, err := baselineReference(rc.baseline)
	if err != nil {
		return err
	}
	rc.price = price
	if err := rc.loadFillers(); err != nil {
		return err
	}
	rc.loaded = true
	return nil
}

// loadFillers opens the filler items of the run's filler rows, and only
// those, through Deps.Fillers.
func (rc *auditRunCtx) loadFillers() error {
	rc.fillers = map[string]FillerItem{}
	if rc.run.Kind != model.FpRunKindE2E && rc.run.Kind != model.FpRunKindConfirm {
		return nil
	}
	rows, err := model.ListFpRunRequests(rc.run.Id)
	if err != nil {
		return err
	}
	var ids []string
	for _, row := range rows {
		if row.SlotRole == model.FpSlotRoleFiller && row.ParentSeq == 0 {
			ids = append(ids, row.ProbeId)
		}
	}
	source := CurrentDeps().Fillers
	if len(ids) == 0 || source == nil {
		return nil
	}
	rc.fillers, err = source.Load(ids)
	return err
}

// runBatch is one of a run's item-bearing batches with its opened content.
type runBatch struct {
	row     *model.FpProbeBatch
	content BatchContent
}

// loadRunBatches reads and opens the run's batches.
func loadRunBatches(run *model.FpRun) ([]runBatch, error) {
	var ids []string
	if run.BatchIds != "" {
		if err := common.UnmarshalJsonStr(string(run.BatchIds), &ids); err != nil {
			return nil, &storedDataError{err}
		}
	}
	batches := make([]runBatch, 0, len(ids))
	for _, id := range ids {
		row, err := model.GetFpProbeBatchByBatchID(id)
		if err != nil {
			return nil, err
		}
		content, err := OpenBatch(row)
		if err != nil {
			return nil, &storedDataError{err}
		}
		batches = append(batches, runBatch{row: row, content: content})
	}
	return batches, nil
}

// openExecutors builds the run's executors for the tick and, on the
// audited path, runs the checks of every tick (dr §6.2 first tick): the
// account's rows and groups, the reference channels' group, and before the
// first probe the site's model list. A failed check stops the run.
func (rc *auditRunCtx) openExecutors() error {
	t, run := rc.tick, rc.run
	switch run.Kind {
	case model.FpRunKindChannel:
		exec, err := t.deps.NewChannelExecutor(run.ChannelId)
		if err != nil {
			rc.stop(AuditStopStopped, StopDetail{Reason: "channel_executor"}, failureInternal, 0)
			return nil
		}
		rc.exec = exec
		return nil
	case model.FpRunKindDrift:
		exec, err := rc.reference()
		if err != nil {
			rc.stop(AuditStopStopped, StopDetail{Reason: AuditSkipReferenceUnavailable}, failureInternal, 0)
			return nil
		}
		rc.exec = exec
		return nil
	}
	account, err := runAuditAccount(run)
	if err != nil {
		return err
	}
	rc.account = account
	profile, err := rc.clientProfile()
	if err != nil {
		return err
	}
	exec, origin, err := newAuditedExecutor(account, t.s, t.deps, profile)
	rc.origin = origin
	if err != nil {
		stop, detail, ok := executorStop(err)
		if !ok {
			return err
		}
		detail.Account, detail.Origin, detail.Group = account.Id, origin.Origin, account.AccountGroup
		rc.stop(stop, detail, failureInternal, 0)
		return nil
	}
	rc.closers = append(rc.closers, exec.Close)
	if leak, err := rc.referenceGroupLeak(); err != nil || leak > 0 {
		if err != nil {
			return err
		}
		rc.stop(AuditStopReferenceGroupLeak, StopDetail{Account: account.Id, Origin: origin.Origin, Reference: leak}, failureInternal, 0)
		return nil
	}
	if run.ProbesSent == 0 && !rc.progress.ModelsChecked {
		ctx, cancel := context.WithTimeout(t.ctx, rc.requestTimeout())
		models, class, err := exec.ListModels(ctx)
		cancel()
		switch {
		case class == FailureNone && !slices.Contains(models, rc.spec.Model):
			rc.stop(AuditStopModelUnavailable, StopDetail{Account: account.Id, Origin: origin.Origin, Group: account.AccountGroup},
				FailureModelUnavailable, 0)
			return nil
		case class == FailureNone:
			rc.mu.Lock()
			rc.progress.ModelsChecked = true
			rc.mu.Unlock()
		default:
			out := ClassifySlotOutcome(class, 0, 1, 1, 0, 0, 0)
			if out.Action == SlotStop {
				rc.stop(out.Stop, StopDetail{Account: account.Id, Origin: origin.Origin, Group: account.AccountGroup, Reason: string(class)}, class, 0)
				return nil
			}
			// A transport error: try again at the next tick.
			_ = err
			return nil
		}
	}
	rc.exec = exec
	return nil
}

// runAuditAccount is the audit account that started run (the account of
// its user), whatever its status: a retired account refuses to build.
func runAuditAccount(run *model.FpRun) (*model.FpAuditAccount, error) {
	accounts, err := model.ListFpAuditAccounts()
	if err != nil {
		return nil, err
	}
	var found *model.FpAuditAccount
	for i := range accounts {
		if accounts[i].UserId == run.UserId && (found == nil || accounts[i].Status == model.FpAuditAccountStatusActive) {
			found = &accounts[i]
		}
	}
	if found == nil {
		return nil, fmt.Errorf("fingerprint: run %d has no audit account", run.Id)
	}
	return found, nil
}

// clientProfile is the run's client profile: the one it drew at its first
// tick, kept in its record, or a new draw stored now.
func (rc *auditRunCtx) clientProfile() (ClientProfile, error) {
	profiles := ClientProfiles(rc.tick.s)
	if i := slices.IndexFunc(profiles, func(p ClientProfile) bool { return p.ID == rc.record.ClientProfile }); i >= 0 && rc.record.ClientProfile != "" {
		return profiles[i], nil
	}
	rc.tick.randMu.Lock()
	profile := SelectClientProfile(profiles, rc.tick.rand)
	rc.tick.randMu.Unlock()
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		return updateRunRecord(tx, rc.run.Id, func(r *AuditRecord) { r.ClientProfile = profile.ID })
	})
	if err != nil {
		return ClientProfile{}, err
	}
	rc.record.ClientProfile = profile.ID
	return profile, nil
}

// auditGroupReferenceKey is the message of the group check's reference
// rule: an audited group that can use the reference group.
const auditGroupReferenceKey = "Group {{group}} can use the reference group and cannot be audited"

// executorStop maps a failed executor build to the run's stop: a tampered
// account, an unreadable key, the reference rule of the group check, or any
// other refusal (audit_stopped). A plain error (a database error) is not a
// stop: the run is tried again at the next tick.
func executorStop(err error) (string, StopDetail, bool) {
	var message *common.Message
	switch {
	case errors.Is(err, ErrAuditAccountTampered):
		detail := StopDetail{}
		if errors.As(err, &message) {
			if field, ok := message.Params["field"].(string); ok {
				detail.Field = field
			}
		}
		return AuditStopAccountTampered, detail, true
	case errors.Is(err, ErrAuditAccountKeyUnreadable):
		return AuditStopAccountKeyUnreadable, StopDetail{}, true
	case errors.As(err, &message) && message.Key == auditGroupReferenceKey:
		return AuditStopReferenceGroupLeak, StopDetail{}, true
	case errors.As(err, &message):
		return AuditStopStopped, StopDetail{Reason: "account_check"}, true
	}
	return "", StopDetail{}, false
}

// referenceGroupLeak is the first channel-backed reference of the run's
// baseline (its reference and discriminators) whose channel sits in a group
// other than fp_reference, or 0.
func (rc *auditRunCtx) referenceGroupLeak() (int64, error) {
	ids := []int64{rc.baseline.ReferenceId}
	for _, d := range rc.data.Discriminators {
		ids = append(ids, d.ReferenceID)
	}
	refs, err := model.GetFpReferencesByIDs(ids)
	if err != nil {
		return 0, err
	}
	for _, ref := range refs {
		if ref.ChannelId <= 0 {
			continue
		}
		err := CheckReferenceChannelGroups([]int{ref.ChannelId})
		var message *common.Message
		switch {
		case errors.As(err, &message):
			return ref.Id, nil
		case err != nil:
			return 0, err
		}
	}
	return 0, nil
}

// reference is the executor of the baseline's reference, built once per
// tick.
func (rc *auditRunCtx) reference() (ProbeExecutor, error) {
	rc.refOnce.Do(func() {
		rc.ref, rc.refErr = model.GetFpReference(rc.baseline.ReferenceId)
		if rc.refErr != nil {
			return
		}
		if !rc.ref.Enabled {
			rc.refErr = errors.New("fingerprint: the baseline's reference is disabled")
			return
		}
		rc.refExec, rc.refErr = rc.tick.deps.NewExecutor(rc.ref)
	})
	return rc.refExec, rc.refErr
}

// requestTimeout is the deadline of one attempt.
func (rc *auditRunCtx) requestTimeout() time.Duration {
	return time.Duration(max(rc.tick.s.AuditRequestTimeoutSeconds, 1)) * time.Second
}

// probeSide is the budget side of the run's probe requests: the reference
// for a drift run, else the audited side.
func (rc *auditRunCtx) probeSide() string {
	if rc.run.Kind == model.FpRunKindDrift {
		return BudgetSideReference
	}
	return BudgetSideAudited
}

// stop stops the run with reason (dr §6.6): it sends nothing more, its
// remaining planned slots are skipped at finalize, and it finishes failed
// with result INCONCLUSIVE. The stop is written into the progress at once,
// with one server line and, for an audit run, the root notice. It reports
// whether this call stopped the run.
func (rc *auditRunCtx) stop(reason string, detail StopDetail, class FailureClass, status int) bool {
	rc.mu.Lock()
	if rc.stopped {
		rc.mu.Unlock()
		return false
	}
	rc.stopped = true
	rc.progress.Stopped, rc.progress.StopClass, rc.progress.StopStatus = reason, string(class), status
	rc.mu.Unlock()
	t, run := rc.tick, rc.run
	t.stops.Add(1)
	accountID := int64(0)
	if rc.account != nil {
		accountID = rc.account.Id
	}
	common.SysError(common.LogText("fingerprint audit run %d (%s) model %s stopped: %s (account %d, origin %s, policy %s, status %d, class %s)",
		run.Id, run.Kind, run.ModelKey, reason, accountID, rc.origin.Host(), run.NetworkPolicy, status, class))
	rc.touch(true)
	if run.Kind != model.FpRunKindE2E && run.Kind != model.FpRunKindConfirm {
		return true
	}
	if kind, subject, params, ok := RunStopNotice(reason, run, detail); ok {
		if _, err := NotifyRoot(kind, subject, params); err != nil {
			common.SysError(common.LogText("fingerprint %s notice of run %d could not be sent: %v", kind, run.Id, err))
		}
	}
	return true
}

// touch writes the run's heartbeat and progress, at most every
// auditTouchSeconds unless force is set.
func (rc *auditRunCtx) touch(force bool) {
	now := rc.tick.now()
	rc.mu.Lock()
	if !force && now-rc.lastTouch < auditTouchSeconds {
		rc.mu.Unlock()
		return
	}
	rc.lastTouch = now
	rc.mu.Unlock()
	rows, err := model.ListFpRunRequests(rc.run.Id)
	if err != nil {
		rc.tick.fail(err)
		return
	}
	// The stored progress is merged under the run's row lock, which a
	// confirm trigger joining the run holds while it writes progress.joined.
	rc.tick.fail(model.TouchFpRun(rc.run.Id, now, func(stored string) (string, error) {
		rc.adoptStored(decodeAuditProgress(&model.FpRun{Progress: stored}))
		rc.mu.Lock()
		defer rc.mu.Unlock()
		p := &rc.progress
		p.Planned, p.Sent, p.Answered, p.Invalid, p.Failed, p.Skipped, p.NextDue = 0, 0, 0, 0, 0, 0, 0
		p.ByLayer = map[string]int{}
		for _, r := range rows {
			if r.ParentSeq != 0 {
				continue
			}
			p.Planned++
			switch r.Status {
			case model.FpRunRequestStatusSent:
				p.Sent++
			case model.FpRunRequestStatusAnswered:
				p.Answered++
				p.ByLayer[r.Layer]++
				if r.FailureClass != "" {
					p.Invalid++
				}
			case model.FpRunRequestStatusFailed:
				p.Failed++
			case model.FpRunRequestStatusSkipped:
				p.Skipped++
			case model.FpRunRequestStatusPlanned:
				if !r.Conditional && (p.NextDue == 0 || r.DueAt < p.NextDue) {
					p.NextDue = r.DueAt
				}
			}
		}
		text, err := common.Marshal(p)
		return string(text), err
	}))
}

// adoptStored merges what another node wrote into the run's progress since
// it was opened: a stop, a pause, the counters this tick does not own, the
// confirm triggers that joined the run and its review re-check. A stop
// found there stops the run here too, without a second notice.
func (rc *auditRunCtx) adoptStored(stored auditProgress) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	p := &rc.progress
	if stored.Stopped != "" && p.Stopped == "" {
		p.Stopped, p.StopClass, p.StopStatus = stored.Stopped, stored.StopClass, stored.StopStatus
		rc.stopped = true
	}
	p.PausedUntil = max(p.PausedUntil, stored.PausedUntil)
	p.ModelsChecked = p.ModelsChecked || stored.ModelsChecked
	p.FinalizeFailures = max(p.FinalizeFailures, stored.FinalizeFailures)
	if p.Eval == nil {
		p.Eval = stored.Eval
	}
	if len(stored.Joined) > len(p.Joined) {
		p.Joined = stored.Joined
	}
	if p.Recheck == nil {
		p.Recheck = stored.Recheck
	}
}

// rateLimited records a 429 answer and pauses the run when there were
// rateLimitPauseCount of them within 5 minutes.
func (rc *auditRunCtx) rateLimited(now int64) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	times := []int64{now}
	for _, at := range rc.progress.RateLimited {
		if at > now-rateLimitPauseWindow {
			times = append(times, at)
		}
	}
	rc.progress.RateLimited = times
	if until := RateLimitPause(times, now); until > 0 {
		rc.progress.PausedUntil = until
		rc.progress.RateLimited = nil
	}
}

// paused reports whether 429 answers paused the run at now.
func (rc *auditRunCtx) paused(now int64) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.progress.PausedUntil > now
}

// recoverStale settles the slots whose outcome was lost in the last crash
// or lease loss (dr §6.6): a row sent long enough ago is charged its worst
// case (it may have been answered); a planned row is planned again while
// attempts remain and fails otherwise, and a child row fails. A child row
// left planned for a retry long past due lost its worker: it fails without
// a further charge. The rows of a run whose context did not load wait for
// its finalize, which prices them.
func (t *auditTick) recoverStale(contexts map[int64]*auditRunCtx) {
	ids := make([]int64, 0, len(contexts))
	timeout := int64(0)
	for id, rc := range contexts {
		if !rc.loaded {
			continue
		}
		ids = append(ids, id)
		timeout = int64(rc.requestTimeout().Seconds())
	}
	if len(ids) == 0 {
		return
	}
	now := t.now()
	rows, err := model.ListStaleFpRunRequests(ids, now-timeout-auditStaleExtraSeconds)
	if err != nil {
		t.fail(err)
		return
	}
	for _, row := range rows {
		rc := contexts[row.RunId]
		if row.Status == model.FpRunRequestStatusPlanned {
			t.fail(rc.abandonChild(row.Id, row.Attempts, string(failureInterrupted)))
			continue
		}
		charge, side, probeRow := rc.lostCharge(row)
		fields := map[string]any{"status": model.FpRunRequestStatusFailed, "failure_class": string(failureInterrupted), "done_at": now,
			"usage_state": model.FpUsageNone}
		if row.ParentSeq == 0 && row.Attempts < rc.suite.Schedule.MaxAttempts && !rc.isStopped() {
			fields = map[string]any{"status": model.FpRunRequestStatusPlanned, "failure_class": string(failureInterrupted),
				"due_at": now + t.jitter(auditRetimeSeconds)}
		}
		if _, err := rc.complete(row.Id, row.Attempts, side, charge, probeRow, fields, nil, nil); err != nil {
			t.fail(err)
		}
	}
}

// lostCharge is what a sent row whose outcome was lost is charged (dr
// §6.6): the worst case of its request, rebuilt from the run's batches (it
// may have been answered), on its budget side; nothing for a free count.
// probeRow tells whether it counts as a probe sent.
func (rc *auditRunCtx) lostCharge(row model.FpRunRequest) (charge RequestCharge, side string, probeRow bool) {
	side = rc.probeSide()
	if row.SlotRole == model.FpSlotRoleReference {
		side = BudgetSideReference
	}
	probeRow = row.SlotRole == model.FpSlotRoleAudited || rc.run.Kind == model.FpRunKindDrift && row.SlotRole != model.FpSlotRoleFiller
	switch {
	case row.Layer == LayerL0 && (row.ProbeId == l0ProbeCountWith || row.ProbeId == l0ProbeCountWithout):
		return RequestCharge{PriceBasis: rc.price.Basis}, side, false
	case rc.l1Counted(row):
		return RequestCharge{PriceBasis: rc.price.Basis}, side, probeRow
	}
	var req ProbeRequest
	if rc.loaded {
		if built, err := rc.request(row); err == nil {
			req = built
		}
		if row.Layer == LayerL0 && row.ProbeId == l0ProbeReplay {
			req.MaxTokens = l0ReplayMaxTokens
		}
	}
	return ChargeOf(req, ProbeResponse{RequestSent: true}, context.Canceled, rc.price), side, probeRow
}

// recoverSentTx charges, inside tx which holds the run row, every row of
// rows still sent: its outcome was lost or will be (a finalize does not
// wait for it), so it fails interrupted at its worst case and counts as a
// probe sent; a writer that answers it later loses its completion. It
// returns how many rows it charged.
func (rc *auditRunCtx) recoverSentTx(tx *gorm.DB, rows []model.FpRunRequest, now int64) (int, error) {
	n := 0
	for _, row := range rows {
		if row.Status != model.FpRunRequestStatusSent {
			continue
		}
		charge, side, probeRow := rc.lostCharge(row)
		fields := map[string]any{"status": model.FpRunRequestStatusFailed, "failure_class": string(failureInterrupted), "done_at": now,
			"usage_state": model.FpUsageNone}
		done, err := chargeRowTx(tx, rc.run.Id, row.Id, row.Attempts, side, charge, probeRow, fields)
		if err != nil {
			return n, err
		}
		if done {
			n++
		}
	}
	return n, nil
}

// abandonChild fails a child row left planned at attempts for a retry that
// will not be made, with class as its failure class.
func (rc *auditRunCtx) abandonChild(rowID int64, attempts int, class string) error {
	return model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockFpRunBudget(tx, rc.run.Id); err != nil {
			return err
		}
		_, err := model.FailPlannedFpRunRequest(tx, rowID, attempts, map[string]any{"status": model.FpRunRequestStatusFailed,
			"failure_class": class, "done_at": rc.tick.now()})
		return err
	})
}

// request builds the request of a slot from the opened batches. A LINEUP
// child is a reference call; an L0 child is priced as a mint.
func (rc *auditRunCtx) request(row model.FpRunRequest) (ProbeRequest, error) {
	spec := rc.spec
	if row.SlotRole == model.FpSlotRoleReference {
		spec = rc.refSpec
	}
	missing := func() (ProbeRequest, error) {
		return ProbeRequest{}, fmt.Errorf("fingerprint: run %d slot %d: %s item %s is not in the run's batches", rc.run.Id, row.Seq, row.Layer, row.ProbeId)
	}
	switch row.Layer {
	case LayerL1:
		s, ok := rc.l1[row.ProbeId]
		if !ok {
			return missing()
		}
		return L1Request(spec, rc.suite, s)
	case LayerKBF:
		item, ok := rc.kbf[row.ProbeId]
		if !ok {
			return missing()
		}
		return KBFRequest(spec, rc.suite, item, row.Stream)
	case LayerFC:
		q, ok := rc.fc[row.ProbeId]
		if !ok {
			return missing()
		}
		return FCRequest(spec, rc.suite, q, row.Stream)
	case LayerLineup:
		pick, err := ParseLineupProbeID(row.ProbeId)
		if err != nil {
			return ProbeRequest{}, err
		}
		s, ok := rc.sessions[pick.SessionID]
		if !ok {
			return missing()
		}
		return LineupRequest(spec, rc.suite, s, pick.Turn, row.Stream && row.ParentSeq == 0)
	case LayerL0:
		return L0MintRequest(rc.spec, l0EffortLadder[len(l0EffortLadder)-1], NewProbeItemID()), nil
	case LayerFiller:
		item, ok := rc.fillers[row.ProbeId]
		if !ok {
			return ProbeRequest{}, errFillerUnavailable
		}
		return FillerRequest(rc.spec, item, row.Round, row.Stream), nil
	}
	return ProbeRequest{}, fmt.Errorf("fingerprint: run %d slot %d has no request builder for layer %s", rc.run.Id, row.Seq, row.Layer)
}

// dispatchLoop sends the due slots of the opened runs in due order until
// the tick's deadline (dr §6.6): it lists the slots due within the next
// minute, waits for each one's time, re-reads its run's status, takes a
// concurrency slot and dispatches it in its own goroutine. A slot found
// more than 30 s late is moved into the next minute instead. When nothing
// new is due within the minute the loop sleeps until the next due slot; it
// returns when no slot falls before the deadline and none is in flight.
func (t *auditTick) dispatchLoop(contexts map[int64]*auditRunCtx) {
	// inflight holds the attempt each dispatched row was dispatched for, so
	// a row listed again before its goroutine claims it is not sent twice.
	inflight := map[int64]int{}
	var active atomic.Int64
	pending := func(row model.FpRunRequest) bool { return inflight[row.Id] != row.Attempts+1 }
	for t.picking() {
		now := t.now()
		var ids []int64
		for id, rc := range contexts {
			if rc.usable() && !rc.paused(now) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return
		}
		slices.Sort(ids)
		rows, err := model.ListDueFpRunRequests(ids, min(t.deadline.Unix(), now+auditDueAheadSeconds), auditDueListLimit)
		if err != nil {
			t.fail(err)
			return
		}
		dispatched := false
		for _, row := range rows {
			if !t.picking() {
				return
			}
			rc := contexts[row.RunId]
			now := t.now()
			if !pending(row) || !rc.usable() || rc.paused(now) {
				continue
			}
			if now-row.DueAt > auditLateSlotSeconds {
				if _, err := model.RetimeFpRunRequest(row.Id, now+t.jitter(auditRetimeSeconds)); err != nil {
					t.fail(err)
				}
				dispatched = true
				continue
			}
			if row.DueAt > now {
				if err := auditSleep(t.ctx, time.Duration(row.DueAt-now)*time.Second); err != nil {
					return
				}
			}
			current, err := model.GetFpRun(row.RunId)
			if err != nil {
				t.fail(err)
				continue
			}
			if current.Status != model.FpRunStatusRunning {
				rc.mu.Lock()
				rc.cancelled = true
				rc.mu.Unlock()
				continue
			}
			sem := t.auditSem
			if rc.run.Kind == model.FpRunKindDrift {
				sem = t.refSem
			}
			select {
			case sem <- struct{}{}:
			case <-t.ctx.Done():
				return
			}
			dispatched = true
			inflight[row.Id] = row.Attempts + 1
			active.Add(1)
			t.wg.Go(func() {
				defer func() {
					<-sem
					active.Add(-1)
				}()
				t.dispatch(rc, row)
			})
			rc.touch(false)
		}
		if dispatched {
			continue
		}
		// Nothing new within the minute: sleep until the next due slot
		// that is not in flight, or briefly while requests are in flight
		// (their retries come back as planned rows).
		next, err := model.ListDueFpRunRequests(ids, t.deadline.Unix(), auditDueListLimit)
		if err != nil {
			t.fail(err)
			return
		}
		wait := int64(0)
		for _, row := range next {
			if pending(row) {
				wait = max(row.DueAt-now, 1)
				break
			}
		}
		switch {
		case wait == 0 && active.Load() == 0:
			return
		case wait == 0 || wait > auditDueAheadSeconds && active.Load() > 0:
			wait = 1
		}
		if err := auditSleep(t.ctx, time.Duration(wait)*time.Second); err != nil {
			return
		}
	}
}

// slotState is what the dispatch of one slot has done, for the recovery of
// a panic: the claimed attempt of the planned row.
type slotState struct {
	claimed int
}

// dispatch sends one planned slot. A panic fails the slot as internal and
// logs only the panic value's type and the stack (dr §6.6, §19).
func (t *auditTick) dispatch(rc *auditRunCtx, row model.FpRunRequest) {
	state := &slotState{}
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("fingerprint audit run %d slot %d panicked: %T\n%s", rc.run.Id, row.Seq, r, debug.Stack()))
			if state.claimed > 0 {
				// The request may have been sent: it is charged its worst
				// case, as a lost outcome is.
				charge, side, probeRow := rc.lostCharge(row)
				fields := map[string]any{"status": model.FpRunRequestStatusFailed, "failure_class": string(failureInternal), "done_at": t.now(),
					"usage_state": model.FpUsageNone}
				if _, err := rc.complete(row.Id, state.claimed, side, charge, probeRow, fields, nil, nil); err != nil {
					t.fail(err)
				}
			}
		}
	}()
	switch row.Layer {
	case LayerLineup:
		t.dispatchLineup(rc, row, state)
	case LayerL0:
		t.dispatchL0(rc, row, state)
	case LayerFiller:
		t.dispatchFiller(rc, row, state)
	default:
		t.dispatchSimple(rc, row, state)
	}
}

// errSlotLost rolls back a claim or a completion that lost its row to
// another writer; errBudgetRefused one that the budget guard refused.
var (
	errSlotLost      = errors.New("fingerprint: the slot was claimed or completed by another writer")
	errBudgetRefused = errors.New("fingerprint: the run's budget refused the request")
)

// worstAmount is the worst-case charge of req at price.
func worstAmount(req ProbeRequest, p Price) Amount {
	in, out := worstCaseTokens(req)
	return Amount{Tokens: in + out, USD: (float64(in)*p.InPerM + float64(out)*p.OutPerM) / 1e6}
}

// claim marks a planned row sent for attempt and passes the budget guard
// of side, in one transaction that locks the run row first (dr §2.3). It
// reports false when the row was lost or the budget refused; a refusal
// stops the run budget_exhausted unless noStop is set.
func (rc *auditRunCtx) claim(rowID int64, attempt int, side string, worst Amount, noStop bool) (bool, error) {
	now := rc.tick.now()
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockFpRunBudget(tx, rc.run.Id); err != nil {
			return err
		}
		claimed, err := model.ClaimFpRunRequest(tx, rowID, attempt, now)
		if err != nil {
			return err
		}
		if !claimed {
			return errSlotLost
		}
		return rc.guard(tx, side, worst)
	})
	return rc.claimOutcome(err, noStop)
}

// claimChild inserts a further call of a compound slot as sent, with the
// budget guard of side, in one transaction that locks the run row first.
func (rc *auditRunCtx) claimChild(child *model.FpRunRequest, side string, worst Amount, noStop bool) (bool, error) {
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockFpRunBudget(tx, rc.run.Id); err != nil {
			return err
		}
		child.SentAt = rc.tick.now()
		if err := model.InsertSentFpRunRequestChild(tx, child); err != nil {
			return err
		}
		return rc.guard(tx, side, worst)
	})
	return rc.claimOutcome(err, noStop)
}

// guard is the per-request budget guard (dr §16.4).
func (rc *auditRunCtx) guard(tx *gorm.DB, side string, worst Amount) error {
	granted, err := GuardRunRequest(tx, rc.run.Id, side, worst)
	if err != nil {
		return err
	}
	if !granted {
		return errBudgetRefused
	}
	return nil
}

// claimOutcome turns a claim transaction's error into its outcome.
func (rc *auditRunCtx) claimOutcome(err error, noStop bool) (bool, error) {
	switch {
	case err == nil:
		rc.tick.sent.Add(1)
		return true, nil
	case errors.Is(err, errSlotLost):
		return false, nil
	case errors.Is(err, errBudgetRefused):
		if !noStop {
			rc.stop(AuditStopBudgetExhausted, StopDetail{}, FailureNone, 0)
		}
		return false, nil
	}
	return false, err
}

// complete charges one attempt of a sent row and writes its outcome, in one
// transaction in the lock order of dr §2.3: the run row, the conditional
// completion and the usage (chargeRowTx; a stale writer loses and the
// transaction rolls back), then the probe result with its link and the
// record update. It reports false when the row was no longer sent under
// attempt.
func (rc *auditRunCtx) complete(rowID int64, attempt int, side string, charge RequestCharge, probeRow bool,
	fields map[string]any, result *model.FpProbeResult, edit func(*AuditRecord)) (bool, error) {
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		locked, err := lockFpRunBudget(tx, rc.run.Id)
		if err != nil {
			return err
		}
		done, err := chargeRowTx(tx, rc.run.Id, rowID, attempt, side, charge, probeRow, fields)
		if err != nil {
			return err
		}
		if !done {
			return errSlotLost
		}
		if locked.Result != "" {
			// The run was finalized meanwhile: the spend is booked, but its
			// judged results stay as they were.
			return nil
		}
		if result != nil {
			result.RunId = rc.run.Id
			results := []model.FpProbeResult{*result}
			if err := model.InsertFpProbeResults(tx, results); err != nil {
				return err
			}
			if err := model.SetFpRunRequestResultTx(tx, rowID, results[0].Id); err != nil {
				return err
			}
		}
		if edit != nil {
			return updateRunRecord(tx, rc.run.Id, edit)
		}
		return nil
	})
	if errors.Is(err, errSlotLost) {
		return false, nil
	}
	return err == nil, err
}

// chargeRowTx writes the outcome of attempt to a sent row of run with its
// charge, in tx after the run row's lock: the conditional completion first
// (a writer of a stale attempt changes nothing), then the run's usage on
// side and, for a probe row, its probe count. fields gets the charge's
// token, USD and estimate columns. It reports false when the row was no
// longer sent under attempt.
func chargeRowTx(tx *gorm.DB, runID, rowID int64, attempt int, side string, charge RequestCharge, probeRow bool, fields map[string]any) (bool, error) {
	fields["input_tokens"] = gorm.Expr("input_tokens + ?", charge.InputTokens)
	fields["output_tokens"] = gorm.Expr("output_tokens + ?", charge.OutputTokens)
	fields["cost_usd"] = gorm.Expr("cost_usd + ?", charge.USD)
	delete(fields, "estimated")
	if charge.Estimated {
		fields["estimated"] = true
	}
	done, err := model.CompleteFpRunRequest(tx, rowID, attempt, fields)
	if err != nil || !done {
		return false, err
	}
	delta := model.FpRunUsageDelta{}
	tokens := charge.InputTokens + charge.OutputTokens
	if side == BudgetSideReference {
		delta.RefTokens, delta.RefCostUsd = tokens, charge.USD
	} else {
		delta.Tokens, delta.CostUsd = tokens, charge.USD
	}
	if probeRow {
		delta.ProbesSent = 1
	}
	return true, model.AddFpRunUsage(tx, runID, delta)
}

// attachResult stores a compound slot's result after its calls: the probe
// result row, its link from the planned row, and the record update, in one
// transaction that locks the run row first.
func (rc *auditRunCtx) attachResult(rowID int64, result model.FpProbeResult, edit func(*AuditRecord)) error {
	return model.DB.Transaction(func(tx *gorm.DB) error {
		locked, err := lockFpRunBudget(tx, rc.run.Id)
		if err != nil || locked.Result != "" {
			return err
		}
		result.RunId = rc.run.Id
		results := []model.FpProbeResult{result}
		if err := model.InsertFpProbeResults(tx, results); err != nil {
			return err
		}
		if err := model.SetFpRunRequestResultTx(tx, rowID, results[0].Id); err != nil {
			return err
		}
		if edit != nil {
			return updateRunRecord(tx, rc.run.Id, edit)
		}
		return nil
	})
}

// updateRunRecord rewrites the run's AuditRecord under its row lock. A run
// that is no longer running keeps its final record.
func updateRunRecord(tx *gorm.DB, runID int64, edit func(*AuditRecord)) error {
	run, err := model.LockFpRun(tx, runID)
	if err != nil {
		return err
	}
	if run.Status != model.FpRunStatusRunning {
		return nil
	}
	var record AuditRecord
	if run.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(run.LayerResults), &record); err != nil {
			return fmt.Errorf("fingerprint: decode the record of run %d: %w", runID, err)
		}
	}
	edit(&record)
	text, err := common.Marshal(record)
	if err != nil {
		return err
	}
	return model.UpdateFpRunTx(tx, runID, map[string]any{"layer_results": string(text)})
}

// send makes one attempt of req on exec with the request deadline.
func (rc *auditRunCtx) send(exec ProbeExecutor, req ProbeRequest) (ProbeResponse, error) {
	ctx, cancel := context.WithTimeout(rc.tick.ctx, rc.requestTimeout())
	defer cancel()
	return exec.Do(ctx, req)
}

// resultRow is the probe result of an answered slot; the layer fills in
// Valid, AnswerNorm, Match, Category and RankU.
func (rc *auditRunCtx) resultRow(row model.FpRunRequest, resp ProbeResponse) model.FpProbeResult {
	usage := resp.Usage
	return model.FpProbeResult{
		RunId:           rc.run.Id,
		Layer:           row.Layer,
		Source:          rc.source,
		ProbeId:         row.ProbeId,
		Round:           row.Round,
		SampleIdx:       row.SampleIdx,
		RequestIdx:      row.Seq,
		Match:           model.FpMatchNotApplicable,
		InputTokens:     tokenColumn(usage.Input),
		OutputTokens:    tokenColumn(usage.Output),
		CachedTokens:    tokenColumn(usage.Cached),
		ReasoningTokens: tokenColumn(usage.Reasoning),
		TtftMs:          int(resp.TTFT.Milliseconds()),
		LatencyMs:       int(resp.Latency.Milliseconds()),
		Envelope:        resp.Envelope,
		CreatedAt:       rc.tick.now(),
	}
}

// outcomeFields are the columns of an attempt's outcome. A retry puts the
// row back to planned at out.DueAt; failure_class holds the request's
// failure class, or for an answered row the answer's invalid reason.
func outcomeFields(out SlotOutcome, resp ProbeResponse, err error, now int64, invalid string) map[string]any {
	requestID := resp.Headers["x-oneapi-request-id"]
	if len(requestID) > siteRequestIDMaxBytes || !utf8.ValidString(requestID) {
		requestID = ""
	}
	fields := map[string]any{"http_status": resp.Status, "usage_state": UsageStateOf(resp, err), "site_request_id": requestID}
	class := string(out.Class)
	if out.Class == FailureNone {
		class = invalid
	}
	fields["failure_class"] = class
	switch out.Action {
	case SlotRetry:
		fields["status"], fields["due_at"] = model.FpRunRequestStatusPlanned, out.DueAt
	case SlotRecord:
		fields["status"], fields["done_at"] = model.FpRunRequestStatusAnswered, now
	default:
		fields["status"], fields["done_at"] = model.FpRunRequestStatusFailed, now
	}
	return fields
}

// slotDeadline is the retry deadline of a planned row.
func (rc *auditRunCtx) slotDeadline(row model.FpRunRequest, firstSent int64) int64 {
	return SlotDeadline(row, rc.record.WindowStart, rc.record.WindowEnd, rc.suite, firstSent)
}

// noteOutcome counts an attempt's class for the run: a 429 may pause it
// and a stop class stops it.
func (rc *auditRunCtx) noteOutcome(out SlotOutcome, status int) {
	now := rc.tick.now()
	if out.Class == FailureRateLimited {
		rc.rateLimited(now)
	}
	if out.Action == SlotStop {
		detail := StopDetail{Origin: rc.origin.Origin, Reason: string(out.Class)}
		if rc.account != nil {
			detail.Account, detail.Group = rc.account.Id, rc.account.AccountGroup
		}
		rc.stop(out.Stop, detail, out.Class, status)
	}
}

// l1Counter is the free counting endpoint a drift run recounts an L1 row
// on (dr §13.1): the reference's, when the baseline's L1 vector was counted
// there. Otherwise nil, and the row's count is read from an answer's usage.
func (rc *auditRunCtx) l1Counter(row model.FpRunRequest) TokenCounter {
	if !rc.l1Counted(row) {
		return nil
	}
	counter, _ := rc.exec.(TokenCounter)
	return counter
}

// l1Counted reports whether row is a drift run's L1 recount on the free
// counting endpoint; it needs no executor, so a finalize can charge a lost
// count nothing.
func (rc *auditRunCtx) l1Counted(row model.FpRunRequest) bool {
	return row.Layer == LayerL1 && rc.run.Kind == model.FpRunKindDrift && rc.data.L1 != nil && rc.data.L1.Method == l1MethodCount
}

// dispatchSimple sends one L1, KBF or FC slot (dr §7.1-§7.3), classifies
// the outcome and writes it with its charge. A drift run's L1 recount on
// the free counting endpoint (l1Counter) is charged nothing.
func (t *auditTick) dispatchSimple(rc *auditRunCtx, row model.FpRunRequest, state *slotState) {
	attempt := row.Attempts + 1
	req, err := rc.request(row)
	if err != nil {
		t.failSlot(rc, row, err)
		return
	}
	counter := rc.l1Counter(row)
	worst := worstAmount(req, rc.price)
	if counter != nil {
		worst = Amount{}
	}
	claimed, err := rc.claim(row.Id, attempt, rc.probeSide(), worst, false)
	if err != nil || !claimed {
		t.fail(err)
		return
	}
	state.claimed = attempt
	var resp ProbeResponse
	var sendErr error
	charge := RequestCharge{PriceBasis: rc.price.Basis}
	if counter != nil {
		ctx, cancel := context.WithTimeout(t.ctx, rc.requestTimeout())
		n, err := counter.CountInputTokens(ctx, req)
		cancel()
		var rejected *UpstreamError
		switch {
		case err == nil:
			resp = ProbeResponse{Status: http.StatusOK, RequestSent: true}
			resp.Usage.Input = &n
		case errors.As(err, &rejected):
			resp = ProbeResponse{Status: rejected.Status, RequestSent: true, Error: rejected}
		default:
			sendErr = err
		}
	} else {
		resp, sendErr = rc.send(rc.exec, req)
		charge = ChargeOf(req, resp, sendErr, rc.price)
		if rc.probeSide() == BudgetSideReference {
			// A drift check's request goes to the reference.
			charge = ReferenceChargeOf(req, resp, sendErr, rc.price)
		}
	}
	now := t.now()
	class := ClassifyE2EFailure(resp, sendErr)
	deadline := rc.slotDeadline(row, 0)
	maxAttempts := rc.suite.Schedule.MaxAttempts
	out := ClassifySlotOutcome(class, resp.Status, attempt, maxAttempts, now, deadline, t.jitter(retryJitterSeconds))
	var result *model.FpProbeResult
	invalid := ""
	if out.Action == SlotRecord {
		r := rc.resultRow(row, resp)
		switch row.Layer {
		case LayerL1:
			answer := ReadL1Answer(resp, sendErr, rc.suite.L1)
			if counter != nil {
				// A count has no answer text: it is valid when positive.
				answer = AuditAnswer{}
				if *resp.Usage.Input <= 0 {
					answer.Invalid = AuditInvalidUsage
				}
			}
			if answer.Invalid != "" {
				invalid = answer.Invalid
				if retry := RetryInvalidAnswer(attempt, maxAttempts, now, deadline, t.jitter(retryJitterSeconds)); retry.Action == SlotRetry {
					out = retry
					break
				}
			}
			r.Valid = answer.Invalid == ""
		case LayerKBF:
			answer := ReadKBFAnswer(resp, sendErr, rc.kbf[row.ProbeId])
			invalid = answer.Invalid
			r.Valid, r.AnswerNorm, r.Match = answer.Invalid == "", answer.Number.Norm, matchFlag(answer.Match)
			if !r.Valid {
				r.Match = model.FpMatchNotApplicable
			}
		case LayerFC:
			answer := ReadFCAnswer(resp, sendErr, rc.fc[row.ProbeId])
			invalid = answer.Invalid
			r.Valid = answer.Invalid == ""
			if r.Valid {
				r.AnswerNorm, r.Category = probe.NormalizeFCAnswer(answer.Text), answer.Category
			}
		}
		if out.Action == SlotRecord {
			result = &r
		}
	}
	fields := outcomeFields(out, resp, sendErr, now, invalid)
	edit := rc.usageEdit(row, resp, sendErr, out)
	if counter != nil {
		fields["usage_state"], edit = model.FpUsageNone, nil
	}
	done, err := rc.complete(row.Id, attempt, rc.probeSide(), charge, true, fields, result, edit)
	if err != nil {
		t.fail(err)
		return
	}
	state.claimed = 0
	if done && out.Action == SlotRecord {
		t.answered.Add(1)
	}
	rc.noteOutcome(out, resp.Status)
}

// Failure classes of a filler row that was not sent: its item was wiped, or
// it did not fit the run's reservation (GuardFillerRequest).
const (
	failureFillerUnavailable FailureClass = "filler_unavailable"
	failureBudgetSkipped     FailureClass = "budget_skipped"
)

// errFillerUnavailable is the request error of a filler whose item is gone.
var errFillerUnavailable = errors.New("fingerprint: the filler item is no longer stored")

// dispatchFiller sends one filler (spec §7.1) the way a probe is sent: the
// run's executor and spec, the planned stream flag, request errors retried
// up to MaxAttempts, and the account stop rules of noteOutcome. Its claim
// passes GuardFillerRequest, which never extends the reservation: a refused
// filler fails budget_skipped unsent and the run goes on. It is charged at
// list price on the audited side and is no probe: no result row, no usage
// or record edit, no probes_sent. Its answer is discarded, an invalid one
// or a content refusal included. A filler whose item was wiped fails
// filler_unavailable unsent.
func (t *auditTick) dispatchFiller(rc *auditRunCtx, row model.FpRunRequest, state *slotState) {
	attempt := row.Attempts + 1
	req, err := rc.request(row)
	if errors.Is(err, errFillerUnavailable) {
		t.fail(rc.abandonChild(row.Id, row.Attempts, string(failureFillerUnavailable)))
		return
	}
	if err != nil {
		t.failSlot(rc, row, err)
		return
	}
	worst := worstAmount(req, rc.price)
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockFpRunBudget(tx, rc.run.Id); err != nil {
			return err
		}
		claimed, err := model.ClaimFpRunRequest(tx, row.Id, attempt, t.now())
		if err != nil {
			return err
		}
		if !claimed {
			return errSlotLost
		}
		granted, err := GuardFillerRequest(tx, rc.run.Id, worst)
		if err != nil {
			return err
		}
		if !granted {
			return errBudgetRefused
		}
		return nil
	})
	switch {
	case errors.Is(err, errBudgetRefused):
		t.fail(rc.abandonChild(row.Id, row.Attempts, string(failureBudgetSkipped)))
		return
	case errors.Is(err, errSlotLost):
		return
	case err != nil:
		t.fail(err)
		return
	}
	t.sent.Add(1)
	state.claimed = attempt
	resp, sendErr := rc.send(rc.exec, req)
	charge := ChargeOf(req, resp, sendErr, rc.price)
	now := t.now()
	out := ClassifySlotOutcome(ClassifyE2EFailure(resp, sendErr), resp.Status, attempt, rc.suite.Schedule.MaxAttempts, now,
		rc.slotDeadline(row, 0), t.jitter(retryJitterSeconds))
	fields := outcomeFields(out, resp, sendErr, now, "")
	if _, err := rc.complete(row.Id, attempt, BudgetSideAudited, charge, false, fields, nil, nil); err != nil {
		t.fail(err)
		return
	}
	state.claimed = 0
	rc.noteOutcome(out, resp.Status)
}

// usageEdit is the record update of the usage_inconsistent rule (dr §7.6)
// for a recorded answer: when the baseline has a token framing, the
// answer's text is counted in memory, never stored, and only the eligible
// and mismatched counts are kept.
func (rc *auditRunCtx) usageEdit(row model.FpRunRequest, resp ProbeResponse, err error, out SlotOutcome) func(*AuditRecord) {
	if out.Action != SlotRecord || auditTokenFraming == nil || rc.data.L3 == nil {
		return nil
	}
	count, framed := auditTokenFraming(rc.data, rc.def.Suite.Passive)
	if !framed {
		return nil
	}
	text, invalid := AnswerText(resp, err)
	sample := UsageSample{Valid: invalid == "", UsageState: UsageStateOf(resp, err), Usage: resp.Usage, Text: text}
	check := CheckUsageConsistency([]UsageSample{sample}, true, count, rc.data.L3.Reasoning, rc.suite.Purity)
	if check.Eligible == 0 {
		return nil
	}
	return func(r *AuditRecord) {
		r.L3.FramingOK = 1
		r.L3.Eligible += check.Eligible
		r.L3.Mismatched += check.Mismatched
	}
}

// finalizeComplete finalizes the runs that are complete or stopped, and the
// runs root cancelled while they ran. A failed finalize leaves the run
// running; the third in a row fails it without a log entry (dr §6.6).
func (t *auditTick) finalizeComplete(runs []model.FpRun, contexts map[int64]*auditRunCtx) {
	ids := make([]int64, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, run.Id)
	}
	cancelled, err := model.ListFpRunsCancelledWhileRunning([]string{t.kind}, auditRunListLimit)
	if err != nil {
		t.fail(err)
	}
	for _, run := range cancelled {
		ids = append(ids, run.Id)
	}
	for i, id := range ids {
		if t.ctx.Err() != nil {
			return
		}
		complete, err := t.runComplete(id, contexts[id])
		if err != nil {
			t.fail(err)
			continue
		}
		if !complete {
			continue
		}
		finalized, err := finalizeAuditRun(t.ctx, id, "", false)
		if err != nil {
			t.fail(fmt.Errorf("finalize run %d: %w", id, err))
			t.finalizeFailed(id)
			continue
		}
		if !finalized {
			// Another node finalized the run first.
			continue
		}
		t.summary.RunsFinalized++
		t.afterFinalize(id)
		if t.report != nil {
			t.report(i+1, len(ids))
		}
	}
}

// afterFinalize runs the post-audit pipeline of an e2e or confirm run this
// tick finalized, after its transaction committed: only a run that
// succeeded outside the lab (a stopped run never enters it, dr §8.2).
func (t *auditTick) afterFinalize(runID int64) {
	if afterAudit == nil || (t.kind != model.FpRunKindE2E && t.kind != model.FpRunKindConfirm) {
		return
	}
	run, err := model.GetFpRun(runID)
	if err != nil {
		t.fail(err)
		return
	}
	if run.Status != model.FpRunStatusSucceeded || run.NetworkPolicy == model.FpNetworkPolicyLab {
		return
	}
	if err := afterAudit(t.ctx, runID); err != nil {
		t.fail(fmt.Errorf("post-audit pipeline of run %d: %w", runID, err))
	}
}

// runComplete reports whether a run is ready to finalize (dr §6.6): it was
// stopped or root cancelled it, its slots are done (auditSlotsDone), or its
// window ended more than the grace ago. A LINEUP layer short of k valid
// turns gets its conditional spare first.
func (t *auditTick) runComplete(runID int64, rc *auditRunCtx) (bool, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return false, err
	}
	switch {
	case run.Status == model.FpRunStatusCancelled:
		return run.Result == "" && run.StartedAt > 0, nil
	case run.Status != model.FpRunStatusRunning:
		return false, nil
	}
	if p := decodeAuditProgress(run); p.Stopped != "" {
		return true, nil
	}
	now := t.now()
	if now > run.WindowEnd+auditGraceSeconds(int64(max(t.s.AuditRequestTimeoutSeconds, 1))) {
		return true, nil
	}
	rows, err := model.ListFpRunRequests(runID)
	if err != nil {
		return false, err
	}
	var record AuditRecord
	if run.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(run.LayerResults), &record); err != nil {
			// The finalize fails on it and counts the failure.
			return true, nil
		}
	}
	turns := 0
	if version, err := model.GetFpMethodVersion(run.MethodVersion); err == nil && version != nil {
		if def, err := LoadMethodDefinition(version); err == nil {
			turns = def.Suite.Lineup.Turns
		}
	}
	done, spare := auditSlotsDone(rows, record, turns)
	switch {
	case done:
		return true, nil
	case spare == nil:
		return false, nil
	case rc != nil && rc.isStopped():
		return true, nil
	}
	if _, err := model.ActivateFpRunRequest(spare.Id, now); err != nil {
		return false, err
	}
	return false, nil
}

// auditGraceSeconds is how long after its window's end a run waits for
// its last slots (dr §6.6), for a request timeout of timeout seconds.
func auditGraceSeconds(timeout int64) int64 {
	return max(int64(auditGraceMinSeconds), 2*timeout)
}

// auditSlotsDone reports whether the slots of a running run are done (dr
// §6.6): every further call of a compound slot and every non-conditional
// planned row has an outcome, and no conditional LINEUP spare is still
// needed (none is left, or the record holds turns valid turns). Otherwise
// spare is the spare to activate next, or nil while slots are still out.
func auditSlotsDone(rows []model.FpRunRequest, record AuditRecord, turns int) (done bool, spare *model.FpRunRequest) {
	var spares []model.FpRunRequest
	for _, r := range rows {
		pending := r.Status == model.FpRunRequestStatusPlanned || r.Status == model.FpRunRequestStatusSent
		switch {
		case r.ParentSeq == 0 && r.Conditional && r.Status == model.FpRunRequestStatusPlanned:
			spares = append(spares, r)
		case pending:
			return false, nil
		}
	}
	if len(spares) == 0 {
		return true, nil
	}
	valid := 0
	if record.Lineup != nil {
		for _, turn := range record.Lineup.Turns {
			if turn.Valid {
				valid++
			}
		}
	}
	if valid >= turns {
		return true, nil
	}
	return false, &spares[0]
}

// finalizeFailed counts a failed finalize of a run in its progress; the
// third consecutive one fails the run internal_error, without a log entry:
// the maintenance replay logs it later (dr §6.6, §8.6).
func (t *auditTick) finalizeFailed(runID int64) {
	run, err := model.GetFpRun(runID)
	if err != nil || run.Status != model.FpRunStatusRunning {
		t.fail(err)
		return
	}
	failures := 0
	err = model.TouchFpRun(runID, t.now(), func(stored string) (string, error) {
		p := decodeAuditProgress(&model.FpRun{Progress: stored})
		p.FinalizeFailures++
		failures = p.FinalizeFailures
		text, err := common.Marshal(p)
		return string(text), err
	})
	if err != nil || failures < auditFinalizeMaxFailures {
		t.fail(err)
		return
	}
	common.SysError(common.LogText("fingerprint audit run %d (%s) model %s failed after three finalize attempts", run.Id, run.Kind, run.ModelKey))
	t.fail(failAuditRun(runID, t.now()))
}
