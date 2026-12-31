package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/MoeForge/moego/ojson"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

// TaskPollingAdaptor 定义轮询所需的最小适配器接口，避免 service -> relay 的循环依赖
type TaskPollingAdaptor interface {
	Init(info *relaycommon.RelayInfo)
	FetchTask(baseURL string, key string, task *model.Task, proxy string) (*http.Response, error)
	ParseTaskResult(task *model.Task, resp *http.Response, body []byte) (*relaycommon.TaskInfo, error)
	// AdjustBillingOnComplete 在任务到达终态（成功/失败）时由轮询循环调用。
	// 返回正数触发差额结算（补扣/退还），返回 0 保持预扣费金额不变。
	AdjustBillingOnComplete(task *model.Task, taskResult *relaycommon.TaskInfo) int
}

type BatchTaskPollingAdaptor interface {
	TaskPollingAdaptor
	FetchMode() string
	FetchBatchTasks(baseURL, key string, tasks []*model.Task, proxy string) (*http.Response, error)
	ParseBatchResult(tasks []*model.Task, resp *http.Response, body []byte) (map[string]*BatchTaskResult, error)
}

const (
	pollClassOK           = "ok"
	pollClassOtherClient  = "other_client"
	pollClassNotFound     = "not_found"
	pollClassAuth         = "auth"
	pollClassTransient    = "transient"
	pollClassUnrecognized = "unrecognized"
	pollClassHookError    = "hook_error"
	pollClassTransport    = "transport_error"
	pollClassNoAnswer     = "no_answer"
)

// The limits of one task query. A silent upstream holds up the tasks of its
// channel, while a long answer, a video in the body for instance, may take its
// time. Connecting has its own, shorter limit.
var (
	taskPollAnswerTime  = 40 * time.Second
	taskPollRequestTime = 2 * time.Minute
)

// taskPollSilenceCountedEvery is how often queries without an answer count as
// a failed poll of a task. They say nothing about the task, which may well go
// on, so TASK_POLL_MAX_FAILURES of them end it after hours, not minutes.
const taskPollSilenceCountedEvery = 10 * time.Minute

// ErrTaskPollNoAnswer is a task query that ran into the limits above.
var ErrTaskPollNoAnswer = errors.New("the upstream did not answer the task query in time")

// DoTaskPollRequest sends a task query. The upstream may stay silent for
// taskPollAnswerTime, before its answer and within it, and the answer has to be
// complete after taskPollRequestTime.
func DoTaskPollRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	giveUp := func() { cancel(ErrTaskPollNoAnswer) }
	body := &taskPollBody{
		ctx:     ctx,
		cancel:  cancel,
		silence: time.AfterFunc(taskPollAnswerTime, giveUp),
		total:   time.AfterFunc(taskPollRequestTime, giveUp),
	}
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		body.stop()
		return nil, body.explain(err)
	}
	body.ReadCloser = resp.Body
	resp.Body = body
	return resp, nil
}

// taskPollBody is a response body that keeps the limits of DoTaskPollRequest.
type taskPollBody struct {
	io.ReadCloser
	ctx            context.Context
	cancel         context.CancelCauseFunc
	silence, total *time.Timer
}

func (b *taskPollBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.silence.Reset(taskPollAnswerTime)
	}
	if err != nil && err != io.EOF {
		err = b.explain(err)
	}
	return n, err
}

func (b *taskPollBody) Close() error {
	err := b.ReadCloser.Close()
	b.stop()
	return err
}

func (b *taskPollBody) stop() {
	b.silence.Stop()
	b.total.Stop()
	b.cancel(nil)
}

func (b *taskPollBody) explain(err error) error {
	if errors.Is(context.Cause(b.ctx), ErrTaskPollNoAnswer) {
		return ErrTaskPollNoAnswer
	}
	return err
}

type BatchTaskResult struct {
	TaskInfo   relaycommon.TaskInfo
	Action     string
	SubmitTime int64
	StartTime  int64
	FinishTime int64
	Data       any
}

// GetTaskAdaptorFunc 由 main 包注入，用于获取指定平台的任务适配器。
// 打破 service -> relay -> relay/channel -> service 的循环依赖。
var GetTaskAdaptorFunc func(platform constant.TaskPlatform) TaskPollingAdaptor

// ReportTaskFunc is injected by main: it hands a task that reached its final
// state to the request plugins' report hooks (requestplugin.ReportTask).
var ReportTaskFunc func(task *model.Task)

// reportFinalTask reports a task once, after its final state is stored and
// settled. A task no instance may report costs nothing.
func reportFinalTask(task *model.Task) {
	if ReportTaskFunc != nil && task.PrivateData.RequestPlugins != nil {
		ReportTaskFunc(task)
	}
}

// undecidedTask is an unfinished task whose result nobody will learn, and the
// reason with which it fails.
type undecidedTask struct {
	*model.Task
	reason string
}

// timedOutTasks 在主轮询之前独立找出超时任务。
// 每次最多 100 条，剩余的下个周期继续处理。
func timedOutTasks() (timedOut []undecidedTask) {
	if constant.TaskTimeoutMinutes <= 0 {
		return nil
	}
	cutoff := time.Now().Unix() - int64(constant.TaskTimeoutMinutes)*60
	for _, task := range model.GetTimedOutUnfinishedTasks(cutoff, 100) {
		reason := "Task timed out"
		if isLegacyTask(task) {
			reason = "Task timed out (a task left by the old system is not refunded; contact the administrator)"
		}
		timedOut = append(timedOut, undecidedTask{task, reason})
	}
	return timedOut
}

func isLegacyTask(task *model.Task) bool {
	return task.SubmitTime > 0 && task.SubmitTime < model.TaskRefundLegacyCutoff
}

