package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// withSystemTaskRegistry swaps the package registry for the given handlers for
// the duration of a test and restores the original registry afterward.
func withSystemTaskRegistry(t *testing.T, handlers ...SystemTaskHandler) {
	t.Helper()
	systemTaskHandlersMu.Lock()
	saved := systemTaskHandlers
	systemTaskHandlers = map[string]SystemTaskHandler{}
	for _, h := range handlers {
		systemTaskHandlers[h.Type()] = h
	}
	systemTaskHandlersMu.Unlock()
	t.Cleanup(func() {
		systemTaskHandlersMu.Lock()
		systemTaskHandlers = saved
		systemTaskHandlersMu.Unlock()
	})
}

type stubScheduledHandler struct {
	taskType string
	enabled  bool
	interval time.Duration
	onRun    func(ctx context.Context, task *model.SystemTask, runnerID string)
}

type stubSystemTaskRunResult struct {
	taskID   string
	taskType string
	err      error
}

func (h *stubScheduledHandler) Type() string { return h.taskType }

func (h *stubScheduledHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	if h.onRun != nil {
		h.onRun(ctx, task, runnerID)
	}
}

func (h *stubScheduledHandler) Enabled() bool           { return h.enabled }
func (h *stubScheduledHandler) Interval() time.Duration { return h.interval }
func (h *stubScheduledHandler) NewPayload() any         { return nil }

func countSystemTasks(t *testing.T, taskType string) int64 {
	t.Helper()
	var count int64
	require.NoError(t, model.DB.Model(&model.SystemTask{}).Where("type = ?", taskType).Count(&count).Error)
	return count
}

func TestSystemTaskSchedulerCreatesWhenDueAndDedups(t *testing.T) {
	truncate(t)

	handler := &stubScheduledHandler{taskType: "test_scheduled", enabled: true, interval: time.Minute}
	withSystemTaskRegistry(t, handler)

	runSystemTaskScheduler()
	require.Equal(t, int64(1), countSystemTasks(t, handler.taskType))

	// An active (pending) row already exists, so a second pass must not create
	// another row.
	runSystemTaskScheduler()
	require.Equal(t, int64(1), countSystemTasks(t, handler.taskType))

	// Finish the run; with a fresh updated_at the next run is not due yet.
	latest, err := model.GetLatestSystemTask(handler.taskType)
	require.NoError(t, err)
	require.NotNil(t, latest)
	_, claimed, err := model.ClaimSystemTask(latest.ID, handler.taskType, "runner-a", common.GetTimestamp()+60)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NoError(t, model.FinishSystemTask(latest.TaskID, "runner-a", model.SystemTaskStatusSucceeded, nil, ""))

	runSystemTaskScheduler()
	require.Equal(t, int64(1), countSystemTasks(t, handler.taskType))

	// Backdate the finished row beyond the interval -> the job becomes due again.
	require.NoError(t, model.DB.Model(&model.SystemTask{}).
		Where("task_id = ?", latest.TaskID).
		Update("updated_at", common.GetTimestamp()-120).Error)

	runSystemTaskScheduler()
	require.Equal(t, int64(2), countSystemTasks(t, handler.taskType))
}

func TestSystemTaskSchedulerSkipsDisabled(t *testing.T) {
	truncate(t)

	handler := &stubScheduledHandler{taskType: "test_disabled", enabled: false, interval: time.Minute}
	withSystemTaskRegistry(t, handler)

	runSystemTaskScheduler()
	assert.Equal(t, int64(0), countSystemTasks(t, handler.taskType))
}

func TestSystemTaskClaimPassDispatchesByType(t *testing.T) {
	truncate(t)

	ran := make(chan stubSystemTaskRunResult, 1)
	handler := &stubScheduledHandler{
		taskType: "test_dispatch",
		enabled:  true,
		interval: time.Minute,
		onRun: func(_ context.Context, task *model.SystemTask, runnerID string) {
			ran <- stubSystemTaskRunResult{
				taskType: task.Type,
				err:      model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, nil, ""),
			}
		},
	}
	withSystemTaskRegistry(t, handler)

	_, err := model.CreateSystemTask(handler.taskType, nil, nil)
	require.NoError(t, err)

	var running sync.WaitGroup
	defer running.Wait()
	runSystemTaskClaimPass(t.Context(), "runner-dispatch", &running)

	select {
	case got := <-ran:
		require.NoError(t, got.err)
		assert.Equal(t, handler.taskType, got.taskType)
	case <-time.After(2 * time.Second):
		t.Fatal("claimed task was not dispatched to its handler")
	}

	require.Eventually(t, func() bool {
		latest, err := model.GetLatestSystemTask(handler.taskType)
		return err == nil && latest != nil && latest.Status == model.SystemTaskStatusSucceeded
	}, 2*time.Second, 20*time.Millisecond)
}

