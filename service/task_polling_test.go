package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/internal/dbfault"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/bytedance/gopkg/util/gopool"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type taskPollingFetchAdaptor struct {
	mu           sync.Mutex
	initInfo     *relaycommon.RelayInfo
	taskIDs      []string
	fetched      chan string
	blockTaskID  string
	blockStarted chan struct{}
	releaseBlock chan struct{}
	blockOnce    sync.Once
}

type batchPollingAdaptor struct {
	taskPollingFetchAdaptor
	batchCalls int
	batchIDs   []string
	results    map[string]*BatchTaskResult
}

func (a *batchPollingAdaptor) FetchMode() string { return "batch" }
func (a *batchPollingAdaptor) FetchBatchTasks(_ string, _ string, tasks []*model.Task, _ string) (*http.Response, error) {
	a.batchCalls++
	a.batchIDs = a.batchIDs[:0]
	for _, task := range tasks {
		a.batchIDs = append(a.batchIDs, task.GetUpstreamTaskID())
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader([]byte(`{}`)))}, nil
}
func (a *batchPollingAdaptor) ParseBatchResult(_ []*model.Task, _ *http.Response, _ []byte) (map[string]*BatchTaskResult, error) {
	if a.results != nil {
		return a.results, nil
	}
	results := make(map[string]*BatchTaskResult, len(a.batchIDs))
	for _, taskID := range a.batchIDs {
		results[taskID] = &BatchTaskResult{TaskInfo: relaycommon.TaskInfo{TaskID: taskID, Status: model.TaskStatusInProgress, Url: "https://example.com/result"}}
	}
	return results, nil
}

func (a *taskPollingFetchAdaptor) Init(info *relaycommon.RelayInfo) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.initInfo = info
}
func (a *taskPollingFetchAdaptor) initChannelMeta() *relaycommon.ChannelMeta {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.initInfo == nil {
		return nil
	}
	return a.initInfo.ChannelMeta
}

func (a *taskPollingFetchAdaptor) FetchTask(_ string, _ string, task *model.Task, _ string) (*http.Response, error) {
	taskID := ""
	if task != nil {
		taskID = task.GetUpstreamTaskID()
	}
	if taskID == a.blockTaskID && a.releaseBlock != nil {
		a.blockOnce.Do(func() {
			if a.blockStarted != nil {
				close(a.blockStarted)
			}
		})
		<-a.releaseBlock
	}

	a.mu.Lock()
	a.taskIDs = append(a.taskIDs, taskID)
	a.mu.Unlock()
	if a.fetched != nil {
		select {
		case a.fetched <- taskID:
		default:
		}
	}

	response := taskdto.TaskResponse[model.Task]{
		Code: taskdto.TaskSuccessCode,
		Data: model.Task{
			TaskID:   taskID,
			Status:   model.TaskStatusInProgress,
			Progress: "30%",
		},
	}
	responseBody, err := common.Marshal(response)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader(responseBody)),
	}, nil
}

func (a *taskPollingFetchAdaptor) ParseTaskResult(*model.Task, *http.Response, []byte) (*relaycommon.TaskInfo, error) {
	return &relaycommon.TaskInfo{Status: model.TaskStatusInProgress}, nil
}

func (a *taskPollingFetchAdaptor) AdjustBillingOnComplete(_ *model.Task, _ *relaycommon.TaskInfo) int {
	return 0
}

func (a *taskPollingFetchAdaptor) fetchCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.taskIDs)
}

func (a *taskPollingFetchAdaptor) fetchedTaskIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.taskIDs...)
}

func TestRedactVideoResponseBodyPreservesPollingPayloadShape(t *testing.T) {
	rawVideo := strings.Repeat("a", 300)
	body, err := common.Marshal(map[string]any{
		"done": true,
		"name": "operations/provider-task",
		"response": map[string]any{
			"bytesBase64Encoded": "secret-bytes",
			"video":              rawVideo,
			"videos": []any{
				map[string]any{
					"bytesBase64Encoded": "other-secret-bytes",
					"mimeType":           "video/mp4",
					"uri":                "https://media.example/video.mp4",
				},
			},
		},
	})
	require.NoError(t, err)

	var stored map[string]any
	require.NoError(t, common.Unmarshal(redactVideoResponseBody(body), &stored))
	assert.Equal(t, true, stored["done"])
	assert.Equal(t, "operations/provider-task", stored["name"])
	response, ok := stored["response"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, response, "bytesBase64Encoded")
	assert.Equal(t, strings.Repeat("a", 256)+"...", response["video"])
	videos, ok := response["videos"].([]any)
	require.True(t, ok)
	require.Len(t, videos, 1)
	video, ok := videos[0].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, video, "bytesBase64Encoded")
	assert.Equal(t, "video/mp4", video["mimeType"])
	assert.Equal(t, "https://media.example/video.mp4", video["uri"])
}

func TestRedactVideoResponseBodyDropsInteractionInlineVideo(t *testing.T) {
	body := []byte(`{"id":"int_1","status":"completed","steps":[{"type":"model_output","content":[{"type":"video","mime_type":"video/mp4","data":"` + strings.Repeat("a", 1024) + `"},{"type":"text","text":"done"}]}]}`)

	var stored map[string]any
	require.NoError(t, common.Unmarshal(redactVideoResponseBody(body), &stored))
	content := stored["steps"].([]any)[0].(map[string]any)["content"].([]any)
	assert.Equal(t, map[string]any{"type": "video", "mime_type": "video/mp4"}, content[0])
	assert.Equal(t, "done", content[1].(map[string]any)["text"])
}

func TestRedactVideoResponseBodyKeepsUntouchedBytes(t *testing.T) {
	body := []byte(`{"name":"op","response":{"videos":[{"uri":"u","bytesBase64Encoded":"x"}],"durationSeconds":8.0,"bytesBase64Encoded":"y"},"done":true}`)

	assert.Equal(t, `{"name":"op","response":{"videos":[{"uri":"u"}],"durationSeconds":8.0},"done":true}`, string(redactVideoResponseBody(body)))
}

func seedTaskPollingChannel(t *testing.T, id int, disableSleep bool) {
	t.Helper()
	ch := &model.Channel{
		Id:     id,
		Type:   constant.ChannelTypeKling,
		Name:   "polling_channel",
		Key:    "sk-test",
		Status: common.ChannelStatusEnabled,
	}
	if disableSleep {
		ch.SetOtherSettings(dto.ChannelOtherSettings{DisableTaskPollingSleep: true})
	}
	require.NoError(t, model.DB.Create(ch).Error)
}

func seedPollingTask(t *testing.T, channelID int, publicID string, upstreamID string) *model.Task {
	t.Helper()
	task := &model.Task{
		TaskID:    publicID,
		Platform:  constant.TaskPlatform("kling"),
		UserId:    1,
		ChannelId: channelID,
		Action:    constant.TaskActionImageToVideo,
		Status:    model.TaskStatusInProgress,
		Progress:  "30%",
		CreatedAt: time.Now().Unix(),
		UpdatedAt: time.Now().Unix(),
		PrivateData: model.TaskPrivateData{
			UpstreamTaskID: upstreamID,
		},
	}
	require.NoError(t, model.DB.Create(task).Error)
	return task
}

func TestUpdateVideoTasksDefaultSleepWaitsBetweenTasks(t *testing.T) {
	truncate(t)

	const channelID = 101
	seedTaskPollingChannel(t, channelID, false)
	first := seedPollingTask(t, channelID, "task_public_1", "upstream_1")
	second := seedPollingTask(t, channelID, "task_public_2", "upstream_2")

	adaptor := &taskPollingFetchAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := UpdateVideoTasks(ctx, constant.TaskPlatform("kling"), map[int][]string{
		channelID: {
			first.GetUpstreamTaskID(),
			second.GetUpstreamTaskID(),
		},
	}, map[string]*model.Task{
		first.GetUpstreamTaskID():  first,
		second.GetUpstreamTaskID(): second,
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 1, adaptor.fetchCount())
}

func TestPollingPassesExecutingChannelTypeToAdaptor(t *testing.T) {
	truncate(t)
	const channelID = 112
	baseURL := "https://gateway.example"
	gateway := &model.Channel{Id: channelID, Type: constant.ChannelTypeNewAPI, Name: "gateway", Key: "sk-gateway", Status: common.ChannelStatusEnabled, BaseURL: &baseURL}
	gateway.HeaderOverride = common.GetPointer(`{"X-API-Key":"{api_key}"}`)
	gateway.SetOtherSettings(dto.ChannelOtherSettings{DisableTaskPollingSleep: true})
	require.NoError(t, model.DB.Create(gateway).Error)
	task := seedPollingTask(t, channelID, "task_gateway", "upstream_gateway")
	taskChannels := map[int][]string{channelID: {task.GetUpstreamTaskID()}}
	tasks := map[string]*model.Task{task.GetUpstreamTaskID(): task}

	perTask := &taskPollingFetchAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return perTask }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })
	require.NoError(t, UpdateVideoTasks(context.Background(), constant.TaskPlatform("kling"), taskChannels, tasks))
	meta := perTask.initChannelMeta()
	require.NotNil(t, meta, "per-task polling initializes the adaptor with channel metadata")
	assert.Equal(t, constant.ChannelTypeNewAPI, meta.ChannelType, "the adaptor derives the upstream kind from the channel type")
	assert.Equal(t, channelID, meta.ChannelId)
	assert.Equal(t, baseURL, meta.ChannelBaseUrl)
	assert.Equal(t, map[string]any{"X-API-Key": "{api_key}"}, meta.HeadersOverride)

	batch := &batchPollingAdaptor{}
	require.NoError(t, UpdateBatchTasks(context.Background(), batch, taskChannels, tasks))
	meta = batch.initChannelMeta()
	require.NotNil(t, meta, "batch polling initializes the adaptor with channel metadata")
	assert.Equal(t, constant.ChannelTypeNewAPI, meta.ChannelType)
	assert.Equal(t, channelID, meta.ChannelId)
	assert.Equal(t, baseURL, meta.ChannelBaseUrl)
	assert.Equal(t, map[string]any{"X-API-Key": "{api_key}"}, meta.HeadersOverride)
}