// endUndecidedTask fails the task, refunds it right away and reports it; a task
// of the old system gets no refund. The exit of the server waits for both
// writes: a refund that is left open is only made by versions that know
// refund_due, not after a rollback.
// 使用 per-task CAS (UpdateWithStatus) 防止覆盖被正常轮询已推进的任务。
func endUndecidedTask(ctx context.Context, task undecidedTask) {
	oldStatus := task.Status
	task.Status = model.TaskStatusFailure
	task.Progress = taskcommon.ProgressComplete
	task.FinishTime = time.Now().Unix()
	task.FailReason = task.reason
	store := task.UpdateWithStatus
	if isLegacyTask(task.Task) {
		// 旧系统任务明确不退款，随终态 CAS 一并清掉 quota，
		// 避免留下可再次退款的计费状态。
		store = task.EndWithoutRefund
	}
	// Nothing to log at the exit: RefundTaskQuota does that for the refund, and
	// before it the task is as good as unfinished.
	ended := startBillingWork(&billingWork{open: func() string { return "" }})
	won, err := store(oldStatus)
	if won {
		refundFailedTask(ctx, task.Task, task.reason)
	}
	ended()
	if err != nil {
		logger.LogError(ctx, common.LogText("failed to end task %s (%s): %v", task.TaskID, task.reason, err))
		return
	}
	if !won {
		logger.LogInfo(ctx, common.LogText("task %s already transitioned, not ended (%s)", task.TaskID, task.reason))
		return
	}
	logger.LogInfo(ctx, common.LogText("Task %s failed: %s", task.TaskID, task.reason))
	reportFinalTask(task.Task)
}

// refundOverdueTasks makes the refunds of failed tasks that did not go through
// when the tasks failed: the database had not answered, or the server stopped
// in between.
func refundOverdueTasks(ctx context.Context) {
	var pausedUsers []int
	taskRefundsPaused.Range(func(userID, _ any) bool {
		if taskRefundsPausedFor(userID.(int)) {
			pausedUsers = append(pausedUsers, userID.(int))
		}
		return true
	})
	tasks, err := model.GetTasksWithRefundDue(100, pausedUsers)
	if err != nil {
		logger.LogWarn(ctx, common.LogText("failed to look for failed tasks without a refund: %s", err.Error()))
		return
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		if refundFailedTask(ctx, task, task.FailReason) {
			logger.LogInfo(ctx, common.LogText("refund of failed task %s made up for", task.TaskID))
		}
	}
}

// taskRefundTime is how long the refunds beside a polling pass may take.
var taskRefundTime = time.Minute

// taskRefundsRunning is locked while this process refunds tasks beside the
// polling. A refund that hangs outlives its pass; the next pass does not start
// more beside it.
var taskRefundsRunning sync.Mutex

