package router

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A remix names only the earlier video and a new prompt. It goes to the channel
// of that video with the key that made it, costs what a video of that length and
// size costs, and is refused with a 4xx, before anything is sent or charged, when
// the user may not have it. It used to panic on every existing video.
func TestVideoRemixContinuesOnTheChannelOfTheOriginal(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}, &model.Task{}))
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	logConsume, batchUpdate, retryTimes, savedPrices := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes, ratio_setting.ModelPrice2JSONString()
	savedBilling, savedGroups := config.GlobalConfig.ExportAllConfigs(), setting.UserUsableGroups2JSONString()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = logConsume, batchUpdate, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedBilling))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(savedGroups))
		operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, `[]`)
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = true, false, 1
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"sora-2":0.01}`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"","vip":"","auto":""}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"perf_metrics_setting.enabled":    "false",
		"group_ratio_setting.group_ratio": `{"default":1,"vip":3}`,
		"billing_setting.billing_mode":    `{"sora-2-pro":"tiered_expr"}`,
		"billing_setting.billing_expr":    `{"sora-2-pro":"tier(\"base\", u(\"seconds\") * (u(\"size\") == \"1792x1024\" ? 0.05 : 0.02))"}`,
	}))

	var received []string
	failures := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received = append(received, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
		if failures > 0 {
			failures--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"id":"video_new","object":"video","status":"queued","seconds":"8","remixed_from_video_id":"video_up"}`)
	}))
	t.Cleanup(upstream.Close)
	channel := func(name, key, group string, status int, info model.ChannelInfo) model.Channel {
		channel := model.Channel{Name: name, Key: key, Status: status, Type: constant.ChannelTypeOpenAI, Group: group, Models: "sora-2,sora-2-pro", BaseURL: &upstream.URL, AutoBan: common.GetPointer(0), ChannelInfo: info}
		require.NoError(t, model.DB.Create(&channel).Error)
		return channel
	}
	multi := channel("remix-multi", "sk-a\nsk-b\nsk-c", "default", common.ChannelStatusEnabled, model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling})
	single := channel("remix-single", "sk-single", "default", common.ChannelStatusEnabled, model.ChannelInfo{})
	gated := channel("remix-gated", "sk-gated", "svip", common.ChannelStatusEnabled, model.ChannelInfo{})
	disabled := channel("remix-disabled", "sk-disabled", "default", common.ChannelStatusManuallyDisabled, model.ChannelInfo{})
	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, `[{"group":"svip","min_topup":50,"users":[]}]`)

	user := model.User{Id: 6700000 + int(relayRouterTestUsers.Add(1)), Username: "remixer", AffCode: "remixer", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	restricted := model.User{Id: 6700000 + int(relayRouterTestUsers.Add(1)), Username: "restricted", AffCode: "restricted", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000, AccessRestrictions: `{"denied_groups":[],"denied_models":["sora"]}`}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&restricted).Error)
	token := func(key string, userID int, group, models string) {
		require.NoError(t, model.DB.Create(&model.Token{UserId: userID, Key: key, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: group, ModelLimitsEnabled: models != "", ModelLimits: models}).Error)
	}
	token("remixkey", user.Id, "", "")
	token("remixautokey", user.Id, "auto", "")
	token("remixsorakey", user.Id, "", "sora-2")
	token("remixgptkey", user.Id, "", "gpt-4o")
	token("remixrestrictedkey", restricted.Id, "", "")

	engine := gin.New()
	engine.Use(middleware.PanicRecover(), middleware.RequestId())
	SetVideoRouter(engine)
	remix := func(key, videoID string) *httptest.ResponseRecorder {
		received = nil
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/videos/"+videoID+"/remix", strings.NewReader(`{"prompt":"a night sky","seconds":"60","size":"1792x1024","model":"cheap"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+key)
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	balance := func(userID int) int {
		require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		quota, err := model.GetUserQuota(userID, true)
		require.NoError(t, err)
		return quota
	}
	original := func(owner int, platform string, channelID int, modelName, data string, private model.TaskPrivateData) *model.Task {
		private.UpstreamTaskID = "video_up"
		task := &model.Task{TaskID: model.GenerateTaskID(), Platform: constant.TaskPlatform(platform), UserId: owner, Group: "vip", ChannelId: channelID, Status: model.TaskStatusSuccess, Progress: "100%",
			Properties: model.Properties{OriginModelName: modelName, UpstreamModelName: modelName}, Data: []byte(data), PrivateData: private}
		require.NoError(t, model.DB.Create(task).Error)
		return task
	}
	charged := func(seconds float64) model.TaskPrivateData {
		return model.TaskPrivateData{BillingContext: &model.TaskBillingContext{OtherRatios: map[string]float64{"seconds": seconds}}}
	}
	keyed := charged(8)
	keyed.Key = "sk-b"
	measured := model.TaskPrivateData{BillingContext: &model.TaskBillingContext{TieredSnapshot: &billingexpr.BillingSnapshot{UsageFacts: map[string]any{"seconds": 12, "size": "1792x1024"}}}}
	openAI := strconv.Itoa(constant.ChannelTypeOpenAI)

	for _, tc := range []struct {
		name      string
		task      *model.Task
		key       string
		failures  int
		wantKeys  []string
		wantModel string
		wantCost  int
		storedKey string
	}{
		{name: "the key that made the video", task: original(user.Id, "sora", multi.Id, "sora-2", `{}`, keyed), key: "remixkey", wantKeys: []string{"sk-b"}, wantModel: "sora-2", wantCost: 8 * 5000, storedKey: "sk-b"},
		{name: "also on a retry", task: original(user.Id, "sora", multi.Id, "sora-2", `{}`, keyed), key: "remixkey", failures: 1, wantKeys: []string{"sk-b", "sk-b"}, wantModel: "sora-2", wantCost: 8 * 5000, storedKey: "sk-b"},
		{name: "a price by expression", task: original(user.Id, "sora", single.Id, "sora-2-pro", `{}`, measured), key: "remixkey", wantKeys: []string{"sk-single"}, wantModel: "sora-2-pro", wantCost: 12 * 25000},
		{name: "an expression after a price per request", task: original(user.Id, "sora", single.Id, "sora-2-pro", `{"size":"1792x1024"}`, charged(4)), key: "remixkey", wantKeys: []string{"sk-single"}, wantModel: "sora-2-pro", wantCost: 4 * 25000},
		{name: "a price per request after an expression", task: original(user.Id, "sora", single.Id, "sora-2", `{}`, measured), key: "remixkey", wantKeys: []string{"sk-single"}, wantModel: "sora-2", wantCost: 12 * 5000},
		{name: "a task from before the billing context", task: original(user.Id, openAI, single.Id, "", `{"model":"sora-2","seconds":"12","size":"1280x720"}`, model.TaskPrivateData{}), key: "remixsorakey", wantKeys: []string{"sk-single"}, wantModel: "sora-2", wantCost: 12 * 5000},
		{name: "an automatic group", task: original(user.Id, "sora", single.Id, "sora-2", `{}`, charged(4)), key: "remixautokey", wantKeys: []string{"sk-single"}, wantModel: "sora-2", wantCost: 3 * 4 * 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failures = tc.failures
			before := balance(user.Id)

			recorder := remix(tc.key, tc.task.TaskID)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			wantCalls := make([]string, len(tc.wantKeys))
			for i, key := range tc.wantKeys {
				wantCalls[i] = `POST /v1/videos/video_up/remix Bearer ` + key + ` {"model":"` + tc.wantModel + `","prompt":"a night sky"}`
			}
			assert.Equal(t, wantCalls, received)
			assert.Equal(t, tc.wantCost, before-balance(user.Id))
			var stored model.Task
			require.NoError(t, model.DB.Order("id desc").First(&stored).Error)
			assert.Equal(t, constant.TaskActionRemix, stored.Action)
			assert.Equal(t, tc.task.ChannelId, stored.ChannelId)
			assert.Equal(t, "video_new", stored.PrivateData.UpstreamTaskID)
			assert.Equal(t, tc.storedKey, stored.PrivateData.Key)
			assert.Equal(t, tc.wantCost, stored.Quota)
			var answer map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
			assert.Equal(t, stored.TaskID, answer["id"])
			assert.Equal(t, "video", answer["object"])
			assert.Equal(t, tc.task.TaskID, answer["remixed_from_video_id"])
			assert.Equal(t, tc.wantModel, answer["model"])
		})
	}

	for _, tc := range []struct {
		name, key, videoID string
		wantStatus         int
		wantText           string
	}{
		{name: "an unknown video", key: "remixkey", videoID: "task_unknown", wantStatus: http.StatusBadRequest, wantText: "task_not_exist"},
		{name: "the video of another user", key: "remixkey", videoID: original(restricted.Id, "sora", single.Id, "sora-2", `{}`, charged(8)).TaskID, wantStatus: http.StatusBadRequest, wantText: "task_not_exist"},
		{name: "a provider without remix", key: "remixkey", videoID: original(user.Id, "kling", single.Id, "kling-v1", `{}`, charged(8)).TaskID, wantStatus: http.StatusBadRequest, wantText: "remix_not_supported"},
		{name: "a disabled channel", key: "remixkey", videoID: original(user.Id, "sora", disabled.Id, "sora-2", `{}`, charged(8)).TaskID, wantStatus: http.StatusBadRequest, wantText: "task_channel_disable"},
		{name: "a channel of a gated group", key: "remixkey", videoID: original(user.Id, "sora", gated.Id, "sora-2", `{}`, charged(8)).TaskID, wantStatus: http.StatusForbidden, wantText: "group_access_denied"},
		{name: "a model denied to the user", key: "remixrestrictedkey", videoID: original(restricted.Id, "sora", single.Id, "sora-2", `{}`, charged(8)).TaskID, wantStatus: http.StatusForbidden, wantText: "access_denied"},
		{name: "a model that the key may not use", key: "remixgptkey", videoID: original(user.Id, "sora", single.Id, "sora-2", `{}`, charged(8)).TaskID, wantStatus: http.StatusForbidden, wantText: "sora-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := balance(user.Id) + balance(restricted.Id)

			recorder := remix(tc.key, tc.videoID)

			assert.Equal(t, tc.wantStatus, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), tc.wantText)
			assert.Empty(t, received)
			assert.Equal(t, before, balance(user.Id)+balance(restricted.Id))
		})
	}
}