func TestDispatchPlatformUpdateUsesFetchMode(t *testing.T) {
	truncate(t)
	const channelID = 109
	seedTaskPollingChannel(t, channelID, true)
	task := seedPollingTask(t, channelID, "task_batch", "upstream_batch")
	taskChannels := map[int][]string{channelID: {task.GetUpstreamTaskID()}}
	tasks := map[string]*model.Task{task.GetUpstreamTaskID(): task}

	batch := &batchPollingAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return batch }
	DispatchPlatformUpdate(context.Background(), "batch-plugin", taskChannels, tasks)
	assert.Equal(t, 1, batch.batchCalls)
	assert.Equal(t, 0, batch.fetchCount())
	var persisted model.Task
	require.NoError(t, model.DB.First(&persisted, task.ID).Error)
	assert.Equal(t, "https://example.com/result", persisted.GetResultURL())

	perTask := &taskPollingFetchAdaptor{}
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return perTask }
	DispatchPlatformUpdate(context.Background(), "per-task-plugin", taskChannels, tasks)
	assert.Equal(t, 1, perTask.fetchCount())

	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return nil }
	assert.NotPanics(t, func() { DispatchPlatformUpdate(context.Background(), "missing-plugin", taskChannels, tasks) })
	GetTaskAdaptorFunc = previousFactory
}

func TestUpdateBatchTasksSettlesTieredUsageForTerminalStates(t *testing.T) {
	testCases := []struct {
		name        string
		status      model.TaskStatus
		units       float64
		actualQuota int
	}{
		{name: "success with usage", status: model.TaskStatusSuccess, units: 3, actualQuota: 3_000},
		{name: "failure with usage", status: model.TaskStatusFailure, units: 3, actualQuota: 0},
		{name: "success with zero usage", status: model.TaskStatusSuccess, units: 0, actualQuota: 0},
		{name: "failure with zero usage", status: model.TaskStatusFailure, units: 0, actualQuota: 0},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			truncate(t)

			const userID, tokenID, channelID = 41, 41, 141
			const initialQuota, preConsumedQuota = 10_000, 5_000
			const tokenRemain = 8_000
			seedUser(t, userID, initialQuota)
			seedToken(t, tokenID, userID, "sk-batch-tiered", tokenRemain)
			seedTaskPollingChannel(t, channelID, true)

			expression := `tier("actual", u("units"))`
			task := makeTask(userID, channelID, preConsumedQuota, tokenID, BillingSourceWallet, 0)
			task.TaskID = "task_batch_tiered_" + string(testCase.status)
			task.Platform = "batch-plugin"
			task.PrivateData.UpstreamTaskID = "upstream_batch_tiered_" + string(testCase.status)
			task.SetData(map[string]any{"provider_payload": "must-be-preserved"})
			task.PrivateData.BillingContext.TieredSnapshot = &billingexpr.BillingSnapshot{
				ExprString:       expression,
				ExprHash:         billingexpr.ExprHashString(expression),
				GroupRatio:       1,
				QuotaPerUnit:     1_000,
				ExprVersion:      1,
				TaskUsageBilling: true,
			}
			require.NoError(t, model.DB.Create(task).Error)

			upstreamID := task.GetUpstreamTaskID()
			reason := ""
			if testCase.status == model.TaskStatusFailure {
				reason = "upstream failed"
			}
			result := &BatchTaskResult{TaskInfo: relaycommon.TaskInfo{
				TaskID:     upstreamID,
				Status:     string(testCase.status),
				Reason:     reason,
				UsageFacts: map[string]any{"units": testCase.units},
			}}
			adaptor := &batchPollingAdaptor{results: map[string]*BatchTaskResult{upstreamID: result}}
			taskIDs := []string{upstreamID}
			taskMap := map[string]*model.Task{upstreamID: task}

			require.NoError(t, UpdateBatchTasks(context.Background(), adaptor, map[int][]string{channelID: taskIDs}, taskMap))

			var persisted model.Task
			require.NoError(t, model.DB.First(&persisted, task.ID).Error)
			assert.Equal(t, testCase.status, persisted.Status)
			assert.Equal(t, testCase.actualQuota, persisted.Quota)
			var persistedData map[string]any
			require.NoError(t, common.Unmarshal(persisted.Data, &persistedData))
			assert.Equal(t, "must-be-preserved", persistedData["provider_payload"])
			assert.Equal(t, initialQuota+(preConsumedQuota-testCase.actualQuota), getUserQuota(t, userID))
			assert.Equal(t, tokenRemain+(preConsumedQuota-testCase.actualQuota), getTokenRemainQuota(t, tokenID))
			assert.Equal(t, int64(1), countLogs(t))
			if testCase.status == model.TaskStatusFailure {
				log := getLastLog(t)
				require.NotNil(t, log)
				assert.Equal(t, model.LogTypeRefund, log.Type)
			}

			// A duplicate terminal response must not settle the same task twice.
			require.NoError(t, UpdateBatchTasks(context.Background(), adaptor, map[int][]string{channelID: taskIDs}, taskMap))
			assert.Equal(t, initialQuota+(preConsumedQuota-testCase.actualQuota), getUserQuota(t, userID))
			assert.Equal(t, int64(1), countLogs(t))
		})
	}
}

func TestUpdateBatchTasksRefundsFailedTieredTask(t *testing.T) {
	truncate(t)

	const userID, tokenID, channelID = 43, 43, 143
	const initialQuota, preConsumedQuota, tokenRemain = 10_000, 5_000, 8_000
	seedUser(t, userID, initialQuota)
	seedToken(t, tokenID, userID, "sk-batch-tiered-refund", tokenRemain)
	seedTaskPollingChannel(t, channelID, true)

	expression := `tier("actual", u("units"))`
	task := makeTask(userID, channelID, preConsumedQuota, tokenID, BillingSourceWallet, 0)
	task.TaskID = "task_batch_tiered_refund"
	task.Platform = "batch-plugin"
	task.PrivateData.UpstreamTaskID = "upstream_batch_tiered_refund"
	task.PrivateData.BillingContext.TieredSnapshot = &billingexpr.BillingSnapshot{
		ExprString:       expression,
		ExprHash:         billingexpr.ExprHashString(expression),
		GroupRatio:       1,
		QuotaPerUnit:     1_000,
		ExprVersion:      1,
		TaskUsageBilling: true,
		UsageFacts:       map[string]any{"units": float64(5)},
		EstimatedTier:    "actual",
	}
	require.NoError(t, model.DB.Create(task).Error)

	upstreamID := task.GetUpstreamTaskID()
	adaptor := &batchPollingAdaptor{results: map[string]*BatchTaskResult{
		upstreamID: {TaskInfo: relaycommon.TaskInfo{
			TaskID:     upstreamID,
			Status:     model.TaskStatusFailure,
			Reason:     "upstream failed",
			UsageFacts: map[string]any{"units": float64(5)},
		}},
	}}
	require.NoError(t, UpdateBatchTasks(context.Background(), adaptor, map[int][]string{channelID: {upstreamID}}, map[string]*model.Task{upstreamID: task}))

	var persisted model.Task
	require.NoError(t, model.DB.First(&persisted, task.ID).Error)
	assert.EqualValues(t, model.TaskStatusFailure, persisted.Status)
	assert.Zero(t, persisted.Quota)
	assert.Equal(t, initialQuota+preConsumedQuota, getUserQuota(t, userID))
	assert.Equal(t, tokenRemain+preConsumedQuota, getTokenRemainQuota(t, tokenID))

	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Equal(t, model.LogTypeRefund, log.Type)
	assert.Equal(t, preConsumedQuota, log.Quota)
	var other map[string]any
	require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
	assert.Equal(t, "tiered_expr", other["billing_mode"])
	assert.Equal(t, "actual", other["matched_tier"])
	facts, ok := other["usage_facts"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"units": float64(5)}, facts)
}

func TestUpdateBatchTasksRefundsFailedTaskWithoutUsageSettlement(t *testing.T) {
	truncate(t)

	const userID, tokenID, channelID = 42, 42, 142
	const initialQuota, preConsumedQuota, tokenRemain = 10_000, 4_000, 7_000
	seedUser(t, userID, initialQuota)
	seedToken(t, tokenID, userID, "sk-batch-refund", tokenRemain)
	seedTaskPollingChannel(t, channelID, true)

	task := makeTask(userID, channelID, preConsumedQuota, tokenID, BillingSourceWallet, 0)
	task.TaskID = "task_batch_refund"
	task.Platform = "batch-plugin"
	task.Properties.OriginModelName = "missing-batch-token-price"
	task.PrivateData.UpstreamTaskID = "upstream_batch_refund"
	task.PrivateData.BillingContext.OriginModelName = "missing-batch-token-price"
	require.NoError(t, model.DB.Create(task).Error)

	upstreamID := task.GetUpstreamTaskID()
	adaptor := &batchPollingAdaptor{results: map[string]*BatchTaskResult{
		upstreamID: {TaskInfo: relaycommon.TaskInfo{TaskID: upstreamID, Status: model.TaskStatusFailure, Reason: "upstream failed", TotalTokens: 123}},
	}}
	require.NoError(t, UpdateBatchTasks(context.Background(), adaptor, map[int][]string{channelID: {upstreamID}}, map[string]*model.Task{upstreamID: task}))

	assert.Equal(t, initialQuota+preConsumedQuota, getUserQuota(t, userID))
	assert.Equal(t, tokenRemain+preConsumedQuota, getTokenRemainQuota(t, tokenID))
	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Equal(t, model.LogTypeRefund, log.Type)
}