// startTaskRefunds ends the undecided tasks and makes the overdue refunds beside
// the polling: a refund waits as long as somebody else holds the lock on the
// user, and must not hold up the tasks of all others. When the server stops, and
// after taskRefundTime, no refund is begun, and wait, which the pass calls at
// its end, waits no longer. The undecided tasks that are left are still
// unfinished then, so the next pass ends them, also that of an older version.
func startTaskRefunds(ctx context.Context, undecided []undecidedTask) (wait func()) {
	ctx, cancel := context.WithTimeout(ctx, taskRefundTime)
	done := make(chan struct{})
	gopool.Go(func() {
		defer close(done)
		if !taskRefundsRunning.TryLock() {
			return
		}
		defer taskRefundsRunning.Unlock()
		for _, task := range undecided {
			if ctx.Err() != nil {
				return
			}
			endUndecidedTask(ctx, task)
		}
		if ctx.Err() == nil {
			refundOverdueTasks(ctx)
		}
	})
	return func() {
		defer cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// TaskPollSummary is the result recorded on an async_task_poll system task row,
// summarizing one polling pass.
type TaskPollSummary struct {
	UnfinishedTasks  int `json:"unfinished_tasks"`
	PlatformsScanned int `json:"platforms_scanned"`
	NullTasksFailed  int `json:"null_tasks_failed"`
	// ResumeAfter holds the taskPollResumeAfter of the channels the pass did not
	// get through. The next pass, on whichever server, reads it from here.
	ResumeAfter map[string]string `json:"resume_after,omitempty"`
}

// taskPollParallelChannels is how many channels one pass polls at a time.
const taskPollParallelChannels = 8

// taskPollChannelTime is how long a pass stays with one channel; its other
// tasks are the first of the next pass (taskPollResumeAfter).
var taskPollChannelTime = time.Minute

// taskPollKey is a channel's part of a polling pass.
type taskPollKey struct {
	platform  constant.TaskPlatform
	channelID int
}

func (key taskPollKey) String() string { return fmt.Sprintf("%s/%d", key.platform, key.channelID) }

// taskPollRunning holds the taskPollKeys being polled by this process, so that
// a pass whose lease was lost during a slow request and the one after it do not
// poll the same channel together.
var taskPollRunning sync.Map

// RunTaskPollingOnce performs one async-task (Suno/video) polling pass
// synchronously. It honors ctx cancellation (the system-task runner cancels it
// when the lease is lost) and, when report is non-nil, reports progress as
// (processedChannels, totalChannels). It returns immediately if the task
// adaptor factory has not been wired yet, to avoid a nil call during startup.
//
// Channels are polled side by side, and each has limits per request and in all
// (DoTaskPollRequest, taskPollChannelTime): an upstream that does not answer
// holds up its own tasks only.
func RunTaskPollingOnce(ctx context.Context, report func(processed, total int)) TaskPollSummary {
	summary := TaskPollSummary{}
	if GetTaskAdaptorFunc == nil {
		return summary
	}
	if ctx == nil {
		ctx = context.Background()
	}

	common.SysLog(common.LogText("task progress polling started"))
	loadTaskPollResume()
	undecided := timedOutTasks()
	allTasks := slices.DeleteFunc(model.GetAllUnFinishSyncTasks(constant.TaskQueryLimit), func(task *model.Task) bool {
		return slices.ContainsFunc(undecided, func(timedOut undecidedTask) bool { return timedOut.ID == task.ID })
	})
	summary.UnfinishedTasks = len(allTasks)
	platforms := make(map[constant.TaskPlatform]struct{})
	var channels []taskPollKey
	channelTasks := make(map[taskPollKey]map[string]*model.Task)
	upstreamIDs := make(map[taskPollKey][]string)
	for _, task := range allTasks {
		platforms[task.Platform] = struct{}{}
		upstreamID := task.GetUpstreamTaskID()
		if upstreamID == "" {
			// Nothing can ask the upstream for it.
			summary.NullTasksFailed++
			undecided = append(undecided, undecidedTask{task, "Upstream task not found"})
			continue
		}
		key := taskPollKey{task.Platform, task.ChannelId}
		if channelTasks[key] == nil {
			channelTasks[key] = make(map[string]*model.Task)
			channels = append(channels, key)
		}
		channelTasks[key][upstreamID] = task
		upstreamIDs[key] = append(upstreamIDs[key], upstreamID)
	}
	summary.PlatformsScanned = len(platforms)
	waitForRefunds := startTaskRefunds(ctx, undecided)

	var progress sync.Mutex
	processed := 0
	if report != nil {
		report(0, len(channels))
	}
	slots := make(chan struct{}, taskPollParallelChannels)
	var wg sync.WaitGroup
	for _, key := range channels {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		gopool.Go(func() {
			defer func() {
				<-slots
				wg.Done()
			}()
			if _, running := taskPollRunning.LoadOrStore(key, struct{}{}); running {
				logger.LogWarn(ctx, common.LogText("channel #%d is still being polled by an earlier pass, skipped", key.channelID))
			} else {
				defer taskPollRunning.Delete(key)
				DispatchPlatformUpdate(ctx, key.platform, map[int][]string{key.channelID: upstreamIDs[key]}, channelTasks[key])
			}
			if report != nil && ctx.Err() == nil {
				progress.Lock()
				processed++
				report(processed, len(channels))
				progress.Unlock()
			}
		})
	}
	wg.Wait()
	for _, key := range channels {
		if last, stopped := taskPollResumeAfter.Load(key.String()); stopped {
			if summary.ResumeAfter == nil {
				summary.ResumeAfter = make(map[string]string)
			}
			summary.ResumeAfter[key.String()] = last.(string)
		}
	}
	waitForRefunds()
	common.SysLog(common.LogText("task progress polling finished"))
	return summary
}

// DispatchPlatformUpdate 按平台分发轮询更新
func DispatchPlatformUpdate(ctx context.Context, platform constant.TaskPlatform, taskChannelM map[int][]string, taskM map[string]*model.Task) {
	if ctx == nil {
		ctx = context.Background()
	}
	if platform == constant.TaskPlatformMidjourney {
		// MJ 轮询由其自身处理，这里预留入口
		return
	}
	adaptor := GetTaskAdaptorFunc(platform)
	if batchAdaptor, ok := adaptor.(BatchTaskPollingAdaptor); ok && batchAdaptor.FetchMode() == "batch" {
		if err := UpdateBatchTasks(ctx, batchAdaptor, taskChannelM, taskM); err != nil {
			common.SysLog(common.LogText("UpdateBatchTasks fail: %s", err))
		}
		return
	}
	if err := UpdateVideoTasks(ctx, platform, taskChannelM, taskM); err != nil {
		common.SysLog(common.LogText("UpdateVideoTasks fail: %s", err))
	}
}

func UpdateBatchTasks(ctx context.Context, adaptor BatchTaskPollingAdaptor, taskChannelM map[int][]string, taskM map[string]*model.Task) error {
	for channelId, taskIds := range taskChannelM {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := updateBatchTasks(ctx, adaptor, channelId, taskIds, taskM)
		if err != nil {
			logger.LogError(ctx, common.LogText("channel #%d failed to update async tasks: %s", channelId, err.Error()))
		}
	}
	return nil
}

// taskPollChannel returns the channel that tasks are polled with. When it was
// deleted, their result can no longer be fetched: they are failed and refunded,
// and the channel is nil. Only the database decides that; the channel cache of
// this server may not know a new channel yet, and a database that does not
// answer is an error.
func taskPollChannel(ctx context.Context, channelID int, upstreamIDs []string, tasks map[string]*model.Task) (*model.Channel, error) {
	channel, err := model.CacheGetChannel(channelID)
	if err != nil {
		channel, err = model.GetChannelById(channelID, true)
	}
	if err == nil {
		return channel, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("get channel: %w", err)
	}
	logger.LogWarn(ctx, common.LogText("channel #%d was deleted, its %d unfinished tasks are failed and refunded", channelID, len(upstreamIDs)))
	started := time.Now()
	for _, upstreamID := range upstreamIDs {
		if task := tasks[upstreamID]; task != nil {
			endUndecidedTask(ctx, undecidedTask{task, "Failed to get the channel information. Please contact the administrator"})
		}
		if ctx.Err() != nil || time.Since(started) >= taskPollChannelTime {
			break // the others are still unfinished in the next pass
		}
	}
	return nil, nil
}

func updateBatchTasks(ctx context.Context, adaptor BatchTaskPollingAdaptor, channelId int, taskIds []string, taskM map[string]*model.Task) error {
	logger.LogInfo(ctx, common.LogText("channel #%d has %d unfinished tasks", channelId, len(taskIds)))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(taskIds) == 0 {
		return nil
	}
	ch, err := taskPollChannel(ctx, channelId, taskIds, taskM)
	if ch == nil {
		return err
	}
	proxy := ch.GetSetting().Proxy
	baseURL := ch.GetBaseURL()
	if baseURL == "" {
		baseURL = constant.GetChannelBaseURL(ch.Type)
	}
	tasks := make([]*model.Task, 0, len(taskIds))
	for _, upstreamID := range taskIds {
		if task := taskM[upstreamID]; task != nil {
			tasks = append(tasks, task)
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	// The channel type tells plugin adaptors whether the upstream is another
	// New API gateway, the same signal submission derives from the request.
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelType:     ch.Type,
		ChannelId:       ch.Id,
		ChannelBaseUrl:  baseURL,
		ChannelSetting:  ch.GetSetting(),
		HeadersOverride: ch.GetHeaderOverride(),
	}
	info.ApiKey = ch.Key
	adaptor.Init(info)
	// A batch query carries one credential, so it holds only the tasks one
	// credential account, or one key of a multi-key channel, submitted: another
	// account's answer could report a finished task missing and refund it.
	var accounts []string
	batches := make(map[string][]*model.Task)
	for _, task := range tasks {
		account := task.PrivateData.CredentialAccount
		if key := task.PrivateData.Key; key != "" {
			// The name of the last batch is stored with the pass, where
			// administrators can read it, so it is not the key itself.
			account = common.GenerateHMAC(key)
		}
		if _, ok := batches[account]; !ok {
			accounts = append(accounts, account)
		}
		batches[account] = append(batches[account], task)
	}
	// The order of the names stays the same from pass to pass, whichever tasks
	// end, so every account has its turn.
	slices.Sort(accounts)
	pollKey := taskPollKey{tasks[0].Platform, channelId}
	accounts = resumeTaskPoll(pollKey, accounts, func(account, last string) bool { return account > last })
	var errs []error
	started := time.Now()
	for i, account := range accounts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		batch := batches[account]
		key := cmp.Or(batch[0].PrivateData.Key, ch.Key)
		if err := pollTaskBatch(ctx, adaptor, channelId, baseURL, key, proxy, batch); err != nil {
			errs = append(errs, err)
		}
		if i < len(accounts)-1 && time.Since(started) >= taskPollChannelTime {
			taskPollResumeAfter.Store(pollKey.String(), account)
			logger.LogInfo(ctx, common.LogText("channel #%d: tasks of %d of %d accounts polled, the next pass goes on after them", channelId, i+1, len(accounts)))
			break
		}
	}
	return errors.Join(errs...)
}

// pollTaskBatch sends one batch query for tasks and applies the results it
// returns for them.
func pollTaskBatch(ctx context.Context, adaptor BatchTaskPollingAdaptor, channelId int, baseURL, key, proxy string, tasks []*model.Task) error {
	resp, err := adaptor.FetchBatchTasks(baseURL, key, tasks, proxy)
	if err != nil {
		common.SysLog(common.LogText("Get Task Do req error: %v", err))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollTransportClass(err), 0, err.Error())
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		common.SysLog(common.LogText("Get Suno Task parse body error: %v", err))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollTransportClass(err), resp.StatusCode, err.Error())
	}
	switch classifyPollHTTP(resp.StatusCode) {
	case pollClassNotFound:
		for _, task := range tasks {
			if task != nil {
				logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, pollClassNotFound, task.PrivateData.PollFailures, resp.StatusCode, unrecognizedPollDetail("", responseBody)))
			}
		}
		return failTasksFromPoll(ctx, adaptor, tasks, "Upstream task not found")
	case pollClassAuth:
		logger.LogWarn(ctx, common.LogText("task poll auth failure channel_id=%d http=%d", channelId, resp.StatusCode))
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassAuth, resp.StatusCode, "")
	case pollClassTransient:
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassTransient, resp.StatusCode, "")
	}
	responseItems, err := adaptor.ParseBatchResult(tasks, resp, responseBody)
	if err != nil {
		return recordPollFailureForTasks(ctx, adaptor, tasks, pollClassHookError, resp.StatusCode, err.Error())
	}
	batch := make(map[string]*model.Task, len(tasks))
	for _, task := range tasks {
		batch[task.GetUpstreamTaskID()] = task
	}
	for upstreamID, responseItem := range responseItems {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		task := batch[upstreamID]
		if task == nil {
			logger.LogWarn(ctx, common.LogText("Batch task response ignored: unknown task_id=%s", upstreamID))
			continue
		}
		snap := task.Snapshot()
		httpClass := classifyPollHTTP(resp.StatusCode)
		parsedStatus := model.TaskStatus(responseItem.TaskInfo.Status)
		if parsedStatus == model.TaskStatusUnknown || parsedStatus == "" || !knownPollStatus(parsedStatus) {
			if err := recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, responseItem.TaskInfo.Reason); err != nil {
				common.SysLog(common.LogText("UpdateSunoTask task error: %s", err.Error()))
			}
			continue
		}
		if httpClass == pollClassOtherClient && isNonTerminalPollStatus(parsedStatus) {
			if err := recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, responseItem.TaskInfo.Reason); err != nil {
				common.SysLog(common.LogText("UpdateSunoTask task error: %s", err.Error()))
			}
			continue
		}
		if isNonTerminalPollStatus(parsedStatus) {
			task.PrivateData.PollFailures = 0
		}
		if len(responseItem.TaskInfo.PluginState) > 0 {
			task.PrivateData.PluginState = responseItem.TaskInfo.PluginState
		}
		task.Status = lo.If(parsedStatus != "", parsedStatus).Else(task.Status)
		task.FailReason = lo.If(responseItem.TaskInfo.Reason != "", responseItem.TaskInfo.Reason).Else(task.FailReason)
		task.SubmitTime = lo.If(responseItem.SubmitTime != 0, responseItem.SubmitTime).Else(task.SubmitTime)
		task.StartTime = lo.If(responseItem.StartTime != 0, responseItem.StartTime).Else(task.StartTime)
		task.FinishTime = lo.If(responseItem.FinishTime != 0, responseItem.FinishTime).Else(task.FinishTime)
		if responseItem.TaskInfo.Progress != "" {
			task.Progress = responseItem.TaskInfo.Progress
		}
		if responseItem.TaskInfo.Reason != "" || task.Status == model.TaskStatusFailure {
			logger.LogInfo(ctx, common.LogText("%s failed: %s", task.TaskID, task.FailReason))
			task.Status = model.TaskStatusFailure
			task.Progress = "100%"
		}
		if responseItem.TaskInfo.Status == model.TaskStatusSuccess {
			task.Progress = "100%"
		}
		if responseItem.Data != nil {
			task.SetData(responseItem.Data)
		} else if task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure {
			logger.LogWarn(ctx, common.LogText(
				"Batch task %s reached terminal status without data; preserving existing task data",
				task.TaskID,
			))
		}
		if responseItem.TaskInfo.Url != "" {
			task.PrivateData.ResultURL = responseItem.TaskInfo.Url
		}

		isDone := task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure
		terminalTransition := isDone && snap.Status != task.Status
		won, updateErr := task.UpdateWithStatus(snap.Status)
		if updateErr != nil {
			logUnstoredResult(ctx, task, updateErr)
			continue
		}
		if !won {
			logger.LogWarn(ctx, common.LogText("Batch task %s already transitioned by another process, skip billing", task.TaskID))
			continue
		}
		if terminalTransition {
			finalizeTerminalTask(ctx, adaptor, task, &responseItem.TaskInfo)
		}
	}
	return nil
}