func TestSystemTaskClaimPassDispatchesEarliestPendingByType(t *testing.T) {
	truncate(t)

	ran := make(chan stubSystemTaskRunResult, 2)
	handlerA := &stubScheduledHandler{
		taskType: "test_dispatch_a",
		enabled:  true,
		interval: time.Minute,
		onRun: func(_ context.Context, task *model.SystemTask, runnerID string) {
			ran <- stubSystemTaskRunResult{
				taskID: task.TaskID,
				err:    model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, nil, ""),
			}
		},
	}
	handlerB := &stubScheduledHandler{
		taskType: "test_dispatch_b",
		enabled:  true,
		interval: time.Minute,
		onRun: func(_ context.Context, task *model.SystemTask, runnerID string) {
			ran <- stubSystemTaskRunResult{
				taskID: task.TaskID,
				err:    model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, nil, ""),
			}
		},
	}
	withSystemTaskRegistry(t, handlerA, handlerB)

	firstA, err := model.CreateSystemTask(handlerA.taskType, nil, nil)
	require.NoError(t, err)
	secondTaskID, err := model.GenerateSystemTaskID()
	require.NoError(t, err)
	secondA := &model.SystemTask{
		TaskID: secondTaskID,
		Type:   handlerA.taskType,
		Status: model.SystemTaskStatusPending,
	}
	require.NoError(t, model.DB.Create(secondA).Error)
	firstB, err := model.CreateSystemTask(handlerB.taskType, nil, nil)
	require.NoError(t, err)

	var running sync.WaitGroup
	defer running.Wait()
	runSystemTaskClaimPass(t.Context(), "runner-dispatch", &running)

	got := map[string]bool{}
	for range 2 {
		select {
		case result := <-ran:
			require.NoError(t, result.err)
			got[result.taskID] = true
		case <-time.After(2 * time.Second):
			t.Fatal("claimed tasks were not dispatched to their handlers")
		}
	}

	assert.True(t, got[firstA.TaskID])
	assert.True(t, got[firstB.TaskID])
	assert.False(t, got[secondA.TaskID])

	require.Eventually(t, func() bool {
		reloaded, err := model.GetSystemTaskByTaskID(secondA.TaskID)
		return err == nil && reloaded != nil && reloaded.Status == model.SystemTaskStatusPending
	}, 2*time.Second, 20*time.Millisecond)
}