func TestUpdateVideoTasksCanSkipPollingSleepPerChannel(t *testing.T) {
	truncate(t)

	const channelID = 102
	seedTaskPollingChannel(t, channelID, true)
	first := seedPollingTask(t, channelID, "task_public_3", "upstream_3")
	second := seedPollingTask(t, channelID, "task_public_4", "upstream_4")

	adaptor := &taskPollingFetchAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	err := UpdateVideoTasks(ctx, constant.TaskPlatform("kling"), map[int][]string{
		channelID: {
			first.GetUpstreamTaskID(),
			second.GetUpstreamTaskID(),
		},
	}, map[string]*model.Task{
		first.GetUpstreamTaskID():  first,
		second.GetUpstreamTaskID(): second,
	})

	require.NoError(t, err)
	assert.Equal(t, 2, adaptor.fetchCount())
}

func TestUpdateVideoTasksDefaultSleepDoesNotBlockOtherChannels(t *testing.T) {
	truncate(t)

	const firstChannelID = 201
	const secondChannelID = 202
	seedTaskPollingChannel(t, firstChannelID, false)
	seedTaskPollingChannel(t, secondChannelID, false)
	firstChannelFirst := seedPollingTask(t, firstChannelID, "task_public_5", "upstream_a_1")
	firstChannelSecond := seedPollingTask(t, firstChannelID, "task_public_6", "upstream_a_2")
	secondChannelFirst := seedPollingTask(t, secondChannelID, "task_public_7", "upstream_b_1")
	secondChannelSecond := seedPollingTask(t, secondChannelID, "task_public_8", "upstream_b_2")

	adaptor := &taskPollingFetchAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := UpdateVideoTasks(ctx, constant.TaskPlatform("kling"), map[int][]string{
		firstChannelID: {
			firstChannelFirst.GetUpstreamTaskID(),
			firstChannelSecond.GetUpstreamTaskID(),
		},
		secondChannelID: {
			secondChannelFirst.GetUpstreamTaskID(),
			secondChannelSecond.GetUpstreamTaskID(),
		},
	}, map[string]*model.Task{
		firstChannelFirst.GetUpstreamTaskID():   firstChannelFirst,
		firstChannelSecond.GetUpstreamTaskID():  firstChannelSecond,
		secondChannelFirst.GetUpstreamTaskID():  secondChannelFirst,
		secondChannelSecond.GetUpstreamTaskID(): secondChannelSecond,
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ElementsMatch(t, []string{"upstream_a_1", "upstream_b_1"}, adaptor.fetchedTaskIDs())
}

func TestUpdateVideoTasksSlowChannelDoesNotBlockOtherChannels(t *testing.T) {
	truncate(t)

	const slowChannelID = 251
	const fastChannelID = 252
	seedTaskPollingChannel(t, slowChannelID, false)
	seedTaskPollingChannel(t, fastChannelID, true)
	slowTask := seedPollingTask(t, slowChannelID, "task_public_slow", "upstream_slow_1")
	fastFirst := seedPollingTask(t, fastChannelID, "task_public_fast_1", "upstream_fast_parallel_1")
	fastSecond := seedPollingTask(t, fastChannelID, "task_public_fast_2", "upstream_fast_parallel_2")
	// UpdateVideoTasks updates the tasks it is given (saving one also writes
	// every field back into it), so they are its own until it returns: the
	// checks below compare the upstream IDs read before it starts.
	slowID, fastFirstID, fastSecondID := slowTask.GetUpstreamTaskID(), fastFirst.GetUpstreamTaskID(), fastSecond.GetUpstreamTaskID()

	adaptor := &taskPollingFetchAdaptor{
		fetched:      make(chan string, 4),
		blockTaskID:  slowID,
		blockStarted: make(chan struct{}),
		releaseBlock: make(chan struct{}),
	}
	var releaseOnce sync.Once
	releaseBlockedTask := func() {
		releaseOnce.Do(func() {
			close(adaptor.releaseBlock)
		})
	}
	t.Cleanup(releaseBlockedTask)
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	errCh := make(chan error, 1)
	gopool.Go(func() {
		errCh <- UpdateVideoTasks(context.Background(), constant.TaskPlatform("kling"), map[int][]string{
			slowChannelID: {slowID},
			fastChannelID: {fastFirstID, fastSecondID},
		}, map[string]*model.Task{
			slowID:       slowTask,
			fastFirstID:  fastFirst,
			fastSecondID: fastSecond,
		})
	})

	select {
	case <-adaptor.blockStarted:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("slow channel did not start blocking")
	}

	require.Eventually(t, func() bool {
		fetchedTaskIDs := adaptor.fetchedTaskIDs()
		return len(fetchedTaskIDs) == 2 &&
			fetchedTaskIDs[0] == fastFirstID &&
			fetchedTaskIDs[1] == fastSecondID
	}, 500*time.Millisecond, 10*time.Millisecond)

	releaseBlockedTask()
	require.NoError(t, <-errCh)
	assert.ElementsMatch(t, []string{slowID, fastFirstID, fastSecondID}, adaptor.fetchedTaskIDs())
}

func TestUpdateVideoTasksMixedChannelSleepSettings(t *testing.T) {
	truncate(t)

	const sleepyChannelID = 301
	const fastChannelID = 302
	seedTaskPollingChannel(t, sleepyChannelID, false)
	seedTaskPollingChannel(t, fastChannelID, true)
	sleepyFirst := seedPollingTask(t, sleepyChannelID, "task_public_9", "upstream_sleepy_1")
	sleepySecond := seedPollingTask(t, sleepyChannelID, "task_public_10", "upstream_sleepy_2")
	fastFirst := seedPollingTask(t, fastChannelID, "task_public_11", "upstream_fast_1")
	fastSecond := seedPollingTask(t, fastChannelID, "task_public_12", "upstream_fast_2")

	adaptor := &taskPollingFetchAdaptor{}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := UpdateVideoTasks(ctx, constant.TaskPlatform("kling"), map[int][]string{
		sleepyChannelID: {
			sleepyFirst.GetUpstreamTaskID(),
			sleepySecond.GetUpstreamTaskID(),
		},
		fastChannelID: {
			fastFirst.GetUpstreamTaskID(),
			fastSecond.GetUpstreamTaskID(),
		},
	}, map[string]*model.Task{
		sleepyFirst.GetUpstreamTaskID():  sleepyFirst,
		sleepySecond.GetUpstreamTaskID(): sleepySecond,
		fastFirst.GetUpstreamTaskID():    fastFirst,
		fastSecond.GetUpstreamTaskID():   fastSecond,
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ElementsMatch(t, []string{"upstream_sleepy_1", "upstream_fast_1", "upstream_fast_2"}, adaptor.fetchedTaskIDs())
}

func TestUpdateSunoTasksStalePollsRefundExactlyOnce(t *testing.T) {
	truncate(t)

	const userID, tokenID, channelID = 401, 401, 401
	const initialUserQuota, initialTokenQuota, taskQuota = 10_000, 6_000, 2_500
	const publicTaskID, upstreamTaskID = "suno_public_refund_once", "suno_upstream_refund_once"

	seedUser(t, userID, initialUserQuota)
	seedToken(t, tokenID, userID, "sk-suno-refund-once", initialTokenQuota)
	baseURL := "https://suno.invalid"
	require.NoError(t, model.DB.Create(&model.Channel{
		Id:      channelID,
		Type:    constant.ChannelTypeSunoAPI,
		Name:    "suno_refund_once",
		Key:     "sk-suno-channel",
		Status:  common.ChannelStatusEnabled,
		BaseURL: &baseURL,
	}).Error)

	task := makeTask(userID, channelID, taskQuota, tokenID, BillingSourceWallet, 0)
	task.TaskID = publicTaskID
	task.Platform = constant.TaskPlatformSuno
	task.Status = model.TaskStatusInProgress
	task.Progress = "50%"
	task.SubmitTime = time.Now().Unix()
	task.PrivateData.UpstreamTaskID = upstreamTaskID
	require.NoError(t, model.DB.Create(task).Error)

	var firstPollTask model.Task
	var staleSecondPollTask model.Task
	require.NoError(t, model.DB.First(&firstPollTask, task.ID).Error)
	require.NoError(t, model.DB.First(&staleSecondPollTask, task.ID).Error)

	adaptor := &batchPollingAdaptor{results: map[string]*BatchTaskResult{
		upstreamTaskID: {TaskInfo: relaycommon.TaskInfo{
			TaskID: upstreamTaskID,
			Status: model.TaskStatusFailure,
			Reason: "upstream failed",
		}},
	}}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	require.NoError(t, updateBatchTasks(context.Background(), adaptor, channelID, []string{upstreamTaskID}, map[string]*model.Task{
		upstreamTaskID: &firstPollTask,
	}))
	require.NoError(t, updateBatchTasks(context.Background(), adaptor, channelID, []string{upstreamTaskID}, map[string]*model.Task{
		upstreamTaskID: &staleSecondPollTask,
	}))

	var reloaded model.Task
	require.NoError(t, model.DB.First(&reloaded, task.ID).Error)
	assert.EqualValues(t, model.TaskStatusFailure, reloaded.Status)
	assert.Zero(t, reloaded.Quota)
	assert.Equal(t, initialUserQuota+taskQuota, getUserQuota(t, userID))
	assert.Equal(t, initialTokenQuota+taskQuota, getTokenRemainQuota(t, tokenID))
	assert.Equal(t, int64(1), countLogs(t))
}

func TestRunTaskPollingOnceDoesNotRefundHistoricalFailedTask(t *testing.T) {
	truncate(t)

	const userID, initialQuota, taskQuota = 402, 10_000, 1_200
	seedUser(t, userID, initialQuota)

	task := makeTask(userID, 0, taskQuota, 0, BillingSourceWallet, 0)
	task.TaskID = "historical_failed_already_refunded"
	task.Status = model.TaskStatusFailure
	task.Progress = "100%"
	task.SubmitTime = time.Now().Add(-90 * 24 * time.Hour).Unix()
	task.UpdatedAt = time.Now().Add(-time.Minute).Unix()
	require.NoError(t, model.DB.Create(task).Error)

	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor {
		return &taskPollingFetchAdaptor{}
	}
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

	summary := RunTaskPollingOnce(context.Background(), nil)

	assert.Zero(t, summary.UnfinishedTasks)
	assert.Equal(t, initialQuota, getUserQuota(t, userID))
	assert.Equal(t, taskQuota, getTaskQuota(t, task.ID))
	assert.Equal(t, int64(0), countLogs(t))
}

func TestRunTaskPollingOnceContinuesAtFullProgress(t *testing.T) {
	previousLimit := constant.TaskQueryLimit
	constant.TaskQueryLimit = 100
	t.Cleanup(func() { constant.TaskQueryLimit = previousLimit })
	for _, action := range []string{constant.TaskActionTextToVideo, constant.TaskActionImageToVideo} {
		for _, progress := range []string{"99%", "100%"} {
			for _, terminal := range []string{model.TaskStatusSuccess, model.TaskStatusFailure} {
				t.Run(action+"/"+progress+"/"+terminal, func(t *testing.T) {
					truncate(t)
					const channelID, userID, initialQuota, taskQuota = 405, 405, 10_000, 1_200
					seedUser(t, userID, initialQuota)
					seedTaskPollingChannel(t, channelID, true)
					task := seedPollingTask(t, channelID, "task_progress", "upstream_progress")
					task.Action = action
					task.UserId = userID
					task.Quota = taskQuota
					task.SubmitTime = time.Now().Unix()
					require.NoError(t, model.DB.Save(task).Error)
					adaptor := &scriptedPollingAdaptor{parse: &relaycommon.TaskInfo{
						TaskID: task.GetUpstreamTaskID(), Status: model.TaskStatusInProgress, Progress: progress,
					}}
					previousFactory := GetTaskAdaptorFunc
					GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
					t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })

					assert.Equal(t, 1, RunTaskPollingOnce(context.Background(), nil).UnfinishedTasks)
					var persisted model.Task
					require.NoError(t, model.DB.First(&persisted, task.ID).Error)
					assert.EqualValues(t, model.TaskStatusInProgress, persisted.Status)
					assert.Equal(t, progress, persisted.Progress)
					assert.Zero(t, persisted.FinishTime)
					assert.Equal(t, initialQuota, getUserQuota(t, userID))
					assert.Zero(t, countLogs(t))
					require.True(t, model.HasUnfinishedSyncTasks(), "the scheduler must run again even at 100%")

					adaptor.parse = &relaycommon.TaskInfo{TaskID: task.GetUpstreamTaskID(), Status: terminal, Progress: "100%"}
					if terminal == model.TaskStatusFailure {
						adaptor.parse.Reason = "upstream finalization failed"
					}
					assert.Equal(t, 1, RunTaskPollingOnce(context.Background(), nil).UnfinishedTasks)
					require.NoError(t, model.DB.First(&persisted, task.ID).Error)
					assert.EqualValues(t, terminal, persisted.Status)
					assert.NotZero(t, persisted.FinishTime)
					if terminal == model.TaskStatusFailure {
						assert.Zero(t, persisted.Quota)
						assert.Equal(t, initialQuota+taskQuota, getUserQuota(t, userID))
						assert.EqualValues(t, 1, countLogs(t))
					} else {
						assert.Equal(t, taskQuota, persisted.Quota)
						assert.Equal(t, initialQuota, getUserQuota(t, userID))
						assert.Zero(t, countLogs(t))
					}
					quota, logs := getUserQuota(t, userID), countLogs(t)
					assert.False(t, model.HasUnfinishedSyncTasks())
					assert.Zero(t, RunTaskPollingOnce(context.Background(), nil).UnfinishedTasks)
					assert.Equal(t, quota, getUserQuota(t, userID))
					assert.Equal(t, logs, countLogs(t), "terminal tasks must not be settled or refunded again")
				})
			}
		}
	}
}

func TestSweepTimedOutTasksHonorsRefundRolloutBoundary(t *testing.T) {
	truncate(t)

	const (
		userID          = 403
		initialQuota    = 10_000
		legacyTaskQuota = 1_800
		modernTaskQuota = 1_200
	)
	seedUser(t, userID, initialQuota)

	legacyTask := makeTask(userID, 0, legacyTaskQuota, 0, BillingSourceWallet, 0)
	legacyTask.TaskID = "legacy_timeout_without_refund"
	legacyTask.Progress = "50%"
	legacyTask.SubmitTime = 1771718399 // 2026-02-21 23:59:59 UTC
	require.NoError(t, model.DB.Create(legacyTask).Error)

	modernTask := makeTask(userID, 0, modernTaskQuota, 0, BillingSourceWallet, 0)
	modernTask.TaskID = "modern_timeout_with_refund"
	modernTask.Progress = "50%"
	modernTask.SubmitTime = 1771718400 // 2026-02-22 00:00:00 UTC
	require.NoError(t, model.DB.Create(modernTask).Error)

	previousTimeout := constant.TaskTimeoutMinutes
	constant.TaskTimeoutMinutes = 1
	t.Cleanup(func() { constant.TaskTimeoutMinutes = previousTimeout })

	startTaskRefunds(context.Background(), timedOutTasks())()

	var reloadedLegacy model.Task
	var reloadedModern model.Task
	require.NoError(t, model.DB.First(&reloadedLegacy, legacyTask.ID).Error)
	require.NoError(t, model.DB.First(&reloadedModern, modernTask.ID).Error)
	assert.EqualValues(t, model.TaskStatusFailure, reloadedLegacy.Status)
	assert.EqualValues(t, model.TaskStatusFailure, reloadedModern.Status)
	assert.Zero(t, reloadedLegacy.Quota)
	assert.Zero(t, reloadedModern.Quota)
	assert.Contains(t, reloadedLegacy.FailReason, "old system")
	assert.Equal(t, "Task timed out", reloadedModern.FailReason)
	assert.Equal(t, initialQuota+modernTaskQuota, getUserQuota(t, userID))
	assert.Equal(t, int64(1), countLogs(t))
}

// TASK_TIMEOUT_MINUTES defaults to 72 hours, the longest a vendor keeps a
// task running (Ark can be configured to 72h, Vidu off-peak runs 48h).
func TestSweepTimedOutTasksAtTheDefaultDeadline(t *testing.T) {
	truncate(t)

	const userID, initialQuota, taskQuota = 404, 10_000, 1_500
	seedUser(t, userID, initialQuota)
	running := makeTask(userID, 0, taskQuota, 0, BillingSourceWallet, 0)
	running.TaskID = "running_for_60_hours"
	running.Progress = "50%"
	running.SubmitTime = time.Now().Add(-60 * time.Hour).Unix()
	require.NoError(t, model.DB.Create(running).Error)
	stuck := makeTask(userID, 0, taskQuota, 0, BillingSourceWallet, 0)
	stuck.TaskID = "running_for_73_hours"
	stuck.Progress = "100%"
	stuck.SubmitTime = time.Now().Add(-73 * time.Hour).Unix()
	require.NoError(t, model.DB.Create(stuck).Error)

	previousTimeout := constant.TaskTimeoutMinutes
	constant.TaskTimeoutMinutes = 4320
	t.Cleanup(func() { constant.TaskTimeoutMinutes = previousTimeout })

	startTaskRefunds(context.Background(), timedOutTasks())()

	var reloadedRunning, reloadedStuck model.Task
	require.NoError(t, model.DB.First(&reloadedRunning, running.ID).Error)
	require.NoError(t, model.DB.First(&reloadedStuck, stuck.ID).Error)
	assert.NotEqualValues(t, model.TaskStatusFailure, reloadedRunning.Status)
	assert.Equal(t, taskQuota, reloadedRunning.Quota)
	assert.EqualValues(t, model.TaskStatusFailure, reloadedStuck.Status)
	assert.Equal(t, "Task timed out", reloadedStuck.FailReason)
	assert.Equal(t, initialQuota+taskQuota, getUserQuota(t, userID))
	assert.Zero(t, reloadedStuck.Quota)
	startTaskRefunds(context.Background(), timedOutTasks())()
	assert.Equal(t, initialQuota+taskQuota, getUserQuota(t, userID))
	assert.EqualValues(t, 1, countLogs(t), "a timed out task is refunded only once")
}

type scriptedPollingAdaptor struct {
	statusCode int
	body       []byte
	fetchErr   error
	parse      *relaycommon.TaskInfo
	parseErr   error
}

func (a *scriptedPollingAdaptor) Init(*relaycommon.RelayInfo) {}
func (a *scriptedPollingAdaptor) FetchTask(string, string, *model.Task, string) (*http.Response, error) {
	if a.fetchErr != nil {
		return nil, a.fetchErr
	}
	code := a.statusCode
	if code == 0 {
		code = http.StatusOK
	}
	body := a.body
	if body == nil {
		body = []byte(`{}`)
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(body))}, nil
}
func (a *scriptedPollingAdaptor) ParseTaskResult(*model.Task, *http.Response, []byte) (*relaycommon.TaskInfo, error) {
	if a.parseErr != nil {
		return nil, a.parseErr
	}
	if a.parse != nil {
		return a.parse, nil
	}
	return &relaycommon.TaskInfo{Status: model.TaskStatusInProgress}, nil
}
func (a *scriptedPollingAdaptor) AdjustBillingOnComplete(*model.Task, *relaycommon.TaskInfo) int {
	return 0
}

type scriptedBatchPollingAdaptor struct {
	scriptedPollingAdaptor
	results map[string]*BatchTaskResult
}

func (a *scriptedBatchPollingAdaptor) FetchMode() string { return "batch" }
func (a *scriptedBatchPollingAdaptor) FetchBatchTasks(string, string, []*model.Task, string) (*http.Response, error) {
	return a.FetchTask("", "", nil, "")
}
func (a *scriptedBatchPollingAdaptor) ParseBatchResult([]*model.Task, *http.Response, []byte) (map[string]*BatchTaskResult, error) {
	if a.parseErr != nil {
		return nil, a.parseErr
	}
	return a.results, nil
}

func TestUpdateVideoSingleTaskPollClassification(t *testing.T) {
	testCases := []struct {
		name          string
		statusCode    int
		fetchErr      error
		parse         *relaycommon.TaskInfo
		parseErr      error
		priorFailures int
		priorState    string
		maxFailures   int
		wantStatus    model.TaskStatus
		wantFailures  int
		wantRefund    bool
		wantReason    string
		wantState     string
		wantUnchanged bool
	}{
		{
			name:          "404 fails immediately and refunds",
			statusCode:    http.StatusNotFound,
			wantStatus:    model.TaskStatusFailure,
			wantRefund:    true,
			wantReason:    "Upstream task not found",
			wantUnchanged: false,
		},
		{
			name:          "401 increments without changing status",
			statusCode:    http.StatusUnauthorized,
			wantStatus:    model.TaskStatusInProgress,
			wantFailures:  1,
			wantUnchanged: true,
		},
		{
			name:          "429 reaches threshold and refunds",
			statusCode:    http.StatusTooManyRequests,
			priorFailures: 2,
			maxFailures:   3,
			wantStatus:    model.TaskStatusFailure,
			wantFailures:  3,
			wantRefund:    true,
			wantReason:    "Failed to query the upstream task status",
		},
		{
			name:          "UNKNOWN increments",
			statusCode:    http.StatusOK,
			parse:         &relaycommon.TaskInfo{Status: model.TaskStatusUnknown, Reason: "weird"},
			wantStatus:    model.TaskStatusInProgress,
			wantFailures:  1,
			wantUnchanged: true,
		},
		{
			name:          "valid 2xx resets the failure counter",
			statusCode:    http.StatusOK,
			parse:         &relaycommon.TaskInfo{Status: model.TaskStatusInProgress},
			priorFailures: 5,
			wantStatus:    model.TaskStatusInProgress,
			wantFailures:  0,
		},
		{
			name:       "omit state preserves previous plugin state",
			statusCode: http.StatusOK,
			parse:      &relaycommon.TaskInfo{Status: model.TaskStatusInProgress},
			priorState: `{"req_key":"keep"}`,
			wantStatus: model.TaskStatusInProgress,
			wantState:  `{"req_key":"keep"}`,
		},
		{
			name:       "returned state replaces plugin state",
			statusCode: http.StatusOK,
			parse: &relaycommon.TaskInfo{
				Status:      model.TaskStatusInProgress,
				PluginState: []byte(`{"req_key":"new"}`),
			},
			priorState: `{"req_key":"old"}`,
			wantStatus: model.TaskStatusInProgress,
			wantState:  `{"req_key":"new"}`,
		},
		{
			name:          "other 4xx non-terminal is unrecognized",
			statusCode:    http.StatusBadRequest,
			parse:         &relaycommon.TaskInfo{Status: model.TaskStatusInProgress},
			wantStatus:    model.TaskStatusInProgress,
			wantFailures:  1,
			wantUnchanged: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			truncate(t)
			const userID, tokenID, channelID = 510, 510, 510
			const initialQuota, preConsumed, tokenRemain = 10_000, 4_000, 7_000
			seedUser(t, userID, initialQuota)
			seedToken(t, tokenID, userID, "sk-poll-class", tokenRemain)
			ch := &model.Channel{Id: channelID, Type: constant.ChannelTypeKling, Name: "poll", Key: "sk-test", Status: common.ChannelStatusEnabled}

			if testCase.maxFailures > 0 {
				previous := constant.TaskPollMaxFailures
				constant.TaskPollMaxFailures = testCase.maxFailures
				t.Cleanup(func() { constant.TaskPollMaxFailures = previous })
			}

			task := makeTask(userID, channelID, preConsumed, tokenID, BillingSourceWallet, 0)
			task.TaskID = "task_poll_class"
			task.PrivateData.UpstreamTaskID = "upstream_poll_class"
			task.PrivateData.PollFailures = testCase.priorFailures
			if testCase.priorState != "" {
				task.PrivateData.PluginState = []byte(testCase.priorState)
			}
			require.NoError(t, model.DB.Create(task).Error)

			adaptor := &scriptedPollingAdaptor{statusCode: testCase.statusCode, fetchErr: testCase.fetchErr, parse: testCase.parse, parseErr: testCase.parseErr}
			require.NoError(t, updateVideoSingleTask(context.Background(), adaptor, ch, task.GetUpstreamTaskID(), map[string]*model.Task{
				task.GetUpstreamTaskID(): task,
			}))

			var persisted model.Task
			require.NoError(t, model.DB.First(&persisted, task.ID).Error)
			assert.EqualValues(t, testCase.wantStatus, persisted.Status)
			assert.Equal(t, testCase.wantFailures, persisted.PrivateData.PollFailures)
			if testCase.wantUnchanged {
				assert.Empty(t, persisted.FailReason)
			}
			if testCase.wantReason != "" {
				assert.Equal(t, testCase.wantReason, persisted.FailReason)
			}
			if testCase.wantState != "" {
				assert.JSONEq(t, testCase.wantState, string(persisted.PrivateData.PluginState))
			}
			if testCase.wantRefund {
				assert.Equal(t, initialQuota+preConsumed, getUserQuota(t, userID))
				assert.Equal(t, tokenRemain+preConsumed, getTokenRemainQuota(t, tokenID))
				assert.Zero(t, persisted.Quota)
				log := getLastLog(t)
				require.NotNil(t, log)
				assert.Equal(t, model.LogTypeRefund, log.Type)
			} else {
				assert.Equal(t, initialQuota, getUserQuota(t, userID))
				assert.Equal(t, tokenRemain, getTokenRemainQuota(t, tokenID))
			}
		})
	}
}

