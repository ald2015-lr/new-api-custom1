package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	// systemTaskRunnerIdleInterval is the fallback poll interval used to pick up
	// tasks created on other nodes and mark expired leases failed.
	systemTaskRunnerIdleInterval = 15 * time.Second
	// systemTaskLockTTL is the lease of a running task. It is renewed every
	// systemTaskRenewInterval, sooner after a renewal that failed. A renewal
	// that hangs is given up after systemTaskRenewTimeout. The run ends
	// systemTaskLeaseMargin before the lease does, so that it is over when
	// another node may start.
	systemTaskLockTTL       = 60 * time.Second
	systemTaskRenewInterval = systemTaskLockTTL / 3
	systemTaskRenewTimeout  = 8 * time.Second
	systemTaskRenewRetry    = 3 * time.Second
	systemTaskLeaseMargin   = 10 * time.Second

	logCleanupBatchSize = 2000
	// logCleanupMaxBatchSize keeps one DELETE, and what it locks, small.
	logCleanupMaxBatchSize = 5000
	logCleanupAttempts     = 5

	// systemTaskSchedulerInterval throttles how often the scheduler/stale-lock
	// pass runs, independent of how often the runner wakes to claim tasks.
	systemTaskSchedulerInterval = 15 * time.Second
	systemTaskStaleLockInterval = 30 * time.Second
)

// SystemTaskHandler executes a claimed task of a specific type. Run owns the
// task lifecycle from claim to terminal state: it MUST call
// model.FinishSystemTask (succeeded/failed) before returning and MUST honor
// ctx cancellation on shutdown or loss of the per-type lock.
type SystemTaskHandler interface {
	Type() string
	Run(ctx context.Context, task *model.SystemTask, runnerID string)
}

type periodicSystemTaskHandler interface {
	SystemTaskHandler
	Enabled() bool
}

// ScheduledSystemTaskHandler waits a fixed interval after the last run finishes.
type ScheduledSystemTaskHandler interface {
	periodicSystemTaskHandler
	Interval() time.Duration
	NewPayload() any
}

// A handler with multiple schedules can combine due work under one task lease.
// The latest row is shared by all schedulers and survives history cleanup.
type plannedSystemTaskHandler interface {
	periodicSystemTaskHandler
	NextRun(latest *model.SystemTask, now int64) (payload any, due bool)
}

var (
	systemTaskHandlersMu sync.RWMutex
	systemTaskHandlers   = map[string]SystemTaskHandler{}
)

// RegisterSystemTaskHandler registers a handler keyed by its Type(). It must be
// called before StartSystemTaskRunner (or any time, since the runner snapshots
// the registry every pass). Re-registering a type replaces the previous handler.
func RegisterSystemTaskHandler(h SystemTaskHandler) {
	if h == nil {
		return
	}
	systemTaskHandlersMu.Lock()
	defer systemTaskHandlersMu.Unlock()
	systemTaskHandlers[h.Type()] = h
}

func registeredSystemTaskHandlers() []SystemTaskHandler {
	systemTaskHandlersMu.RLock()
	defer systemTaskHandlersMu.RUnlock()
	handlers := make([]SystemTaskHandler, 0, len(systemTaskHandlers))
	for _, h := range systemTaskHandlers {
		handlers = append(handlers, h)
	}
	return handlers
}

// logCleanupHandler wraps the existing on-demand log cleanup task as a
// registered (non-scheduled) handler. It is created via StartLogCleanupTask.
type logCleanupHandler struct{}

func (logCleanupHandler) Type() string { return model.SystemTaskTypeLogCleanup }

func (logCleanupHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	runLogCleanupTask(ctx, task, runnerID)
}

func init() {
	RegisterSystemTaskHandler(logCleanupHandler{})
}

type LogCleanupPayload struct {
	TargetTimestamp int64 `json:"target_timestamp"`
	BatchSize       int   `json:"batch_size"`
}

type LogCleanupState struct {
	Total     int64 `json:"total"`
	Processed int64 `json:"processed"`
	Progress  int   `json:"progress"`
	Remaining int64 `json:"remaining"`
}

type LogCleanupResult struct {
	DeletedCount int64 `json:"deleted_count"`
}

var (
	systemTaskRunner struct {
		mu      sync.Mutex
		cancel  context.CancelCauseFunc
		done    chan struct{}
		stopped bool
	}
	// systemTaskWakeup signals the runner to check for runnable tasks
	// immediately instead of waiting for the idle poll. Buffered so a signal
	// raised while the runner is busy is not lost and is handled on the next loop.
	systemTaskWakeup = make(chan struct{}, 1)
)