// Submitting a task to a plugin by name, and a remix, are model requests like any
// other: the site's limit and the limit of the model count them.
func TestTaskSubmissionsCountAgainstTheModelRequestLimits(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Task{}))
	require.NoError(t, i18n.Init())
	previousEnabled, previousMinutes := setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes
	previousTotal, previousSuccess := setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount
	previousModels := setting.ModelRequestRateLimitModel2JSONString()
	t.Cleanup(func() {
		setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes = previousEnabled, previousMinutes
		setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount = previousTotal, previousSuccess
		require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(previousModels))
	})
	setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes, setting.ModelRequestRateLimitSuccessCount = true, 1, 1000
	// The channel has no key to send with, so a request that passes ends there.
	channel := model.Channel{Name: "no-key", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeSora, Group: "default", Models: "sora-2", BaseURL: common.GetPointer("http://127.0.0.1:1")}
	require.NoError(t, model.DB.Create(&channel).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "sora-2", Group: "default", Enabled: true}).Error)
	engine := gin.New()
	SetVideoRouter(engine)
	SetTaskRouter(engine)

	for _, path := range []string{"/v1/tasks/sora", "/v1/videos/task_%d/remix"} {
		for _, limit := range []struct {
			name, rules, wantText string
			siteCount             int
		}{
			{name: "site", rules: `{}`, siteCount: 1, wantText: i18n.Translate("", i18n.MsgRateLimitTotalReached, map[string]any{"Minutes": 1, "Max": 1})},
			{name: "model", rules: `{"sora-2":{"duration_minutes":1,"total_count":1,"success_count":0}}`, wantText: i18n.Translate("", i18n.MsgModelRateLimitTotalReached, map[string]any{"Model": "sora-2", "Minutes": 1, "Max": 1})},
		} {
			t.Run(path+" "+limit.name, func(t *testing.T) {
				setting.ModelRequestRateLimitCount = limit.siteCount
				require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(limit.rules))
				id := 6800000 + int(relayRouterTestUsers.Add(1))
				key := fmt.Sprintf("tasklimit%dkey", id)
				require.NoError(t, model.DB.Create(&model.User{Id: id, Username: key, AffCode: key, Status: common.UserStatusEnabled, Group: "default", Quota: 1000000}).Error)
				require.NoError(t, model.DB.Create(&model.Token{UserId: id, Key: key, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
				require.NoError(t, model.DB.Create(&model.Task{TaskID: fmt.Sprintf("task_%d", id), Platform: "sora", UserId: id, ChannelId: channel.Id, Properties: model.Properties{OriginModelName: "sora-2"}}).Error)
				send := func() *httptest.ResponseRecorder {
					recorder := httptest.NewRecorder()
					request := httptest.NewRequest(http.MethodPost, strings.ReplaceAll(path, "%d", strconv.Itoa(id)), strings.NewReader(`{"model":"sora-2"}`))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("Authorization", "Bearer "+key)
					engine.ServeHTTP(recorder, request)
					return recorder
				}

				first := send()
				require.NotEqual(t, http.StatusTooManyRequests, first.Code, first.Body.String())
				assert.Contains(t, first.Body.String(), "prompt", "the request reaches the task relay")
				second := send()
				require.Equal(t, http.StatusTooManyRequests, second.Code, second.Body.String())
				assert.Contains(t, second.Body.String(), limit.wantText)
			})
		}
	}
}