func TestUpdateBatchTasksPollClassification(t *testing.T) {
	testCases := []struct {
		name         string
		statusCode   int
		resultStatus model.TaskStatus
		wantStatus   model.TaskStatus
		wantFailures int
		wantRefund   bool
		wantReason   string
	}{
		{
			name:       "404 fails the batch and refunds",
			statusCode: http.StatusNotFound,
			wantStatus: model.TaskStatusFailure,
			wantRefund: true,
			wantReason: "Upstream task not found",
		},
		{
			name:         "401 increments every task",
			statusCode:   http.StatusUnauthorized,
			wantStatus:   model.TaskStatusInProgress,
			wantFailures: 1,
		},
		{
			name:         "UNKNOWN increments",
			statusCode:   http.StatusOK,
			resultStatus: model.TaskStatusUnknown,
			wantStatus:   model.TaskStatusInProgress,
			wantFailures: 1,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			truncate(t)
			const userID, tokenID, channelID = 610, 610, 610
			const initialQuota, preConsumed, tokenRemain = 10_000, 4_000, 7_000
			seedUser(t, userID, initialQuota)
			seedToken(t, tokenID, userID, "sk-batch-class", tokenRemain)
			seedTaskPollingChannel(t, channelID, true)

			task := makeTask(userID, channelID, preConsumed, tokenID, BillingSourceWallet, 0)
			task.TaskID = "task_batch_class"
			task.PrivateData.UpstreamTaskID = "upstream_batch_class"
			require.NoError(t, model.DB.Create(task).Error)
			upstreamID := task.GetUpstreamTaskID()

			adaptor := &scriptedBatchPollingAdaptor{
				scriptedPollingAdaptor: scriptedPollingAdaptor{statusCode: testCase.statusCode},
			}
			if testCase.resultStatus != "" {
				adaptor.results = map[string]*BatchTaskResult{
					upstreamID: {TaskInfo: relaycommon.TaskInfo{TaskID: upstreamID, Status: string(testCase.resultStatus), Reason: "weird"}},
				}
			}

			require.NoError(t, UpdateBatchTasks(context.Background(), adaptor, map[int][]string{channelID: {upstreamID}}, map[string]*model.Task{upstreamID: task}))

			var persisted model.Task
			require.NoError(t, model.DB.First(&persisted, task.ID).Error)
			assert.EqualValues(t, testCase.wantStatus, persisted.Status)
			assert.Equal(t, testCase.wantFailures, persisted.PrivateData.PollFailures)
			if testCase.wantReason != "" {
				assert.Equal(t, testCase.wantReason, persisted.FailReason)
			}
			if testCase.wantRefund {
				assert.Equal(t, initialQuota+preConsumed, getUserQuota(t, userID))
				assert.Zero(t, persisted.Quota)
			} else {
				assert.Equal(t, initialQuota, getUserQuota(t, userID))
			}
		})
	}
}