// notifySystemTaskRunner wakes the runner without blocking. If a wakeup is
// already pending it is a no-op, which is fine since one pass drains all work.
func notifySystemTaskRunner() {
	select {
	case systemTaskWakeup <- struct{}{}:
	default:
	}
}

func StartSystemTaskRunner() {
	systemTaskRunner.mu.Lock()
	defer systemTaskRunner.mu.Unlock()
	if !common.IsMasterNode || systemTaskRunner.stopped || systemTaskRunner.done != nil {
		return
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan struct{})
	systemTaskRunner.cancel, systemTaskRunner.done = cancel, done
	runnerID := fmt.Sprintf("%s-%s", common.NodeName, common.GetRandomString(8))
	gopool.Go(func() {
		defer close(done)
		// Only this goroutine dispatches handlers. Join them after the final
		// claim pass, even if the shutdown caller has already timed out.
		var handlers sync.WaitGroup
		defer handlers.Wait()
		logger.LogInfo(ctx, common.LogText("system task runner started: runner=%s idle_interval=%s", runnerID, systemTaskRunnerIdleInterval))

		ticker := time.NewTicker(systemTaskRunnerIdleInterval)
		defer ticker.Stop()
		var lastScheduler, lastStaleLockCleanup time.Time
		for ctx.Err() == nil {
			// Wakeups claim immediately without re-running the slower scheduler
			// and stale-lock cleanup on every pass.
			now := time.Now()
			if now.Sub(lastStaleLockCleanup) >= systemTaskStaleLockInterval {
				lastStaleLockCleanup = now
				if err := model.ExpireStaleSystemTaskLocks(common.GetTimestamp()); err != nil {
					logger.LogWarn(ctx, common.LogText("system task stale lock cleanup failed: %v", err))
				}
			}
			if ctx.Err() == nil && now.Sub(lastScheduler) >= systemTaskSchedulerInterval {
				lastScheduler = now
				runSystemTaskScheduler()
			}
			runSystemTaskClaimPass(ctx, runnerID, &handlers)
			if ctx.Err() != nil {
				return
			}
			finishAppliedSyncTasks()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-systemTaskWakeup:
			}
		}
	})
}

// StopSystemTaskRunner stops new claims and joins handlers, including their
// final settlement. A later caller can still join after a timeout. A handler
// that ends gives back its lease; otherwise nobody could run the task, a pass
// that polls tasks for example, until a minute after the next start.
func StopSystemTaskRunner(ctx context.Context) error {
	systemTaskRunner.mu.Lock()
	systemTaskRunner.stopped = true
	if systemTaskRunner.cancel != nil {
		systemTaskRunner.cancel(errors.New("the server is stopping"))
	}
	done := systemTaskRunner.done
	systemTaskRunner.mu.Unlock()
	if done == nil {
		return nil
	}

	return common.WaitForShutdown(ctx, done)
}

func StartLogCleanupTask(targetTimestamp int64) (*model.SystemTask, error) {
	if targetTimestamp <= 0 {
		return nil, errors.New("target timestamp is required")
	}

	activeTask, err := model.GetActiveSystemTask(model.SystemTaskTypeLogCleanup)
	if err != nil {
		return nil, err
	}
	if activeTask != nil {
		return activeTask, nil
	}

	payload := LogCleanupPayload{
		TargetTimestamp: targetTimestamp,
		BatchSize:       logCleanupBatchSize,
	}
	state := LogCleanupState{}
	task, err := model.CreateSystemTask(model.SystemTaskTypeLogCleanup, payload, state)
	if err != nil {
		activeTask, activeErr := model.GetActiveSystemTask(model.SystemTaskTypeLogCleanup)
		if activeErr == nil && activeTask != nil {
			return activeTask, nil
		}
		return nil, err
	}
	notifySystemTaskRunner()
	return task, nil
}

// EnqueueSystemTask creates an on-demand task of the given type. The returned
// bool is true only when a new pending row was created; false means an active
// task of the same type already exists and was returned.
func EnqueueSystemTask(taskType string, payload any) (*model.SystemTask, bool, error) {
	activeTask, err := model.GetActiveSystemTask(taskType)
	if err != nil {
		return nil, false, err
	}
	if activeTask != nil {
		return activeTask, false, nil
	}

	task, err := model.CreateSystemTask(taskType, payload, nil)
	if err != nil {
		activeTask, activeErr := model.GetActiveSystemTask(taskType)
		if activeErr == nil && activeTask != nil {
			return activeTask, false, nil
		}
		return nil, false, err
	}
	notifySystemTaskRunner()
	return task, true, nil
}