func TestEnqueueSystemTaskReportsCreatedAndExistingActive(t *testing.T) {
	truncate(t)

	first, created, err := EnqueueSystemTask("test_enqueue", map[string]bool{"manual": true})
	require.NoError(t, err)
	require.True(t, created)
	require.NotNil(t, first)

	existing, created, err := EnqueueSystemTask("test_enqueue", nil)
	require.NoError(t, err)
	require.False(t, created)
	require.NotNil(t, existing)
	assert.Equal(t, first.TaskID, existing.TaskID)

	_, claimed, err := model.ClaimSystemTask(first.ID, first.Type, "runner-a", common.GetTimestamp()+60)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NoError(t, model.FinishSystemTask(first.TaskID, "runner-a", model.SystemTaskStatusSucceeded, nil, ""))

	second, created, err := EnqueueSystemTask("test_enqueue", nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NotNil(t, second)
	assert.NotEqual(t, first.TaskID, second.TaskID)
}

// A renewal that fails says nothing about the lease: the run goes on as long as
// the last successful one lasts, and ends before another node may start.
func TestSystemTaskRunLastsAsLongAsItsLease(t *testing.T) {
	refused := errors.New("no connection")
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	fail := func(context.Context) error { return refused }
	renewed := func(context.Context) error { return nil }
	tests := []struct {
		name string
		// renewals are the answers to the renewals in turn, the last one to all
		// further ones.
		renewals []func(ctx context.Context) error
		want     error
		endsAt   time.Duration
	}{
		{name: "renewed", renewals: []func(context.Context) error{renewed}, endsAt: time.Hour},
		{name: "errors in between", renewals: []func(context.Context) error{fail, fail, renewed, hang, fail, renewed}, endsAt: time.Hour},
		{name: "lease lost", renewals: []func(context.Context) error{renewed, func(context.Context) error { return model.ErrSystemTaskLockLost }}, want: model.ErrSystemTaskLockLost, endsAt: 40 * time.Second},
		// The last renewal began after 20 s, so its lease ends after 80 s.
		{name: "database gone", renewals: []func(context.Context) error{renewed, fail}, want: refused, endsAt: 67 * time.Second},
		{name: "every renewal hangs", renewals: []func(context.Context) error{renewed, hang}, want: context.DeadlineExceeded, endsAt: 70 * time.Second},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				begin, renewal := time.Now(), 0
				err := keepSystemTaskLease(ctx, begin.Add(systemTaskLockTTL), func(ctx context.Context) error {
					answer := test.renewals[min(renewal, len(test.renewals)-1)]
					renewal++
					return answer(ctx)
				})
				require.ErrorIs(t, err, test.want)
				assert.Equal(t, test.endsAt, time.Since(begin).Round(time.Second))
			})
		})
	}
	t.Run("claiming took long", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			begin := time.Now()
			err := keepSystemTaskLease(t.Context(), begin.Add(5*time.Second), hang)
			require.Error(t, err)
			assert.Less(t, time.Since(begin), 5*time.Second)
		})
	})
}

func TestLogCleanupGoesOnAfterErrors(t *testing.T) {
	truncate(t)
	previousPause, previousRetryPause, previousStateEvery := logCleanupPause, logCleanupRetryPause, logCleanupStateEvery
	logCleanupPause, logCleanupRetryPause, logCleanupStateEvery = 0, time.Millisecond, time.Hour
	t.Cleanup(func() {
		logCleanupPause, logCleanupRetryPause, logCleanupStateEvery = previousPause, previousRetryPause, previousStateEvery
	})
	// The database fails the deletes and the savings of the progress whose
	// number is listed. The answers to the unanswered deletes are lost.
	failing, unanswered, deletes, savings := map[int]bool{}, map[int]bool{}, 0, 0
	undeletable := false
	require.NoError(t, model.DB.Callback().Delete().Before("gorm:delete").Register("test:fail_delete", func(tx *gorm.DB) {
		if tx.Statement.Table == "logs" {
			if deletes++; failing[deletes] {
				_ = tx.AddError(errors.New("invalid connection"))
			}
			if undeletable {
				tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "1 = 0"}}})
			}
		}
	}))
	require.NoError(t, model.DB.Callback().Delete().After("gorm:delete").Register("test:lose_answer", func(tx *gorm.DB) {
		if tx.Statement.Table == "logs" && unanswered[deletes] {
			_ = tx.AddError(errors.New("invalid connection"))
		}
	}))
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register("test:fail_progress", func(tx *gorm.DB) {
		if changes, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "system_tasks" && changes["state"] != nil {
			if savings++; savings == 1 {
				_ = tx.AddError(errors.New("invalid connection"))
			}
		}
	}))
	t.Cleanup(func() {
		require.NoError(t, model.DB.Callback().Delete().Remove("test:fail_delete"))
		require.NoError(t, model.DB.Callback().Delete().Remove("test:lose_answer"))
		require.NoError(t, model.DB.Callback().Update().Remove("test:fail_progress"))
	})
	run := func(logs int) *model.SystemTask {
		t.Helper()
		require.NoError(t, model.LOG_DB.Exec("DELETE FROM logs").Error)
		require.NoError(t, model.LOG_DB.Exec("INSERT INTO logs (user_id, created_at) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) SELECT 1, 1000 FROM n", logs).Error)
		// An older version stored batches of 100 with the task.
		task, err := model.CreateSystemTask(model.SystemTaskTypeLogCleanup, LogCleanupPayload{TargetTimestamp: 2000, BatchSize: 100}, LogCleanupState{})
		require.NoError(t, err)
		task, claimed, err := model.ClaimSystemTask(task.ID, task.Type, "runner-a", systemTaskLockUntil())
		require.NoError(t, err)
		require.True(t, claimed)
		deletes, savings = 0, 0
		runLogCleanupTask(t.Context(), task, "runner-a")
		task, err = model.GetSystemTaskByTaskID(task.TaskID)
		require.NoError(t, err)
		return task
	}

	failing = map[int]bool{1: true, 3: true, 4: true, 5: true, 6: true}
	task := run(9000)
	assert.Equal(t, model.SystemTaskStatusSucceeded, task.Status, task.Error)
	assert.JSONEq(t, `{"deleted_count":9000}`, task.Result)
	assert.JSONEq(t, `{"total":9000,"processed":9000,"progress":100,"remaining":0}`, task.State)
	assert.Equal(t, 5+len(failing), deletes)
	assert.Equal(t, 2, savings, "at the beginning and the end, and not with every batch")

	// The logs are gone although the answer to their only DELETE was lost.
	failing, unanswered = nil, map[int]bool{1: true}
	task = run(1500)
	assert.Equal(t, model.SystemTaskStatusSucceeded, task.Status, task.Error)
	assert.JSONEq(t, `{"deleted_count":1500}`, task.Result)
	assert.JSONEq(t, `{"total":1500,"processed":1500,"progress":100,"remaining":0}`, task.State)

	// The task does not go on for ever with logs that stay.
	unanswered, undeletable = nil, true
	task = run(1500)
	assert.Equal(t, model.SystemTaskStatusFailed, task.Status)
	assert.Equal(t, "no log rows were deleted", task.Error)
	undeletable = false

	// An error that stays ends the task.
	failing = map[int]bool{2: true, 3: true, 4: true, 5: true, 6: true}
	task = run(9000)
	assert.Equal(t, model.SystemTaskStatusFailed, task.Status)
	assert.Equal(t, "invalid connection", task.Error)
	assert.Equal(t, 6, deletes)
}