// A task reports once, when it reaches its final state: not per poll, not
// when another poller lost the race, never when no instance may report it.
func TestTaskReportsOnceAtTheFinalState(t *testing.T) {
	truncate(t)
	const userID, tokenID, channelID = 520, 520, 520
	seedUser(t, userID, 10_000)
	seedToken(t, tokenID, userID, "sk-poll-report", 7_000)
	ch := &model.Channel{Id: channelID, Type: constant.ChannelTypeKling, Name: "poll", Key: "sk-test", Status: common.ChannelStatusEnabled}

	var reported []string
	previous := ReportTaskFunc
	ReportTaskFunc = func(task *model.Task) { reported = append(reported, task.TaskID+":"+string(task.Status)) }
	t.Cleanup(func() { ReportTaskFunc = previous })

	newTask := func(id string, plugins bool) *model.Task {
		task := makeTask(userID, channelID, 1_000, tokenID, BillingSourceWallet, 0)
		task.TaskID = id
		task.PrivateData.UpstreamTaskID = "upstream_" + id
		if plugins {
			task.PrivateData.RequestPlugins = &model.TaskRequestPlugins{Instances: []string{"audit"}}
		}
		require.NoError(t, model.DB.Create(task).Error)
		return task
	}
	reload := func(task *model.Task) *model.Task {
		var stored model.Task
		require.NoError(t, model.DB.First(&stored, task.ID).Error)
		return &stored
	}
	poll := func(task *model.Task, status model.TaskStatus) {
		adaptor := &scriptedPollingAdaptor{parse: &relaycommon.TaskInfo{Status: string(status), Url: "https://cdn.example.com/v.mp4"}}
		require.NoError(t, updateVideoSingleTask(context.Background(), adaptor, ch, task.GetUpstreamTaskID(), map[string]*model.Task{
			task.GetUpstreamTaskID(): task,
		}))
	}

	task := newTask("report_once", true)
	stale := reload(task)
	poll(task, model.TaskStatusInProgress)
	poll(reload(task), model.TaskStatusInProgress)
	assert.Empty(t, reported)

	poll(reload(task), model.TaskStatusSuccess)
	assert.Equal(t, []string{"report_once:SUCCESS"}, reported)
	// Another poller that read the row before it finished loses the update.
	poll(stale, model.TaskStatusSuccess)
	assert.Len(t, reported, 1)

	plain := newTask("no_plugins", false)
	poll(plain, model.TaskStatusSuccess)
	assert.Len(t, reported, 1)

	failed := newTask("fails", true)
	poll(failed, model.TaskStatusFailure)
	assert.Equal(t, "fails:FAILURE", reported[1])

	previousTimeout := constant.TaskTimeoutMinutes
	constant.TaskTimeoutMinutes = 1
	t.Cleanup(func() { constant.TaskTimeoutMinutes = previousTimeout })
	timedOut := newTask("times_out", true)
	require.NoError(t, model.DB.Model(&model.Task{}).Where("id = ?", timedOut.ID).Update("submit_time", time.Now().Add(-time.Hour).Unix()).Error)
	startTaskRefunds(context.Background(), timedOutTasks())()
	startTaskRefunds(context.Background(), timedOutTasks())()
	assert.Equal(t, []string{"report_once:SUCCESS", "fails:FAILURE", "times_out:FAILURE"}, reported)
}