// runSystemTaskClaimPass tries to claim one pending task per registered type
// and dispatches each claimed task in its own goroutine so a long-running
// handler (e.g. channel test) never blocks another type (e.g. log cleanup).
func runSystemTaskClaimPass(ctx context.Context, runnerID string, running *sync.WaitGroup) {
	if ctx.Err() != nil {
		return
	}
	handlers := registeredSystemTaskHandlers()
	taskTypes := make([]string, 0, len(handlers))
	for _, handler := range handlers {
		taskTypes = append(taskTypes, handler.Type())
	}
	pendingTasks, err := model.FindEarliestPendingSystemTasks(taskTypes)
	if err != nil {
		logger.LogWarn(context.Background(), common.LogText("system task runner query failed: %v", err))
		return
	}
	for _, handler := range handlers {
		if ctx.Err() != nil {
			return
		}
		task := pendingTasks[handler.Type()]
		if task == nil {
			continue
		}
		leaseEnd := time.Now().Add(systemTaskLockTTL)
		claimedTask, claimed, err := model.ClaimSystemTask(task.ID, handler.Type(), runnerID, systemTaskLockUntil())
		if err != nil {
			logger.LogWarn(context.Background(), common.LogText("system task claim failed: %v", err))
			continue
		}
		if !claimed {
			continue
		}
		// A claim already in SQL at cancellation still belongs to this runner.
		running.Add(1)
		gopool.Go(func() {
			defer running.Done()
			runWithLeaseHeartbeat(ctx, claimedTask, runnerID, leaseEnd, func(ctx context.Context) {
				handler.Run(ctx, claimedTask, runnerID)
			})
		})
	}
}

// runSystemTaskScheduler creates a new task row for each enabled scheduled
// handler whose interval has elapsed since its last run and that has no active
// row. The task active_key unique index deduplicates concurrent creation while
// the per-type lock guarantees only one runner executes the task.
func runSystemTaskScheduler() {
	now := common.GetTimestamp()
	handlers := registeredSystemTaskHandlers()
	scheduledHandlers := make([]periodicSystemTaskHandler, 0, len(handlers))
	taskTypes := make([]string, 0, len(handlers))
	for _, handler := range handlers {
		scheduled, ok := handler.(periodicSystemTaskHandler)
		if !ok || !scheduled.Enabled() {
			continue
		}
		scheduledHandlers = append(scheduledHandlers, scheduled)
		taskTypes = append(taskTypes, scheduled.Type())
	}
	latestTasks, err := model.GetLatestSystemTasks(taskTypes)
	if err != nil {
		logger.LogWarn(context.Background(), common.LogText("system task scheduler query failed: %v", err))
		return
	}
	for _, scheduled := range scheduledHandlers {
		latest := latestTasks[scheduled.Type()]
		if latest != nil && (latest.Status == model.SystemTaskStatusPending || latest.Status == model.SystemTaskStatusRunning) {
			continue
		}
		var createErr error
		switch handler := scheduled.(type) {
		case plannedSystemTaskHandler:
			payload, due := handler.NextRun(latest, now)
			if !due {
				continue
			}
			createErr = model.CreatePlannedSystemTask(handler.Type(), payload, latest)
			if errors.Is(createErr, model.ErrSystemTaskPlanStale) {
				continue // replan from the newer run on the next pass
			}
		case ScheduledSystemTaskHandler:
			if latest != nil && now-latest.UpdatedAt < int64(handler.Interval().Seconds()) {
				continue
			}
			_, createErr = model.CreateSystemTask(handler.Type(), handler.NewPayload(), nil)
		default:
			continue
		}
		if createErr != nil {
			activeTask, activeErr := model.GetActiveSystemTask(scheduled.Type())
			if activeErr == nil && activeTask != nil {
				continue
			}
			if activeErr != nil {
				logger.LogWarn(context.Background(), common.LogText("system task scheduler active lookup failed: type=%s err=%v", scheduled.Type(), activeErr))
			}
			logger.LogWarn(context.Background(), common.LogText("system task scheduler create failed: type=%s err=%v", scheduled.Type(), createErr))
			continue
		}
	}
}

// runWithLeaseHeartbeat renews the per-type lock while fn runs. The TTL is a
// crash-detection window, not a task time limit: an arbitrarily long handler
// stays alive as long as the lease, which ends at leaseEnd, is renewed in time.
func runWithLeaseHeartbeat(parent context.Context, task *model.SystemTask, runnerID string, leaseEnd time.Time, fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	defer func() {
		cancel(nil)
		<-done
	}()
	go func() {
		defer close(done)
		err := keepSystemTaskLease(ctx, leaseEnd, func(ctx context.Context) error {
			return model.RenewSystemTaskLock(ctx, task.TaskID, runnerID, systemTaskLockUntil())
		})
		if err != nil {
			err = fmt.Errorf("the lease of the task was not renewed in time: %w", err)
			logger.LogWarn(context.Background(), common.LogText("system task %s stops: %v", task.TaskID, err))
			cancel(err)
		}
	}()
	fn(ctx)
}