func TestStopSystemTaskRunnerJoinsSettlementAndPreventsNewClaims(t *testing.T) {
	truncate(t)
	oldMaster := common.IsMasterNode
	common.IsMasterNode = true
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	seedUser(t, 1, 900)
	handler := &stubScheduledHandler{taskType: "shutdown_settlement", onRun: func(ctx context.Context, task *model.SystemTask, runnerID string) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		_ = model.IncreaseUserQuota(1, 100, false)
		_ = model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, nil, "")
	}}
	withSystemTaskRegistry(t, handler)
	t.Cleanup(func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, StopSystemTaskRunner(ctx))
		systemTaskRunner.mu.Lock()
		systemTaskRunner.cancel, systemTaskRunner.done, systemTaskRunner.stopped = nil, nil, false
		systemTaskRunner.mu.Unlock()
		common.IsMasterNode = oldMaster
	})
	first, err := model.CreateSystemTask(handler.taskType, nil, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	StartSystemTaskRunner()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("runner did not claim settlement")
	}

	expired, stop := context.WithCancel(ctx)
	stop()
	require.ErrorIs(t, StopSystemTaskRunner(expired), context.Canceled)
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("runner did not cancel handler")
	}
	done := make(chan error, 1)
	go func() { done <- StopSystemTaskRunner(ctx) }()
	StartSystemTaskRunner() // A concurrent startup cannot re-enable claims.
	select {
	case err := <-done:
		t.Fatalf("stop returned before settlement: %v", err)
	default:
	}
	unblock()
	require.NoError(t, <-done)
	require.NoError(t, StopSystemTaskRunner(expired))
	var user model.User
	require.NoError(t, model.DB.First(&user, 1).Error)
	assert.Equal(t, 1000, user.Quota)
	finished, err := model.GetSystemTaskByTaskID(first.TaskID)
	require.NoError(t, err)
	assert.Equal(t, model.SystemTaskStatusSucceeded, finished.Status)
	var leases int64
	require.NoError(t, model.DB.Model(&model.SystemTaskLock{}).Where("type = ?", handler.taskType).Count(&leases).Error)
	assert.Zero(t, leases, "the next start can run the task at once")
	second, _, err := EnqueueSystemTask(handler.taskType, nil)
	require.NoError(t, err)
	StartSystemTaskRunner()
	require.NoError(t, StopSystemTaskRunner(ctx))
	pending, err := model.GetSystemTaskByTaskID(second.TaskID)
	require.NoError(t, err)
	assert.Equal(t, model.SystemTaskStatusPending, pending.Status)
}