// barrierPollingAdaptor answers a poll only once polls of all expected tasks
// are under way at the same time.
type barrierPollingAdaptor struct {
	scriptedPollingAdaptor
	arrived  *sync.WaitGroup
	allThere <-chan struct{}
}

func (a *barrierPollingAdaptor) FetchTask(baseURL string, key string, task *model.Task, proxy string) (*http.Response, error) {
	a.arrived.Done()
	select {
	case <-a.allThere:
		return a.scriptedPollingAdaptor.FetchTask(baseURL, key, task, proxy)
	case <-time.After(10 * time.Second):
		return nil, errors.New("the other channels wait for this one")
	}
}

// The platforms and channels of a pass are polled side by side: while one
// upstream has not answered yet, the tasks of the others are asked for.
func TestRunTaskPollingOncePollsPlatformsSideBySide(t *testing.T) {
	truncate(t)
	var arrived sync.WaitGroup
	allThere := make(chan struct{})
	arrived.Add(3)
	go func() { arrived.Wait(); close(allThere) }()
	for i, platform := range []constant.TaskPlatform{"kling", "suno", "61"} {
		channelID := 811 + i
		seedTaskPollingChannel(t, channelID, true)
		task := seedPollingTask(t, channelID, "side_by_side_"+string(platform), "upstream_"+string(platform))
		require.NoError(t, model.DB.Model(task).Update("platform", platform).Error)
	}
	previousFactory, previousLimit := GetTaskAdaptorFunc, constant.TaskQueryLimit
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor {
		return &barrierPollingAdaptor{arrived: &arrived, allThere: allThere}
	}
	constant.TaskQueryLimit = 1000
	t.Cleanup(func() { GetTaskAdaptorFunc, constant.TaskQueryLimit = previousFactory, previousLimit })

	var progress []int
	summary := RunTaskPollingOnce(context.Background(), func(processed, total int) {
		assert.Equal(t, 3, total)
		progress = append(progress, processed)
	})
	assert.Equal(t, TaskPollSummary{UnfinishedTasks: 3, PlatformsScanned: 3}, summary)
	assert.Equal(t, []int{0, 1, 2, 3}, progress)
	var failures int64
	require.NoError(t, model.DB.Model(&model.Task{}).Where("private_data LIKE ?", "%poll_failures%").Count(&failures).Error)
	assert.Zero(t, failures)
}

// A channel that is still polled by the pass before, whose lease was lost
// during a slow request, is left out.
func TestRunTaskPollingOnceSkipsAChannelStillBeingPolled(t *testing.T) {
	truncate(t)
	seedTaskPollingChannel(t, 821, true)
	seedTaskPollingChannel(t, 822, true)
	busy := seedPollingTask(t, 821, "busy", "upstream_busy")
	free := seedPollingTask(t, 822, "free", "upstream_free")
	adaptor := &taskPollingFetchAdaptor{}
	previousFactory, previousLimit := GetTaskAdaptorFunc, constant.TaskQueryLimit
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	constant.TaskQueryLimit = 1000
	t.Cleanup(func() { GetTaskAdaptorFunc, constant.TaskQueryLimit = previousFactory, previousLimit })

	key := taskPollKey{busy.Platform, busy.ChannelId}
	taskPollRunning.Store(key, struct{}{})
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, []string{free.GetUpstreamTaskID()}, adaptor.fetchedTaskIDs())

	taskPollRunning.Delete(key)
	RunTaskPollingOnce(context.Background(), nil)
	assert.ElementsMatch(t, []string{"upstream_free", "upstream_free", "upstream_busy"}, adaptor.fetchedTaskIDs())
}

// An upstream that accepts a query and stays silent, before its answer or in
// the middle of it, ends at the limit instead of never.
func TestDoTaskPollRequestEndsASilentUpstream(t *testing.T) {
	previousAnswer, previousTotal := taskPollAnswerTime, taskPollRequestTime
	t.Cleanup(func() { taskPollAnswerTime, taskPollRequestTime = previousAnswer, previousTotal })
	hold := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/answers":
			_, _ = io.WriteString(w, `{"status":"ok"}`)
			return
		case "/stops":
			_, _ = io.WriteString(w, `{"status":`)
			w.(http.Flusher).Flush()
		}
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(hold); upstream.Close() })
	poll := func(path string) (string, error) {
		request, err := http.NewRequest(http.MethodGet, upstream.URL+path, nil)
		require.NoError(t, err)
		response, err := DoTaskPollRequest(upstream.Client(), request)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return string(body), err
	}

	body, err := poll("/answers")
	require.NoError(t, err)
	assert.Equal(t, `{"status":"ok"}`, body)

	taskPollAnswerTime, taskPollRequestTime = 50*time.Millisecond, time.Minute
	for _, path := range []string{"/silent", "/stops"} {
		_, err = poll(path)
		assert.Equal(t, ErrTaskPollNoAnswer, err, path)
	}
	taskPollAnswerTime, taskPollRequestTime = time.Minute, 50*time.Millisecond
	_, err = poll("/stops")
	assert.Equal(t, ErrTaskPollNoAnswer, err, "the limit of the whole answer")
}

// silentTaskAdaptor does not answer for some tasks.
type silentTaskAdaptor struct {
	taskPollingFetchAdaptor
	silent map[string]bool
}

func (a *silentTaskAdaptor) FetchTask(baseURL string, key string, task *model.Task, proxy string) (*http.Response, error) {
	response, err := a.taskPollingFetchAdaptor.FetchTask(baseURL, key, task, proxy)
	if a.silent[task.GetUpstreamTaskID()] {
		return nil, ErrTaskPollNoAnswer
	}
	return response, err
}

// A query without an answer ends the pass for its channel, and the next pass
// goes on with the tasks behind it. It says nothing about the task, so it
// counts towards giving the task up only every ten minutes.
func TestUpdateVideoTasksGoesOnAfterASilentTask(t *testing.T) {
	truncate(t)
	const channelID = 831
	seedTaskPollingChannel(t, channelID, true)
	tasks := map[string]*model.Task{}
	var ids []string
	for _, id := range []string{"a", "b", "c"} {
		task := seedPollingTask(t, channelID, "public_"+id, id)
		tasks[id] = task
		ids = append(ids, id)
	}
	adaptor := &silentTaskAdaptor{silent: map[string]bool{"b": true}}
	previousFactory := GetTaskAdaptorFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })
	pass := func() []string {
		adaptor.taskIDs = nil
		require.NoError(t, UpdateVideoTasks(context.Background(), "kling", map[int][]string{channelID: ids}, tasks))
		return adaptor.fetchedTaskIDs()
	}

	assert.Equal(t, []string{"a", "b"}, pass())
	assert.Zero(t, tasks["b"].PrivateData.PollFailures)
	assert.Equal(t, []string{"c", "a", "b"}, pass())
	tasks["b"].UpdatedAt = time.Now().Add(-11 * time.Minute).Unix()
	assert.Equal(t, []string{"a", "b"}, pass(), "the pass before got to all tasks")
	assert.Equal(t, 1, tasks["b"].PrivateData.PollFailures)

	adaptor.silent = nil
	assert.Equal(t, []string{"c", "a", "b"}, pass())
	assert.Equal(t, []string{"a", "b", "c"}, pass(), "a complete pass starts over")
}