// UpdateVideoTasks 按渠道更新所有视频任务
func UpdateVideoTasks(ctx context.Context, platform constant.TaskPlatform, taskChannelM map[int][]string, taskM map[string]*model.Task) error {
	channelIDs := make([]int, 0, len(taskChannelM))
	for channelID := range taskChannelM {
		channelIDs = append(channelIDs, channelID)
	}
	sort.Ints(channelIDs)

	var wg sync.WaitGroup
	for _, channelId := range channelIDs {
		taskIds := taskChannelM[channelId]
		if len(taskIds) == 0 {
			continue
		}
		taskIds = append([]string(nil), taskIds...)

		wg.Add(1)
		gopool.Go(func() {
			defer wg.Done()
			if err := updateVideoTasks(ctx, platform, channelId, taskIds, taskM); err != nil {
				logger.LogError(ctx, common.LogText("Channel #%d failed to update video async tasks: %s", channelId, err.Error()))
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func updateVideoTasks(ctx context.Context, platform constant.TaskPlatform, channelId int, taskIds []string, taskM map[string]*model.Task) error {
	logger.LogInfo(ctx, common.LogText("Channel #%d pending video tasks: %d", channelId, len(taskIds)))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(taskIds) == 0 {
		return nil
	}
	cacheGetChannel, err := taskPollChannel(ctx, channelId, taskIds, taskM)
	if cacheGetChannel == nil {
		return err
	}
	adaptor := GetTaskAdaptorFunc(platform)
	if adaptor == nil {
		return fmt.Errorf("video adaptor not found")
	}
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelType:     cacheGetChannel.Type,
		ChannelId:       cacheGetChannel.Id,
		ChannelBaseUrl:  cacheGetChannel.GetBaseURL(),
		ChannelSetting:  cacheGetChannel.GetSetting(),
		HeadersOverride: cacheGetChannel.GetHeaderOverride(),
	}
	info.ApiKey = cacheGetChannel.Key
	adaptor.Init(info)
	disablePollingSleep := cacheGetChannel.GetOtherSettings().DisableTaskPollingSleep
	started := time.Now()
	pollKey := taskPollKey{platform, channelId}
	if len(taskIds) > 1 {
		// The tasks come in the order of their ids.
		taskIds = resumeTaskPoll(pollKey, taskIds, func(upstreamID, last string) bool {
			lastID, _ := strconv.ParseInt(last, 10, 64)
			task := taskM[upstreamID]
			return task != nil && task.ID > lastID
		})
	}
	for i, taskId := range taskIds {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := updateVideoSingleTask(ctx, adaptor, cacheGetChannel, taskId, taskM)
		if err != nil {
			logger.LogError(ctx, common.LogText("Failed to update video task %s: %s", taskId, err.Error()))
		}
		if i == len(taskIds)-1 {
			break
		}
		// An upstream that did not answer for one task would let the others
		// wait as well.
		if errors.Is(err, ErrTaskPollNoAnswer) || time.Since(started) >= taskPollChannelTime {
			if task := taskM[taskId]; task != nil {
				taskPollResumeAfter.Store(pollKey.String(), strconv.FormatInt(task.ID, 10))
			}
			logger.LogInfo(ctx, common.LogText("channel #%d: %d of %d tasks polled, the next pass goes on after them", channelId, i+1, len(taskIds)))
			break
		}
		if disablePollingSleep {
			continue
		}

		// sleep 1 second between tasks for this channel only.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}
	return nil
}

// taskPollResumeAfter holds, per taskPollKey, where a pass stopped that did not
// get through the channel: the id of the last task it polled, or, on a channel
// that is polled in batches, the last credential account or the HMAC of the
// last key.
var taskPollResumeAfter sync.Map

// loadTaskPollResume replaces taskPollResumeAfter by what the last pass has
// stored: each server takes only some of the passes. When that cannot be read,
// this server goes on from its own last pass.
func loadTaskPollResume() {
	last, err := model.GetLatestSucceededSystemTask(model.SystemTaskTypeAsyncTaskPoll)
	if err != nil || last == nil {
		return
	}
	var summary TaskPollSummary
	if err := common.UnmarshalJsonStr(last.Result, &summary); err != nil {
		return
	}
	taskPollResumeAfter.Clear()
	for key, position := range summary.ResumeAfter {
		taskPollResumeAfter.Store(key, position)
	}
}

// resumeTaskPoll puts what the last pass did not reach first. order is what is
// to be polled, in the order of behind.
func resumeTaskPoll(key taskPollKey, order []string, behind func(item, last string) bool) []string {
	last, stopped := taskPollResumeAfter.LoadAndDelete(key.String())
	if !stopped {
		return order
	}
	next := slices.IndexFunc(order, func(item string) bool { return behind(item, last.(string)) })
	if next <= 0 {
		return order
	}
	return slices.Concat(order[next:], order[:next])
}

func updateVideoSingleTask(ctx context.Context, adaptor TaskPollingAdaptor, ch *model.Channel, taskId string, taskM map[string]*model.Task) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	baseURL := constant.GetChannelBaseURL(ch.Type)
	if ch.GetBaseURL() != "" {
		baseURL = ch.GetBaseURL()
	}
	proxy := ch.GetSetting().Proxy

	task := taskM[taskId]
	if task == nil {
		logger.LogError(ctx, common.LogText("Task %s not found in taskM", taskId))
		return fmt.Errorf("task %s not found", taskId)
	}
	key := ch.Key

	privateData := task.PrivateData
	if privateData.Key != "" {
		key = privateData.Key
	}
	snap := task.Snapshot()
	resp, err := adaptor.FetchTask(baseURL, key, task, proxy)
	if err != nil {
		return pollQueryFailed(ctx, adaptor, task, 0, err)
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return pollQueryFailed(ctx, adaptor, task, resp.StatusCode, err)
	}

	logger.LogDebug(ctx, "updateVideoSingleTask response: %s", responseBody)

	switch classifyPollHTTP(resp.StatusCode) {
	case pollClassNotFound:
		logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, pollClassNotFound, task.PrivateData.PollFailures, resp.StatusCode, unrecognizedPollDetail("", responseBody)))
		return failTaskFromPoll(ctx, adaptor, task, snap.Status, "Upstream task not found")
	case pollClassAuth:
		logger.LogWarn(ctx, common.LogText("task poll auth failure channel_id=%d task=%s http=%d", ch.Id, task.TaskID, resp.StatusCode))
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassAuth, resp.StatusCode, "")
	case pollClassTransient:
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassTransient, resp.StatusCode, "")
	}

	taskResult := &relaycommon.TaskInfo{}
	// try parse as New API response format
	var responseItems taskdto.TaskResponse[model.Task]
	if err = common.Unmarshal(responseBody, &responseItems); err == nil && responseItems.IsSuccess() {
		logger.LogDebug(ctx, "updateVideoSingleTask parsed as new api response format: %+v", responseItems)
		t := responseItems.Data
		taskResult.TaskID = t.TaskID
		taskResult.Status = string(t.Status)
		taskResult.Url = t.GetResultURL()
		taskResult.Progress = t.Progress
		taskResult.Reason = t.FailReason
		task.Data = t.Data
	} else if taskResult, err = adaptor.ParseTaskResult(task, resp, responseBody); err != nil {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassHookError, resp.StatusCode, err.Error())
	}

	logger.LogDebug(ctx, "updateVideoSingleTask taskResult: %+v", taskResult)

	parsedStatus := model.TaskStatus(taskResult.Status)
	if parsedStatus == model.TaskStatusUnknown || parsedStatus == "" || !knownPollStatus(parsedStatus) {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, unrecognizedPollDetail(taskResult.Reason, responseBody))
	}
	if classifyPollHTTP(resp.StatusCode) == pollClassOtherClient && isNonTerminalPollStatus(parsedStatus) {
		return recordPollFailure(ctx, adaptor, task, snap.Status, pollClassUnrecognized, resp.StatusCode, unrecognizedPollDetail(taskResult.Reason, responseBody))
	}

	task.Data = redactVideoResponseBody(responseBody)
	if len(taskResult.PluginState) > 0 {
		task.PrivateData.PluginState = taskResult.PluginState
	}
	if isNonTerminalPollStatus(parsedStatus) {
		task.PrivateData.PollFailures = 0
	}

	now := time.Now().Unix()
	shouldFinalizeBilling := false

	task.Status = parsedStatus
	switch parsedStatus {
	case model.TaskStatusSubmitted:
		task.Progress = taskcommon.ProgressSubmitted
	case model.TaskStatusQueued:
		task.Progress = taskcommon.ProgressQueued
	case model.TaskStatusInProgress:
		task.Progress = taskcommon.ProgressInProgress
		if task.StartTime == 0 {
			task.StartTime = now
		}
	case model.TaskStatusSuccess:
		task.Progress = taskcommon.ProgressComplete
		if task.FinishTime == 0 {
			task.FinishTime = now
		}
		if strings.HasPrefix(taskResult.Url, "data:") {
			// data: URI (e.g. Vertex base64 encoded video) — keep in Data, not in ResultURL
			task.PrivateData.ResultURL = taskcommon.BuildProxyURL(task.TaskID)
		} else if taskResult.Url != "" {
			// Direct upstream URL (e.g. Kling, Ali, Doubao, etc.)
			task.PrivateData.ResultURL = taskResult.Url
		} else {
			// No URL from adaptor — construct proxy URL using public task ID
			task.PrivateData.ResultURL = taskcommon.BuildProxyURL(task.TaskID)
		}
		shouldFinalizeBilling = true
	case model.TaskStatusFailure:
		logger.LogJson(ctx, common.LogText("Task %s failed", taskId), task)
		task.Status = model.TaskStatusFailure
		task.Progress = taskcommon.ProgressComplete
		if task.FinishTime == 0 {
			task.FinishTime = now
		}
		task.FailReason = taskResult.Reason
		logger.LogInfo(ctx, common.LogText("Task %s failed: %s", task.TaskID, task.FailReason))
		taskResult.Progress = taskcommon.ProgressComplete
		shouldFinalizeBilling = true
	}
	if taskResult.Progress != "" {
		task.Progress = taskResult.Progress
	}

	isDone := task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure
	if isDone && snap.Status != task.Status {
		won, err := task.UpdateWithStatus(snap.Status)
		if err != nil {
			logUnstoredResult(ctx, task, err)
			shouldFinalizeBilling = false
		} else if !won {
			logger.LogWarn(ctx, common.LogText("Task %s CAS lost or no-op update, skip billing", task.TaskID))
			shouldFinalizeBilling = false
		}
	} else if !snap.Equal(task.Snapshot()) {
		if _, err := task.UpdateWithStatus(snap.Status); err != nil {
			logger.LogError(ctx, common.LogText("Failed to update task %s: %s", task.TaskID, err.Error()))
		}
	} else {
		// No changes, skip update
		logger.LogDebug(ctx, "No update needed for task %s", task.TaskID)
	}

	if shouldFinalizeBilling {
		finalizeTerminalTask(ctx, adaptor, task, taskResult)
	}

	return nil
}