// keepSystemTaskLease renews the lease until ctx ends. It returns an error
// when the lease is lost, or will be over soon: a renewal that fails or hangs
// is tried again as long as the last successful one lasts.
func keepSystemTaskLease(ctx context.Context, leaseEnd time.Time, renew func(ctx context.Context) error) error {
	// Claiming the task may have taken a while already.
	wait := min(systemTaskRenewInterval, time.Until(leaseEnd)-systemTaskLeaseMargin-systemTaskRenewTimeout)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		begin := time.Now()
		stop := leaseEnd.Add(-systemTaskLeaseMargin)
		limit := min(systemTaskRenewTimeout, stop.Sub(begin))
		renewCtx, cancel := context.WithTimeout(ctx, limit)
		err := renew(renewCtx)
		cancel()
		switch {
		case err == nil:
			leaseEnd = begin.Add(systemTaskLockTTL)
			wait = systemTaskRenewInterval
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, model.ErrSystemTaskLockLost), !time.Now().Add(systemTaskRenewRetry).Before(stop):
			return err
		default:
			wait = systemTaskRenewRetry
		}
	}
}

// Pauses of the log cleanup. Tests lower them.
var (
	// logCleanupPause lets the other statements of the usage logs through.
	logCleanupPause = 100 * time.Millisecond
	// logCleanupRetryPause is the pause after the first failure of a step; it
	// grows with each further one.
	logCleanupRetryPause = 3 * time.Second
	logCleanupStateEvery = 2 * time.Second
)

// logCleanupStep runs one step of the cleanup, up to logCleanupAttempts times
// when it fails: over an unreliable line a run of hours meets an error sooner
// or later. Every step may run twice; only ClickHouse goes on with a DELETE
// whose answer was lost, and a second one would do all the work again.
func logCleanupStep(ctx context.Context, task *model.SystemTask, step func() (int64, error)) (int64, error) {
	for attempt := 1; ; attempt++ {
		result, err := step()
		if ctx.Err() != nil {
			return result, context.Cause(ctx)
		}
		if err == nil || attempt == logCleanupAttempts || errors.Is(err, model.ErrSystemTaskLockLost) || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			return result, err
		}
		logger.LogWarn(context.Background(), common.LogText("system task %s: attempt %d of %d failed: %v", task.TaskID, attempt, logCleanupAttempts, err))
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt) * logCleanupRetryPause):
		}
	}
}

func runLogCleanupTask(ctx context.Context, task *model.SystemTask, runnerID string) {
	payload := LogCleanupPayload{}
	if err := task.DecodePayload(&payload); err != nil {
		failSystemTask(task, runnerID, err)
		return
	}
	if payload.TargetTimestamp <= 0 {
		failSystemTask(task, runnerID, errors.New("target timestamp is required"))
		return
	}
	// Tasks of older versions were stored with smaller batches.
	batchSize := min(max(payload.BatchSize, logCleanupBatchSize), logCleanupMaxBatchSize)

	state := LogCleanupState{}
	if err := task.DecodeState(&state); err != nil {
		failSystemTask(task, runnerID, err)
		return
	}
	// The progress is only shown: a failure to save it is not one of the
	// cleanup. Whether this node may go on is up to the lease, which ends ctx.
	var savedAt time.Time
	saveState := func() {
		if time.Since(savedAt) >= logCleanupStateEvery {
			savedAt = time.Now()
			_ = model.UpdateSystemTaskState(task.TaskID, runnerID, state)
		}
	}

	// Track whether the last pass deleted anything so a fresh recount that still
	// reports remaining rows resumes immediately instead of waiting for the lock
	// to expire. If a whole pass deletes nothing and the recount still finds
	// rows, they cannot be removed and we fail instead of busy-looping. Without
	// the recount a pass whose only DELETE lost its answer would look the same.
	progressed := true
	for {
		remaining, err := logCleanupStep(ctx, task, func() (int64, error) {
			return model.CountOldLog(ctx, payload.TargetTimestamp)
		})
		if err != nil {
			failSystemTask(task, runnerID, err)
			return
		}
		syncLogCleanupStateFromRemaining(&state, remaining)
		saveState()
		if state.Remaining == 0 {
			break
		}
		if !progressed {
			failSystemTask(task, runnerID, errors.New("no log rows were deleted"))
			return
		}

		progressed = false
		for state.Remaining > 0 {
			rowsAffected, err := logCleanupStep(ctx, task, func() (int64, error) {
				return model.DeleteOldLogBatch(ctx, payload.TargetTimestamp, batchSize)
			})
			if err != nil {
				failSystemTask(task, runnerID, err)
				return
			}
			if rowsAffected == 0 {
				break
			}
			progressed = true

			state.Processed += rowsAffected
			if state.Total < state.Processed {
				state.Total = state.Processed
			}
			if state.Remaining > rowsAffected {
				state.Remaining -= rowsAffected
			} else {
				state.Remaining = 0
			}
			state.Progress = logCleanupProgress(state.Processed, state.Total)
			saveState()
			select {
			case <-ctx.Done():
			case <-time.After(logCleanupPause):
			}
		}
	}

	state.Remaining = 0
	state.Progress = 100
	if state.Total < state.Processed {
		state.Total = state.Processed
	}
	savedAt = time.Time{}
	saveState()

	result := LogCleanupResult{DeletedCount: state.Processed}
	if _, err := logCleanupStep(ctx, task, func() (int64, error) {
		return 0, model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, result, "")
	}); err != nil {
		logSystemTaskLockError(ctx, task, err)
	}
}