// The unfinished tasks of a deleted channel have no way to a result: they fail
// with a refund. A channel that only this server's cache does not know, and a
// database that does not answer, end no task.
func TestTasksOfADeletedChannelAreRefunded(t *testing.T) {
	previousFactory, previousCache := GetTaskAdaptorFunc, common.MemoryCacheEnabled
	t.Cleanup(func() { GetTaskAdaptorFunc, common.MemoryCacheEnabled = previousFactory, previousCache })
	const callback = "test:channels_down"
	databaseDown := false
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if databaseDown && tx.Statement.Table == "channels" {
			_ = tx.AddError(errors.New("invalid connection"))
		}
	}))
	t.Cleanup(func() { require.NoError(t, model.DB.Callback().Query().Remove(callback)) })

	for _, mode := range []string{"per_task", "batch"} {
		t.Run(mode, func(t *testing.T) {
			truncate(t)
			const userID, channelID, quota = 841, 842, 700
			seedUser(t, userID, 1000)
			GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor {
				if mode == "batch" {
					return &scriptedBatchPollingAdaptor{results: map[string]*BatchTaskResult{}}
				}
				return &scriptedPollingAdaptor{}
			}
			poll := func() (status model.TaskStatus) {
				task := makeTask(userID, channelID, quota, 0, BillingSourceWallet, 0)
				task.TaskID, task.PrivateData.UpstreamTaskID = model.GenerateTaskID(), "upstream_"+mode
				require.NoError(t, model.DB.Create(task).Error)
				DispatchPlatformUpdate(context.Background(), "kling", map[int][]string{channelID: {"upstream_" + mode}}, map[string]*model.Task{"upstream_" + mode: task})
				var stored model.Task
				require.NoError(t, model.DB.First(&stored, task.ID).Error)
				if stored.Status == model.TaskStatusFailure {
					assert.Zero(t, stored.Quota)
					assert.NotEmpty(t, stored.FailReason)
				}
				return stored.Status
			}

			databaseDown = true
			assert.EqualValues(t, model.TaskStatusInProgress, poll(), "no answer is not a deleted channel")
			databaseDown = false
			assert.Equal(t, 1000, getUserQuota(t, userID))

			assert.EqualValues(t, model.TaskStatusFailure, poll())
			assert.Equal(t, 1000+quota, getUserQuota(t, userID))
			assert.EqualValues(t, 1, countLogs(t))

			seedTaskPollingChannel(t, channelID, true)
			common.MemoryCacheEnabled = true
			assert.EqualValues(t, model.TaskStatusInProgress, poll(), "the cache does not know the channel yet")
			common.MemoryCacheEnabled = false
			assert.Equal(t, 1000+quota, getUserQuota(t, userID))
		})
	}
}

// A refund that failed together with its task is made by a later pass, once.
// The failed task that is charged for its usage keeps its charge.
func TestRunTaskPollingOnceMakesUpForARefund(t *testing.T) {
	truncate(t)
	const userID, channelID, quota = 851, 852, 700
	seedUser(t, userID, 1000)
	seedTaskPollingChannel(t, channelID, true)
	adaptor := &scriptedPollingAdaptor{parse: &relaycommon.TaskInfo{Status: model.TaskStatusFailure, Reason: "refused"}}
	previousFactory, previousLimit := GetTaskAdaptorFunc, constant.TaskQueryLimit
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	constant.TaskQueryLimit = 1000
	t.Cleanup(func() { GetTaskAdaptorFunc, constant.TaskQueryLimit = previousFactory, previousLimit })
	const callback = "test:users_down"
	databaseDown := true
	t.Cleanup(taskRefundsPaused.Clear)
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if databaseDown && tx.Statement.Table == "users" {
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		}
	}))
	t.Cleanup(func() { require.NoError(t, model.DB.Callback().Update().Remove(callback)) })
	addTask := func(upstreamID string) *model.Task {
		task := makeTask(userID, channelID, quota, 0, BillingSourceWallet, 0)
		task.TaskID, task.Platform, task.PrivateData.UpstreamTaskID = model.GenerateTaskID(), "kling", upstreamID
		require.NoError(t, model.DB.Create(task).Error)
		return task
	}
	hoursLater := func() {
		taskRefundsPaused.Clear()
		require.NoError(t, model.DB.Model(&model.Task{}).Where("1 = 1").UpdateColumn("updated_at", time.Now().Add(-time.Hour).Unix()).Error)
	}

	refundable := addTask("upstream_refundable")
	RunTaskPollingOnce(context.Background(), nil)
	var stored model.Task
	require.NoError(t, model.DB.First(&stored, refundable.ID).Error)
	assert.EqualValues(t, model.TaskStatusFailure, stored.Status)
	assert.Equal(t, quota, stored.Quota, "the refund did not go through")
	assert.Equal(t, 1000, getUserQuota(t, userID))

	databaseDown = false
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, 1000, getUserQuota(t, userID), "whoever failed the task may still be settling it")
	hoursLater()
	RunTaskPollingOnce(context.Background(), nil)
	hoursLater()
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, 1000+quota, getUserQuota(t, userID))
	assert.EqualValues(t, 1, countLogs(t))

	charged := addTask("upstream_charged")
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor {
		return &usageChargingAdaptor{*adaptor}
	}
	RunTaskPollingOnce(context.Background(), nil)
	hoursLater()
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, 500, getTaskQuota(t, charged.ID))
	assert.Equal(t, 1000+quota+200, getUserQuota(t, userID))

	// A refund that can never be made is tried once more and not again: such
	// tasks, the oldest, must not keep the others from being refunded.
	addFailed := func(owner int) *model.Task {
		task := addTask("upstream_failed")
		task.UserId, task.Status = owner, model.TaskStatusFailure
		won, err := task.UpdateWithStatus(model.TaskStatusInProgress)
		require.NoError(t, err)
		require.True(t, won)
		return task
	}
	orphan, last := addFailed(userID+1), addFailed(userID)
	hoursLater()
	due, err := model.GetTasksWithRefundDue(100, nil)
	require.NoError(t, err)
	require.Len(t, due, 2)
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, 1000+2*quota+200, getUserQuota(t, userID))
	assert.Zero(t, getTaskQuota(t, last.ID))
	assert.Equal(t, quota, getTaskQuota(t, orphan.ID))
	hoursLater()
	due, err = model.GetTasksWithRefundDue(100, nil)
	require.NoError(t, err)
	assert.Empty(t, due)
}

// A refund is paid with its COMMIT. When the answer to that gets lost, or the
// server stops right after it, a later pass does what is left, once: the usage
// counters and the log. The token gets its quota back together with the user.
func TestALaterPassFinishesAPaidRefund(t *testing.T) {
	for _, tc := range []struct {
		name string
		pay  func(t *testing.T, pool *dbfault.Pool, task *model.Task)
	}{
		{"no answer to the COMMIT, database away", func(t *testing.T, pool *dbfault.Pool, task *model.Task) {
			pool.LoseCommit, pool.Applied, pool.GoAway = true, true, true
			assert.False(t, RefundTaskQuota(context.Background(), task, "refused"))
			pool.Down.Store(false)
		}},
		{"no answer to the COMMIT after the refund", func(t *testing.T, pool *dbfault.Pool, task *model.Task) {
			pool.LoseCommit, pool.SkipCommits, pool.Applied = true, 1, true
			assert.True(t, RefundTaskQuota(context.Background(), task, "refused"))
		}},
		{"COMMIT after the refund lost", func(t *testing.T, pool *dbfault.Pool, task *model.Task) {
			pool.LoseCommit, pool.SkipCommits = true, 1
			assert.True(t, RefundTaskQuota(context.Background(), task, "refused"))
		}},
		{"server stopped after the COMMIT", func(t *testing.T, _ *dbfault.Pool, task *model.Task) {
			paid, err := task.RefundAll()
			require.NoError(t, err)
			require.True(t, paid)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			t.Cleanup(taskRefundsPaused.Clear)
			const userID, channelID, tokenID, quota = 861, 862, 863, 400
			seedUser(t, userID, 600)
			seedToken(t, tokenID, userID, "sk-paid-refund", 600)
			seedTaskPollingChannel(t, channelID, true)
			seedChargedAccounting(t, userID, channelID, tokenID, quota, 1)
			previousFactory := GetTaskAdaptorFunc
			GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return &taskPollingFetchAdaptor{} }
			t.Cleanup(func() { GetTaskAdaptorFunc = previousFactory })
			task := makeTask(userID, channelID, quota, tokenID, BillingSourceWallet, 0)
			require.NoError(t, model.DB.Create(task).Error)
			task.Status, task.FailReason = model.TaskStatusFailure, "refused"
			won, err := task.UpdateWithStatus(model.TaskStatusInProgress)
			require.NoError(t, err)
			require.True(t, won)

			tc.pay(t, dbfault.Use(t, model.DB), task)
			for range 2 {
				taskRefundsPaused.Clear()
				require.NoError(t, model.DB.Model(&model.Task{}).Where("id = ?", task.ID).UpdateColumn("updated_at", time.Now().Add(-time.Hour).Unix()).Error)
				RunTaskPollingOnce(context.Background(), nil)
				assert.Zero(t, getTaskQuota(t, task.ID))
				assert.Equal(t, 1000, getUserQuota(t, userID))
				assert.Equal(t, 1000, getTokenRemainQuota(t, tokenID))
				usedQuota, _ := getUserUsageAccounting(t, userID)
				assert.Zero(t, usedQuota)
				assert.EqualValues(t, 1, countLogs(t))
				log := getLastLog(t)
				require.NotNil(t, log)
				assert.Equal(t, model.LogTypeRefund, log.Type)
				assert.Equal(t, quota, log.Quota)
			}
		})
	}
}