// logUnstoredResult reports that the state an upstream returned was not stored.
// The next pass asks for it again, unless the connection was lost and the write
// went through after all: a failed task then still gets its refund
// (refundOverdueTasks), but a finished one stays at the quota reserved for it.
func logUnstoredResult(ctx context.Context, task *model.Task, err error) {
	logger.LogError(ctx, common.LogText("storing status %s of task %s failed: user %d, reserved quota %d, result unknown: %t (if the task is final now, it was not settled): %s",
		task.Status, task.TaskID, task.UserId, task.Quota, model.IsWriteResultUnknown(err), err.Error()))
}

// finalizeTerminalTask 终态统一收尾（状态 CAS 赢家调用，恰好一次）：采样 + 结算 + 失败兜底退款。
func finalizeTerminalTask(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, taskResult *relaycommon.TaskInfo) {
	perfmetrics.RecordTaskResult(task, taskResult)
	billingSettled := settleTaskBillingOnComplete(ctx, adaptor, task, taskResult)
	if task.Status == model.TaskStatusFailure && !billingSettled {
		refundFailedTask(ctx, task, task.FailReason)
	}
	if billingSettled && task.PrivateData.RefundDue {
		// The failed task used up what it was charged for.
		if err := task.ClearRefundDue(); err != nil {
			logger.LogError(ctx, common.LogText("task %s failed and is charged for its usage, but it would be refunded: %s", task.TaskID, err.Error()))
		}
	}
	reportFinalTask(task)
}