func syncLogCleanupStateFromRemaining(state *LogCleanupState, remaining int64) {
	if state.Total <= 0 {
		state.Total = remaining
		state.Processed = 0
	} else {
		processedFromRemaining := state.Total - remaining
		if processedFromRemaining > state.Processed {
			state.Processed = processedFromRemaining
		}
	}
	if state.Processed < 0 {
		state.Processed = 0
	}
	state.Remaining = remaining
	state.Progress = logCleanupProgress(state.Processed, state.Total)
}

func logCleanupProgress(processed int64, total int64) int {
	if total <= 0 {
		return 100
	}
	if processed <= 0 {
		return 0
	}
	if processed >= total {
		return 100
	}
	return int(processed * 100 / total)
}

func systemTaskLockUntil() int64 {
	return common.GetTimestamp() + int64(systemTaskLockTTL.Seconds())
}

// SystemTaskProgress is the state shape used by handlers that report percentage
// progress (channel test, model update). The frontend reads the progress field
// (0-100) to render a per-task progress indicator.
type SystemTaskProgress struct {
	Total     int `json:"total"`
	Processed int `json:"processed"`
	Progress  int `json:"progress"`
}

// NewSystemTaskProgressReporter returns a throttled progress callback bound to a
// running task. Handlers call it with (processed, total) as they iterate work;
// it persists a {processed,total,progress} state at most once every ~2s, always
// emitting the first update and the final 100%.
// Lock-loss errors are ignored: the lease heartbeat cancels the handler ctx on
// loss, so progress writes are best-effort and never abort the run themselves.
// The returned func is single-goroutine only (call it from the handler loop).
func NewSystemTaskProgressReporter(task *model.SystemTask, runnerID string) func(processed, total int) {
	const minWriteInterval = 2 * time.Second
	var (
		lastWriteAt  time.Time
		lastProgress = -1
	)
	return func(processed, total int) {
		progress := 100
		if total > 0 {
			progress = processed * 100 / total
		}
		if progress < 0 {
			progress = 0
		} else if progress > 100 {
			progress = 100
		}

		if progress < 100 {
			if progress == lastProgress {
				return
			}
			if !lastWriteAt.IsZero() && time.Since(lastWriteAt) < minWriteInterval {
				return
			}
		}
		lastProgress = progress
		lastWriteAt = time.Now()

		state := SystemTaskProgress{Total: total, Processed: processed, Progress: progress}
		_ = model.UpdateSystemTaskState(task.TaskID, runnerID, state)
	}
}

func failSystemTask(task *model.SystemTask, runnerID string, err error) {
	logger.LogWarn(context.Background(), common.LogText("system task %s failed: %v", task.TaskID, err))
	if finishErr := model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusFailed, nil, common.PublicError(err).Error()); finishErr != nil {
		logger.LogWarn(context.Background(), common.LogText("system task %s failed to save failure state: %v", task.TaskID, finishErr))
	}
}

func logSystemTaskLockError(ctx context.Context, task *model.SystemTask, err error) {
	if errors.Is(err, model.ErrSystemTaskLockLost) {
		logger.LogWarn(ctx, common.LogText("system task %s lock lost", task.TaskID))
		return
	}
	logger.LogWarn(ctx, common.LogText("system task %s update failed: %v", task.TaskID, err))
}