// The refunds run beside the polling: one that hangs neither holds up the
// status of the other tasks nor the end of the pass for long.
func TestAHangingRefundDoesNotHoldUpThePolling(t *testing.T) {
	truncate(t)
	const userID, channelID = 871, 872
	seedUser(t, userID, 1000)
	seedTaskPollingChannel(t, channelID, true)
	overdue := makeTask(userID, channelID, 500, 0, BillingSourceWallet, 0)
	overdue.SubmitTime = time.Now().Add(-100 * time.Hour).Unix()
	overdue.PrivateData.RequestPlugins = &model.TaskRequestPlugins{Instances: []string{"audit"}}
	require.NoError(t, model.DB.Create(overdue).Error)
	running := seedPollingTask(t, channelID, "running", "upstream_running")
	require.NoError(t, model.DB.Model(running).Update("submit_time", time.Now().Unix()).Error)
	adaptor := &taskPollingFetchAdaptor{fetched: make(chan string, 1)}
	previousFactory, previousLimit, previousTimeout, previousTime := GetTaskAdaptorFunc, constant.TaskQueryLimit, constant.TaskTimeoutMinutes, taskRefundTime
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return adaptor }
	constant.TaskQueryLimit, constant.TaskTimeoutMinutes, taskRefundTime = 1000, 4320, 100*time.Millisecond
	// The report belongs to the refund and hangs as the refund would, which
	// cannot hang here: SQLite has one connection.
	previousReport := ReportTaskFunc
	release, released := make(chan struct{}), make(chan struct{})
	ReportTaskFunc = func(*model.Task) { <-release; close(released) }
	t.Cleanup(func() {
		close(release)
		select {
		case <-released:
		case <-time.After(10 * time.Second):
			t.Error("the timed out task was not reported")
		}
		taskRefundsRunning.Lock() // the goroutine of the pass has ended
		taskRefundsRunning.Unlock()
		ReportTaskFunc = previousReport
		GetTaskAdaptorFunc, constant.TaskQueryLimit, constant.TaskTimeoutMinutes, taskRefundTime = previousFactory, previousLimit, previousTimeout, previousTime
	})

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		RunTaskPollingOnce(context.Background(), nil)
	}()
	select {
	case taskID := <-adaptor.fetched:
		assert.Equal(t, "upstream_running", taskID)
	case <-time.After(10 * time.Second):
		t.Fatal("the polling waits for the refund")
	}
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass waits for the refund without end")
	}
}

// A server that stops in the middle of a pass leaves no task failed without its
// refund: only a version that knows refund_due would make it later. The refund
// that is under way is waited for, and the next pass, of whichever version, ends
// the other tasks.
func TestAStoppedPassLeavesNoFailedTaskWithoutItsRefund(t *testing.T) {
	truncate(t)
	const userID, quota = 875, 500
	seedUser(t, userID, 1000)
	for i := range 4 {
		task := makeTask(userID, 876, quota, 0, BillingSourceWallet, 0)
		task.PrivateData.RequestPlugins = &model.TaskRequestPlugins{Instances: []string{"audit"}}
		if i < 3 {
			task.TaskID, task.SubmitTime = "timed_out_"+strconv.Itoa(i), time.Now().Add(-100*time.Hour).Unix()
		} else {
			task.TaskID = "" // nothing to ask the upstream for
		}
		require.NoError(t, model.DB.Create(task).Error)
	}
	previousFactory, previousLimit, previousTimeout, previousReport := GetTaskAdaptorFunc, constant.TaskQueryLimit, constant.TaskTimeoutMinutes, ReportTaskFunc
	GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor { return &taskPollingFetchAdaptor{} }
	constant.TaskQueryLimit, constant.TaskTimeoutMinutes = 1000, 4320
	const callback = "test:task_ends"
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "tasks" {
			openBillingWork.Lock()
			defer openBillingWork.Unlock()
			assert.NotEmpty(t, openBillingWork.work, "the exit does not wait for this write")
		}
	}))
	t.Cleanup(func() {
		GetTaskAdaptorFunc, constant.TaskQueryLimit, constant.TaskTimeoutMinutes, ReportTaskFunc = previousFactory, previousLimit, previousTimeout, previousReport
		require.NoError(t, model.DB.Callback().Update().Remove(callback))
	})
	ctx, stop := context.WithCancel(context.Background())
	ReportTaskFunc = func(*model.Task) { stop() }

	RunTaskPollingOnce(ctx, nil)
	taskRefundsRunning.Lock() // the refunds beside the pass have ended
	taskRefundsRunning.Unlock()
	var unrefunded, unfinished int64
	require.NoError(t, model.DB.Model(&model.Task{}).Where("status = ? AND quota <> 0", model.TaskStatusFailure).Count(&unrefunded).Error)
	require.NoError(t, model.DB.Model(&model.Task{}).Where("status = ? AND quota = ?", model.TaskStatusInProgress, quota).Count(&unfinished).Error)
	assert.Zero(t, unrefunded)
	assert.EqualValues(t, 3, unfinished)
	assert.Equal(t, 1000+quota, getUserQuota(t, userID))

	ReportTaskFunc = func(*model.Task) {}
	RunTaskPollingOnce(context.Background(), nil)
	assert.Equal(t, 1000+4*quota, getUserQuota(t, userID))
	assert.EqualValues(t, 4, countLogs(t))
}

// When the row of a user cannot be had, each refund to this user waits for the
// lock in vain. One try is enough for all of them, and the refunds of the other
// users are made.
func TestRefundsOfAUserTheDatabaseDoesNotServeWait(t *testing.T) {
	truncate(t)
	t.Cleanup(taskRefundsPaused.Clear)
	const lockedUser, otherUser, quota = 881, 882, 500
	seedUser(t, lockedUser, 1000)
	require.NoError(t, model.DB.Create(&model.User{Id: otherUser, Username: "other_user", AffCode: "other", Quota: 1000, Status: common.UserStatusEnabled}).Error)
	const callback = "test:locked_user"
	locked, attempts := true, 0
	require.NoError(t, model.DB.Callback().Update().After("gorm:update").Register(callback, func(tx *gorm.DB) {
		if locked && tx.Statement.Table == "users" && slices.Contains(tx.Statement.Vars, any(lockedUser)) {
			attempts++
			_ = tx.AddError(&mysqldriver.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"})
		}
	}))
	t.Cleanup(func() { require.NoError(t, model.DB.Callback().Update().Remove(callback)) })
	for _, userID := range []int{lockedUser, lockedUser, lockedUser, otherUser} {
		task := makeTask(userID, 0, quota, 0, BillingSourceWallet, 0)
		task.Status, task.PrivateData.RefundDue = model.TaskStatusFailure, true
		task.UpdatedAt = time.Now().Add(-time.Hour).Unix()
		require.NoError(t, model.DB.Create(task).Error)
	}

	for range 2 {
		refundOverdueTasks(context.Background())
		assert.Equal(t, 3, attempts, "the three attempts of the first refund")
		assert.Equal(t, 1000, getUserQuota(t, lockedUser))
		assert.Equal(t, 1000+quota, getUserQuota(t, otherUser))
	}
	locked = false
	taskRefundsPaused.Clear()
	refundOverdueTasks(context.Background())
	assert.Equal(t, 1000+3*quota, getUserQuota(t, lockedUser))
	assert.EqualValues(t, 4, countLogs(t))
}

// accountPollingAdaptor polls in batches and records whose tasks it asked for
// and with which key.
type accountPollingAdaptor struct {
	batchPollingAdaptor
	accounts []string
	keys     []string
}

func (a *accountPollingAdaptor) FetchBatchTasks(baseURL, key string, tasks []*model.Task, proxy string) (*http.Response, error) {
	a.accounts = append(a.accounts, tasks[0].PrivateData.CredentialAccount)
	a.keys = append(a.keys, key)
	return a.batchPollingAdaptor.FetchBatchTasks(baseURL, key, tasks, proxy)
}

// A pass leaves a channel after its time is over. The next one, on whichever
// server, goes on where it stopped, so every task, every credential account and
// every key has its turn.
func TestPassesShareTheTasksOfASlowChannel(t *testing.T) {
	previousFactory, previousLimit, previousTime := GetTaskAdaptorFunc, constant.TaskQueryLimit, taskPollChannelTime
	constant.TaskQueryLimit, taskPollChannelTime = 1000, 0 // over after the first query
	t.Cleanup(func() {
		GetTaskAdaptorFunc, constant.TaskQueryLimit, taskPollChannelTime = previousFactory, previousLimit, previousTime
		taskPollResumeAfter.Clear()
	})
	for _, mode := range []string{"per_task", "batch by account", "batch by key"} {
		t.Run(mode, func(t *testing.T) {
			truncate(t)
			taskPollResumeAfter.Clear()
			const channelID = 891
			seedTaskPollingChannel(t, channelID, true)
			// The task ids do not follow the account names.
			for _, name := range []string{"c", "a", "b"} {
				task := seedPollingTask(t, channelID, "public_"+name, name)
				if mode == "batch by key" {
					task.PrivateData.Key = "sk-" + name
				} else {
					task.PrivateData.CredentialAccount = name
				}
				require.NoError(t, model.DB.Save(task).Error)
			}
			single, batch := &taskPollingFetchAdaptor{}, &accountPollingAdaptor{}
			GetTaskAdaptorFunc = func(constant.TaskPlatform) TaskPollingAdaptor {
				if mode == "per_task" {
					return single
				}
				return batch
			}

			for range 6 {
				result, err := common.Marshal(RunTaskPollingOnce(context.Background(), nil))
				require.NoError(t, err)
				assert.NotContains(t, string(result), "sk-", "administrators can read the result of a pass")
				require.NoError(t, model.DB.Create(&model.SystemTask{TaskID: common.GetUUID(), Type: model.SystemTaskTypeAsyncTaskPoll, Status: model.SystemTaskStatusSucceeded, Result: string(result)}).Error)
				// Another server takes the next pass.
				taskPollResumeAfter.Clear()
			}
			switch mode {
			case "per_task":
				assert.Equal(t, []string{"c", "a", "b", "c", "a", "b"}, single.fetchedTaskIDs())
			case "batch by account":
				assert.Equal(t, []string{"a", "b", "c", "a", "b", "c"}, batch.accounts)
			default:
				// In no particular order of the keys, but the same every time.
				require.Len(t, batch.keys, 6)
				assert.ElementsMatch(t, []string{"sk-a", "sk-b", "sk-c"}, batch.keys[:3])
				assert.Equal(t, batch.keys[:3], batch.keys[3:])
			}
		})
	}
}

// usageChargingAdaptor charges 500 for a task that failed after some work.
type usageChargingAdaptor struct{ scriptedPollingAdaptor }

func (*usageChargingAdaptor) AdjustBillingOnComplete(*model.Task, *relaycommon.TaskInfo) int {
	return 500
}