func redactVideoResponseBody(body []byte) []byte {
	// Only the redacted members change; the rest keeps the upstream bytes.
	if !ojson.ValidBytes(body) || !ojson.GetBytesNoCopy(body, "@this").IsObject() {
		return body
	}
	doc := ojson.NewDoc(body)
	if resp := ojson.GetBytesNoCopy(body, "response"); resp.IsObject() {
		_ = doc.Delete("response.bytesBase64Encoded")
		if video := resp.Get("video"); video.Type == ojson.String {
			_ = doc.Set("response.video", truncateBase64(video.Str))
		}
		if videos := resp.Get("videos"); videos.IsArray() {
			for i, video := range videos.Array() {
				if video.IsObject() {
					_ = doc.Delete(fmt.Sprintf("response.videos.%d.bytesBase64Encoded", i))
				}
			}
		}
	}
	if steps := ojson.GetBytesNoCopy(body, "steps"); steps.IsArray() {
		for i, step := range steps.Array() {
			parts := step.Get("content")
			if !parts.IsArray() {
				continue
			}
			for j, part := range parts.Array() {
				if part.Get("type").String() == "video" {
					_ = doc.Delete(fmt.Sprintf("steps.%d.content.%d.data", i, j))
				}
			}
		}
	}
	return doc.Bytes()
}

