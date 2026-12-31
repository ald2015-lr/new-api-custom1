package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"gorm.io/gorm"
)

// midjourneyPollSummary is the result recorded on a midjourney_poll system task
// row, summarizing one polling pass.
type midjourneyPollSummary struct {
	UnfinishedTasks int `json:"unfinished_tasks"`
	ChannelsScanned int `json:"channels_scanned"`
	NullTasksFailed int `json:"null_tasks_failed"`
}

// runMidjourneyTaskUpdateOnce performs one Midjourney polling pass synchronously.
// It honors ctx cancellation (the system-task runner cancels it when the lease
// is lost) and, when report is non-nil, reports progress as (processedChannels,
// totalChannels) so the system task surfaces a percentage.
func runMidjourneyTaskUpdateOnce(ctx context.Context, report func(processed, total int)) midjourneyPollSummary {
	summary := midjourneyPollSummary{}
	if ctx == nil {
		ctx = context.Background()
	}

	tasks := model.GetAllUnFinishTasks()
	if len(tasks) == 0 {
		return summary
	}
	summary.UnfinishedTasks = len(tasks)

	logger.LogInfo(ctx, common.LogText("unfinished tasks found: %v", len(tasks)))
	taskChannelM := make(map[int][]*model.Midjourney)
	nullTaskIds := make([]int, 0)
	for _, task := range tasks {
		if task.MjId == "" {
			// 统计失败的未完成任务
			if task.Quota == 0 {
				nullTaskIds = append(nullTaskIds, task.Id)
			} else if failMidjourneyTask(ctx, task, "Upstream task not found") {
				summary.NullTasksFailed++
			}
			continue
		}
		taskChannelM[task.ChannelId] = append(taskChannelM[task.ChannelId], task)
	}
	if len(nullTaskIds) > 0 {
		summary.NullTasksFailed += len(nullTaskIds)
		err := model.MjBulkUpdateByTaskIds(nullTaskIds, map[string]any{
			"status":   "FAILURE",
			"progress": "100%",
		})
		if err != nil {
			logger.LogError(ctx, common.LogText("Fix null mj_id task error: %v", err))
		} else {
			logger.LogInfo(ctx, common.LogText("Fix null mj_id task success: %v", nullTaskIds))
		}
	}
	if len(taskChannelM) == 0 {
		return summary
	}

	totalChannels := len(taskChannelM)
	processedChannels := 0
	for channelId, channelTasks := range taskChannelM {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if report != nil {
			report(processedChannels, totalChannels)
		}
		processedChannels++
		summary.ChannelsScanned++
		logger.LogInfo(ctx, common.LogText("channel #%d has %d unfinished tasks", channelId, len(channelTasks)))
		midjourneyChannel, err := model.CacheGetChannel(channelId)
		if err != nil {
			// The cache of this server may not know a new channel yet, and a
			// database that does not answer says nothing about the channel.
			midjourneyChannel, err = model.GetChannelById(channelId, true)
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// The channel was deleted: nobody can fetch the results any more.
			for _, task := range channelTasks {
				failMidjourneyTask(ctx, task, "Failed to get the channel information. Please contact the administrator")
			}
			continue
		}
		if err != nil {
			logger.LogError(ctx, common.LogText("CacheGetChannel: %v", err))
			continue
		}
		pollMidjourneyChannel(ctx, midjourneyChannel, channelTasks)
	}
	if report != nil && (ctx == nil || ctx.Err() == nil) {
		report(totalChannels, totalChannels)
	}
	return summary
}

// midjourneyTaskTimeout is how long a task may stay unfinished.
const midjourneyTaskTimeout = time.Hour