func truncateBase64(s string) string {
	const maxKeep = 256
	if len(s) <= maxKeep {
		return s
	}
	return s[:maxKeep] + "..."
}

// settleTaskBillingOnComplete 任务完成时的统一计费调整。
// 返回 true 表示用量结算路径已接管最终计费；失败任务仅在返回 false 时补做全额退款。
// 优先级：1. tiered snapshot → 2. adaptor 调整 → 3. token 重算。
//
// 表达式求值失败会保留预扣额度，因此也视为已接管，避免错误全退。
func settleTaskBillingOnComplete(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, taskResult *relaycommon.TaskInfo) bool {
	if bc := task.PrivateData.BillingContext; bc != nil && bc.TieredSnapshot != nil {
		// 用量表达式结算只适用于成功任务；失败任务由调用方全额退款。
		if task.Status == model.TaskStatusFailure {
			return false
		}
		result, usageFacts, err := EvaluateTaskCompletionUsage(bc.TieredSnapshot, taskResult.UsageFacts)
		if err != nil {
			logger.LogWarn(ctx, common.LogText("task %s expression settlement failed, keeping the pre-consumed quota: %v", task.TaskID, err))
			return true
		}
		if result.Clamp != nil {
			logger.LogWarn(ctx, common.LogText("task %s expression settlement quota was clamped: %+v", task.TaskID, result.Clamp))
		}
		bc.TieredSnapshot.UsageFacts = usageFacts
		bc.TieredSnapshot.EstimatedTier = result.MatchedTier
		RecalculateTaskQuota(ctx, task, result.ActualQuotaAfterGroup, common.NewMessage("Settled by the task usage expression"), result.Clamp)
		return true
	}
	// 按次计费的成功任务保持预扣；失败任务由调用方全额退款。
	if bc := task.PrivateData.BillingContext; bc != nil && bc.PerCallBilling {
		logger.LogInfo(ctx, common.LogText("task %s is billed per request, skipping difference settlement", task.TaskID))
		return false
	}
	// 优先让 adaptor 决定最终额度。
	if actualQuota := adaptor.AdjustBillingOnComplete(task, taskResult); actualQuota > 0 {
		RecalculateTaskQuota(ctx, task, actualQuota, common.NewMessage("Adjusted by the channel adaptor"))
		return true
	}
	// 回退到 token 重算。
	tokens := taskResult.TotalTokens
	if tokens == 0 && taskResult.CompletionTokens > 0 {
		tokens = taskResult.CompletionTokens
	}
	if tokens > 0 {
		return RecalculateTaskQuotaByTokens(ctx, task, tokens)
	}
	return false
}

func classifyPollHTTP(statusCode int) string {
	switch {
	case statusCode >= 200 && statusCode < 300:
		return pollClassOK
	case statusCode == http.StatusNotFound || statusCode == http.StatusGone:
		return pollClassNotFound
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return pollClassAuth
	case statusCode == http.StatusTooManyRequests || statusCode >= 500:
		return pollClassTransient
	case statusCode >= 400 && statusCode < 500:
		return pollClassOtherClient
	default:
		return pollClassTransient
	}
}

func knownPollStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusNotStart, model.TaskStatusSubmitted, model.TaskStatusQueued, model.TaskStatusInProgress, model.TaskStatusSuccess, model.TaskStatusFailure:
		return true
	default:
		return false
	}
}

func isNonTerminalPollStatus(status model.TaskStatus) bool {
	switch status {
	case model.TaskStatusNotStart, model.TaskStatusSubmitted, model.TaskStatusQueued, model.TaskStatusInProgress:
		return true
	default:
		return false
	}
}

// unrecognizedPollDetail pairs the plugin's reason with a bounded copy of the
// upstream body so the WARN line is enough to diagnose a parser gap.
func unrecognizedPollDetail(reason string, body []byte) string {
	const maxBodyChars = 512
	redacted := string(redactVideoResponseBody(body))
	if len(redacted) > maxBodyChars {
		redacted = redacted[:maxBodyChars] + "…"
	}
	if strings.TrimSpace(reason) == "" {
		return "body=" + redacted
	}
	return reason + "; body=" + redacted
}

// pollQueryFailed records a query of one task that ended without an HTTP answer.
// It returns ErrTaskPollNoAnswer to the loop over the channel's tasks.
func pollQueryFailed(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, statusCode int, queryErr error) error {
	err := recordPollFailure(ctx, adaptor, task, task.Status, pollTransportClass(queryErr), statusCode, queryErr.Error())
	if errors.Is(queryErr, ErrTaskPollNoAnswer) {
		return errors.Join(ErrTaskPollNoAnswer, err)
	}
	return err
}

// pollTransportClass is the class of a query that ended without an HTTP answer.
func pollTransportClass(err error) string {
	if errors.Is(err, ErrTaskPollNoAnswer) {
		return pollClassNoAnswer
	}
	return pollClassTransport
}

func recordPollFailure(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, fromStatus model.TaskStatus, class string, statusCode int, detail string) error {
	if class == pollClassNoAnswer && time.Since(time.Unix(task.UpdatedAt, 0)) < taskPollSilenceCountedEvery {
		return nil
	}
	task.PrivateData.PollFailures++
	// TASK_POLL_MAX_FAILURES <= 0 disables the consecutive-failure cutoff, matching
	// TASK_TIMEOUT_MINUTES semantics; the 72h sweep (TASK_TIMEOUT_MINUTES default
	// 4320) remains the only backstop.
	giveUp := constant.TaskPollMaxFailures > 0 && task.PrivateData.PollFailures >= constant.TaskPollMaxFailures
	if giveUp || class == pollClassUnrecognized || class == pollClassHookError {
		// The redacted body is intentionally not persisted to Task.Data on these
		// paths, and the fail reason of a task that is given up is a fixed
		// sentence, so the WARN line is the only operator-visible copy of the
		// class, the status and what the plugin could not interpret.
		logger.LogWarn(ctx, common.LogText("task %s poll %s (failures=%d, http=%d): %s", task.TaskID, class, task.PrivateData.PollFailures, statusCode, detail))
	}
	if giveUp {
		return failTaskFromPoll(ctx, adaptor, task, fromStatus, "Failed to query the upstream task status")
	}
	if _, err := task.UpdateWithStatus(fromStatus); err != nil {
		return err
	}
	return nil
}

func recordPollFailureForTasks(ctx context.Context, adaptor TaskPollingAdaptor, tasks []*model.Task, class string, statusCode int, detail string) error {
	var firstErr error
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if err := recordPollFailure(ctx, adaptor, task, task.Status, class, statusCode, detail); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func failTaskFromPoll(ctx context.Context, adaptor TaskPollingAdaptor, task *model.Task, fromStatus model.TaskStatus, reason string) error {
	now := time.Now().Unix()
	task.Status = model.TaskStatusFailure
	task.Progress = taskcommon.ProgressComplete
	if task.FinishTime == 0 {
		task.FinishTime = now
	}
	task.FailReason = reason
	won, err := task.UpdateWithStatus(fromStatus)
	if err != nil {
		return err
	}
	if !won {
		return nil
	}
	finalizeTerminalTask(ctx, adaptor, task, relaycommon.FailTaskInfo(reason))
	return nil
}

func failTasksFromPoll(ctx context.Context, adaptor TaskPollingAdaptor, tasks []*model.Task, reason string) error {
	var firstErr error
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if err := failTaskFromPoll(ctx, adaptor, task, task.Status, reason); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