// pollMidjourneyChannel asks the upstream of a channel for its unfinished tasks.
// The upstream may know a task only under the key that submitted it. When that
// key is not on the task (submitted before it was stored) or no longer on the
// channel, every key of the channel is asked. A task that the upstream does not
// know fails when its time is over, like one that it does not finish; an upstream
// that does not answer ends no task.
func pollMidjourneyChannel(ctx context.Context, channel *model.Channel, tasks []*model.Midjourney) {
	keys := []string{channel.Key}
	if channel.ChannelInfo.IsMultiKey {
		keys = lo.Uniq(channel.GetKeys())
	}
	own := make(map[string][]*model.Midjourney)
	var unassigned []*model.Midjourney
	for _, task := range tasks {
		if task.ChannelKey != "" && slices.Contains(keys, task.ChannelKey) {
			own[task.ChannelKey] = append(own[task.ChannelKey], task)
		} else {
			unassigned = append(unassigned, task)
		}
	}
	var missing []*model.Midjourney
	answered := false
	for _, key := range keys {
		asked := slices.Concat(own[key], unassigned)
		if len(asked) == 0 {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		found, err := pollMidjourneyTasks(ctx, channel, key, asked)
		if errors.Is(err, context.DeadlineExceeded) {
			break // the other keys would wait for the same upstream
		}
		if err != nil {
			continue
		}
		answered = true
		notFound := func(task *model.Midjourney, _ int) bool { return !found[task.MjId] }
		missing = append(missing, lo.Filter(own[key], notFound)...)
		unassigned = lo.Filter(unassigned, notFound)
	}
	if answered {
		missing = append(missing, unassigned...)
	}
	for _, task := range missing {
		if time.Since(time.UnixMilli(task.SubmitTime)) > midjourneyTaskTimeout &&
			failMidjourneyTask(ctx, task, "Upstream task timed out (over 1 hour)") {
			logger.LogInfo(ctx, common.LogText("%s failed: %s", task.MjId, task.FailReason))
		}
	}
}

// pollMidjourneyTasks asks the upstream for tasks with one key and stores what it
// answers. It returns the ids of the tasks that the upstream knows.
func pollMidjourneyTasks(ctx context.Context, channel *model.Channel, key string, tasks []*model.Midjourney) (map[string]bool, error) {
	requestUrl := fmt.Sprintf("%s/mj/task/list-by-condition", channel.GetBaseURL())

	body, err := common.Marshal(map[string]any{
		"ids": lo.Map(tasks, func(task *model.Midjourney, _ int) string { return task.MjId }),
	})
	if err != nil {
		logger.LogError(ctx, common.LogText("Get Task marshal body error: %v", err))
		return nil, err
	}
	requestCtx, cancel := context.WithTimeout(ctx, time.Second*15)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, "POST", requestUrl, bytes.NewBuffer(body))
	if err != nil {
		logger.LogError(ctx, common.LogText("Get Task error: %v", err))
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("mj-api-secret", key)
	resp, err := service.GetHttpClient().Do(req)
	if err != nil {
		logger.LogError(ctx, common.LogText("Get Task Do req error: %v", err))
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logger.LogError(ctx, common.LogText("Get Task status code: %d", resp.StatusCode))
		return nil, fmt.Errorf("status code %d", resp.StatusCode)
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Get Mjp Task parse body error: %v", err))
		return nil, err
	}
	var responseItems []dto.MidjourneyDto
	err = common.Unmarshal(responseBody, &responseItems)
	if err != nil {
		logger.LogError(ctx, common.LogText("Get Mjp Task parse body error2: %v, body: %s", err, string(responseBody)))
		return nil, err
	}

	taskM := make(map[string]*model.Midjourney, len(tasks))
	for _, task := range tasks {
		taskM[task.MjId] = task
	}
	found := make(map[string]bool, len(responseItems))
	for _, responseItem := range responseItems {
		task := taskM[responseItem.MjId]
		if task == nil {
			logger.LogWarn(ctx, common.LogText("Midjourney task response ignored: unknown mj_id=%s", responseItem.MjId))
			continue
		}
		found[task.MjId] = true

		// 如果时间超过一小时，且进度不是100%，则认为任务失败
		if time.Since(time.UnixMilli(task.SubmitTime)) > midjourneyTaskTimeout && task.Progress != "100%" {
			responseItem.FailReason = "Upstream task timed out (over 1 hour)"
			responseItem.Status = "FAILURE"
		}
		if !checkMjTaskNeedUpdate(task, responseItem) {
			continue
		}
		preStatus := task.Status
		task.Code = 1
		task.Progress = responseItem.Progress
		task.PromptEn = responseItem.PromptEn
		task.State = responseItem.State
		task.SubmitTime = responseItem.SubmitTime
		task.StartTime = responseItem.StartTime
		task.FinishTime = responseItem.FinishTime
		task.ImageUrl = responseItem.ImageUrl
		task.Status = responseItem.Status
		task.FailReason = responseItem.FailReason
		if responseItem.Properties != nil {
			propertiesStr, _ := common.Marshal(responseItem.Properties)
			task.Properties = string(propertiesStr)
		}
		if responseItem.Buttons != nil {
			buttonStr, _ := common.Marshal(responseItem.Buttons)
			task.Buttons = string(buttonStr)
		}
		// 映射 VideoUrl
		task.VideoUrl = responseItem.VideoUrl

		// 映射 VideoUrls - 将数组序列化为 JSON 字符串
		if responseItem.VideoUrls != nil && len(responseItem.VideoUrls) > 0 {
			videoUrlsStr, err := common.Marshal(responseItem.VideoUrls)
			if err != nil {
				logger.LogError(ctx, common.LogText("failed to serialize VideoUrls: %v", err))
				task.VideoUrls = "[]" // 失败时设置为空数组
			} else {
				task.VideoUrls = string(videoUrlsStr)
			}
		} else {
			task.VideoUrls = "" // 空值时清空字段
		}

		if (task.Progress != "100%" && responseItem.FailReason != "") || (task.Progress == "100%" && task.Status == "FAILURE") {
			logger.LogInfo(ctx, common.LogText("%s failed: %s", task.MjId, task.FailReason))
			task.Progress = "100%"
			service.FailMidjourneyTask(ctx, task, preStatus, "Composition failed")
		} else if _, err := task.UpdateWithStatus(preStatus); err != nil {
			logger.LogError(ctx, common.LogText("UpdateMidjourneyTask task error: %s", err.Error()))
		}
	}
	return found, nil
}

// midjourneyChargedWithin is how long the request that submitted a task may
// still be charging for it. A refund before that would leave out the token.
const midjourneyChargedWithin = time.Minute

// failMidjourneyTask ends a task that will never have a result and gives the
// user back what it cost, once. It reports whether it did.
func failMidjourneyTask(ctx context.Context, task *model.Midjourney, reason string) bool {
	if time.Since(time.UnixMilli(task.SubmitTime)) < midjourneyChargedWithin {
		return false // left to a later pass
	}
	previousStatus := task.Status
	task.Status, task.Progress, task.FailReason = "FAILURE", "100%", reason
	return service.FailMidjourneyTask(ctx, task, previousStatus, reason)
}

func checkMjTaskNeedUpdate(oldTask *model.Midjourney, newTask dto.MidjourneyDto) bool {
	if oldTask.Code != 1 {
		return true
	}
	if oldTask.Progress != newTask.Progress {
		return true
	}
	if oldTask.PromptEn != newTask.PromptEn {
		return true
	}
	if oldTask.State != newTask.State {
		return true
	}
	if oldTask.SubmitTime != newTask.SubmitTime {
		return true
	}
	if oldTask.StartTime != newTask.StartTime {
		return true
	}
	if oldTask.FinishTime != newTask.FinishTime {
		return true
	}
	if oldTask.ImageUrl != newTask.ImageUrl {
		return true
	}
	if oldTask.Status != newTask.Status {
		return true
	}
	if oldTask.FailReason != newTask.FailReason {
		return true
	}
	if oldTask.FinishTime != newTask.FinishTime {
		return true
	}
	if oldTask.Progress != "100%" && newTask.FailReason != "" {
		return true
	}
	// 检查 VideoUrl 是否需要更新
	if oldTask.VideoUrl != newTask.VideoUrl {
		return true
	}
	// 检查 VideoUrls 是否需要更新
	if newTask.VideoUrls != nil && len(newTask.VideoUrls) > 0 {
		newVideoUrlsStr, _ := common.Marshal(newTask.VideoUrls)
		if oldTask.VideoUrls != string(newVideoUrlsStr) {
			return true
		}
	} else if oldTask.VideoUrls != "" {
		// 如果新数据没有 VideoUrls 但旧数据有，需要更新（清空）
		return true
	}

	return false
}

func GetAllMidjourney(c *gin.Context) {
	pageInfo := logPageQuery(c)

	// 解析其他查询参数
	queryParams := model.TaskQueryParams{
		ChannelID:      c.Query("channel_id"),
		MjID:           c.Query("mj_id"),
		StartTimestamp: c.Query("start_timestamp"),
		EndTimestamp:   c.Query("end_timestamp"),
	}

	items, err := model.GetAllTasks(pageInfo.GetStartIdx(), pageInfo.GetPageSize(), queryParams)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	total, atLeast, err := model.CountAllTasks(queryParams)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	for _, midjourney := range items {
		midjourney.FailReason = common.PublicErrorText(midjourney.FailReason)
		midjourney.Description = common.PublicErrorText(midjourney.Description)
		if setting.MjForwardUrlEnabled {
			midjourney.ImageUrl = system_setting.ServerAddress + "/mj/image/" + midjourney.MjId
		}
	}
	pageInfo.SetItems(items)
	common.ApiSuccess(c, newTaskPage(pageInfo, len(items), total, atLeast))
}

func GetUserMidjourney(c *gin.Context) {
	pageInfo := logPageQuery(c)

	userId := c.GetInt("id")

	queryParams := model.TaskQueryParams{
		MjID:           c.Query("mj_id"),
		StartTimestamp: c.Query("start_timestamp"),
		EndTimestamp:   c.Query("end_timestamp"),
	}

	items, err := model.GetAllUserTask(userId, pageInfo.GetStartIdx(), pageInfo.GetPageSize(), queryParams)
	if err != nil {
		answerUsageError(c, err)
		return
	}
	total, atLeast, err := model.CountAllUserTask(userId, queryParams)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	for _, midjourney := range items {
		midjourney.FailReason = common.PublicErrorText(midjourney.FailReason)
		midjourney.Description = common.PublicErrorText(midjourney.Description)
		if setting.MjForwardUrlEnabled {
			midjourney.ImageUrl = system_setting.ServerAddress + "/mj/image/" + midjourney.MjId
		}
	}
	pageInfo.SetItems(items)
	common.ApiSuccess(c, newTaskPage(pageInfo, len(items), total, atLeast))
}
