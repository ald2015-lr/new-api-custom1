package router

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/geminifreekey"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestMain runs the package with the passive usage observer registered at
// sampling rate 1.0 when FP_TEST_OBSERVER=1, so the whole suite proves that
// observing every reply changes no response, settlement or log.
func TestMain(m *testing.M) {
	if os.Getenv("FP_TEST_OBSERVER") == "1" {
		service.RegisterRelayUsageObserver(fpTestObserver{})
		relaycommon.SetUsageObservationEnabled(true)
	}
	os.Exit(m.Run())
}

// fpTestObserver samples every reply, asks for its texts and drops it.
type fpTestObserver struct{}

func (fpTestObserver) Sample(string) (bool, bool)           { return true, true }
func (fpTestObserver) Observe(relaycommon.UsageObservation) {}

func TestListModelsSupportsOpenAIAndGeminiAuthentication(t *testing.T) {
	setupRelayRouterTestDB(t)

	user := model.User{
		Username: "models-user",
		Status:   common.UserStatusEnabled,
		Group:    "default",
		Quota:    100,
	}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{
		UserId:         user.Id,
		Key:            "modelstestkey",
		Status:         common.TokenStatusEnabled,
		ExpiredTime:    -1,
		UnlimitedQuota: true,
	}).Error)

	engine := gin.New()
	SetRelayRouter(engine)

	tests := []struct {
		name           string
		path           string
		headerName     string
		expectedObject string
		expectedField  string
	}{
		{
			name:           "OpenAI bearer token",
			path:           "/v1/models",
			headerName:     "Authorization",
			expectedObject: "list",
			expectedField:  "data",
		},
		{
			name:          "Gemini API key header",
			path:          "/v1/models",
			headerName:    "x-goog-api-key",
			expectedField: "models",
		},
		{
			name:          "Gemini API key query",
			path:          "/v1/models?key=modelstestkey",
			expectedField: "models",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			if test.headerName != "" {
				value := "modelstestkey"
				if test.headerName == "Authorization" {
					value = "Bearer " + value
				}
				request.Header.Set(test.headerName, value)
			}

			engine.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code)
			var payload map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			assert.Contains(t, payload, test.expectedField)
			assert.NotContains(t, payload, "error")
			if test.expectedObject != "" {
				assert.Equal(t, test.expectedObject, payload["object"])
			}
		})
	}
}

var relayRouterTestUsers atomic.Int64

// The relay routes run the per-model limit after Distribute, on the model the
// request names: once a user has used up a model's rule, the next request for
// that model is rejected with the rule's message before it reaches the relay.
// The NovelAI image routes, whose root-path chain is built apart from /v1,
// run it and the user-level limit too.
func TestRelayRoutesApplyThePerModelRateLimitAfterDistribute(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}))
	require.NoError(t, i18n.Init())
	previousEnabled, previousMinutes := setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes
	previousTotal, previousSuccess := setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount
	previousModels := setting.ModelRequestRateLimitModel2JSONString()
	t.Cleanup(func() {
		setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes = previousEnabled, previousMinutes
		setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount = previousTotal, previousSuccess
		require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(previousModels))
	})
	setting.ModelRequestRateLimitEnabled, setting.ModelRequestRateLimitDurationMinutes = true, 1
	setting.ModelRequestRateLimitCount, setting.ModelRequestRateLimitSuccessCount = 0, 1000
	require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(`{"ruled-model": {"duration_minutes": 1, "total_count": 1, "success_count": 0}}`))

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"ruled-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	// A user id of its own keeps the in-memory counts apart under -count.
	user := model.User{Id: 6300000 + int(relayRouterTestUsers.Add(1)), Username: "model-rule-user", Status: common.UserStatusEnabled, Group: "default", Quota: 1000000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "modelruletestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	channel := model.Channel{Name: "model-rule-upstream", Key: "sk-upstream", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: "ruled-model", BaseURL: &upstream.URL}
	require.NoError(t, model.DB.Create(&channel).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "ruled-model", Group: "default", Enabled: true}).Error)
	engine := gin.New()
	SetRelayRouter(engine)
	chat := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"ruled-model","messages":[{"role":"user","content":"hi"}]}`))
		request.Header.Set("Authorization", "Bearer modelruletestkey")
		request.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, request)
		return recorder
	}

	first := chat()
	require.NotEqual(t, http.StatusTooManyRequests, first.Code, first.Body.String())
	limited := chat()
	require.Equal(t, http.StatusTooManyRequests, limited.Code, limited.Body.String())
	ruleMessage := i18n.Translate("", i18n.MsgModelRateLimitTotalReached, map[string]any{"Model": "ruled-model", "Minutes": 1, "Max": 1})
	assert.Contains(t, limited.Body.String(), ruleMessage)

	novelAI := func(path, key, modelName string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"`+modelName+`","parameters":{"n_samples":1}}`))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	for _, path := range []string{"/ai/generate-image", "/v1/ai/generate-image-stream"} {
		recorder := novelAI(path, "modelruletestkey", "ruled-model")
		require.Equal(t, http.StatusTooManyRequests, recorder.Code, path)
		assert.Contains(t, recorder.Body.String(), ruleMessage, path)
	}

	// The user-level limit counts every request before Distribute, so a model
	// with no channel is enough: the second request of a user is rejected.
	setting.ModelRequestRateLimitCount = 1
	userMessage := i18n.Translate("", i18n.MsgRateLimitTotalReached, map[string]any{"Minutes": 1, "Max": 1})
	for _, path := range []string{"/ai/generate-image", "/v1/ai/generate-image"} {
		id := 6300000 + int(relayRouterTestUsers.Add(1))
		name := fmt.Sprintf("userlimit%d", id)
		key := name + "key"
		limitedUser := model.User{Id: id, Username: name, AffCode: name, Status: common.UserStatusEnabled, Group: "default", Quota: 1000000}
		require.NoError(t, model.DB.Create(&limitedUser).Error)
		require.NoError(t, model.DB.Create(&model.Token{UserId: limitedUser.Id, Key: key, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)

		first := novelAI(path, key, "unrouted-model")
		require.NotEqual(t, http.StatusTooManyRequests, first.Code, first.Body.String())
		second := novelAI(path, key, "unrouted-model")
		require.Equal(t, http.StatusTooManyRequests, second.Code, path)
		assert.Contains(t, second.Body.String(), userMessage, path)
	}
}

// The host's submit routes, one or more per router group, count against the
// rate limit of the API key, before a channel is chosen (there is none here),
// and reads with the used-up key still answer. Native plugin routes are in
// TestNativePluginRoutesApplyTheTokenRateLimit, Responses over WebSocket in
// TestResponsesWSRequestRunnerAppliesTheTokenRateLimit.
func TestSubmitRoutesApplyTheTokenRateLimit(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Midjourney{}))
	require.NoError(t, i18n.Init())
	engine := gin.New()
	SetRelayRouter(engine)
	SetVideoRouter(engine)
	SetTaskRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	id := 6400000 + int(relayRouterTestUsers.Add(1))
	require.NoError(t, model.DB.Create(&model.User{Id: id, Username: fmt.Sprintf("tokenlimit%d", id), Status: common.UserStatusEnabled, Group: "default", Quota: 1000000}).Error)
	send := func(method, path, key string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		body := ""
		if method == http.MethodPost {
			body = `{"model":"unrouted-model","prompt":"hi","input":"hi"}`
		}
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+key)
		request.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	for i, route := range []struct{ method, path string }{
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/v1/messages"},
		{http.MethodPost, "/v1/responses"},
		{http.MethodPost, "/v1/embeddings"},
		{http.MethodPost, "/v1/images/generations"},
		{http.MethodPost, "/v1/images/edits"},
		{http.MethodPost, "/v1beta/models/unrouted-model:generateContent"},
		{http.MethodGet, "/v1/realtime?model=unrouted-model"},
		{http.MethodPost, "/ai/generate-image"},
		{http.MethodPost, "/v1/ai/generate-image"},
		{http.MethodPost, "/mj/submit/imagine"},
		{http.MethodPost, "/fast/mj/submit/imagine"},
		{http.MethodPost, "/mj/insight-face/swap"},
		{http.MethodPost, "/v1/video/generations"},
		{http.MethodPost, "/v1/videos"},
		{http.MethodPost, "/v1/videos/task_1/remix"},
		{http.MethodPost, "/v1/tasks/suno"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			key := fmt.Sprintf("tokenlimit%dx%dkey", id, i)
			require.NoError(t, model.DB.Create(&model.Token{Id: id*100 + i, UserId: id, Key: key, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, RateLimitCount: 1, RateLimitMinutes: 1}).Error)
			first := send(route.method, route.path, key)
			require.NotEqual(t, http.StatusTooManyRequests, first.Code, first.Body.String())
			second := send(route.method, route.path, key)
			require.Equal(t, http.StatusTooManyRequests, second.Code, second.Body.String())
			assert.Contains(t, second.Body.String(), "at most 1 request(s) in 1 minute(s)")
			assert.NotEmpty(t, second.Header().Get("Retry-After"))
			for _, read := range []string{"/v1/models", "/mj/task/1/fetch", "/v1/video/generations/task_1", "/v1/tasks/task_1"} {
				assert.NotEqual(t, http.StatusTooManyRequests, send(http.MethodGet, read, key).Code, read)
			}
		})
	}
}

// legacyNovelAIPrices turns the NovelAI price table off for a test of the
// model prices: nai-diffusion-* models are billed by their own price (per
// call, ratio or expression), exactly as before the table, and no account is
// read.
func legacyNovelAIPrices(t *testing.T) {
	t.Helper()
	billing_setting.LoadNovelAIPricing(`{"enabled":false}`)
	require.False(t, billing_setting.GetNovelAIPricing().Enabled)
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
}

// novelAIUpstream is a NovelAI forwarder that records each request and
// answers with the configured response.
type novelAIUpstream struct {
	mu                                       sync.Mutex
	calls                                    int
	path, authorization, contentType, accept string
	// acceptSent tells an absent Accept from an empty one.
	acceptSent                        bool
	body                              []byte
	status                            int
	responseContentType, responseBody string
}

func (u *novelAIUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.calls++
	u.path, u.authorization, u.contentType, u.accept, u.body = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("Accept"), body
	_, u.acceptSent = r.Header["Accept"]
	status, contentType, response := u.status, u.responseContentType, u.responseBody
	u.mu.Unlock()
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, response)
}

func (u *novelAIUpstream) respond(status int, contentType, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status, u.responseContentType, u.responseBody = status, contentType, body
}

// NovelAI clients use new-api as their NovelAI host: the native image routes,
// with or without /v1, authenticate the new-api token, pick the channel by the
// model of the request JSON (the body or the multipart field request), forward
// the exact bytes and the client's Accept to the channel's /ai path with the
// channel key, and return the upstream response, which /ai/generate-image
// converts to the format NovelAI clients expect (a zip, or JSON when Accept
// names application/json) when upstream chose the other one. Each call is
// billed per image at the model's per-call price or tiered expression:
// parameters.n_samples is bounded and reserved, a success settles at the
// images the client received, and an upstream failure charges nothing and
// reaches the client as upstream sent it. A NovelAI channel (NovelAI's
// official API) and an OpenAI-type channel in front of a NovelAI-compatible
// forwarder relay alike.
func TestNovelAIImageRoutesRelayAndBillPerImage(t *testing.T) {
	for _, channelType := range []int{constant.ChannelTypeOpenAI, constant.ChannelTypeNovelAI} {
		t.Run(constant.GetChannelTypeName(channelType), func(t *testing.T) {
			testNovelAIImageRoutes(t, channelType)
		})
	}
}

func testNovelAIImageRoutes(t *testing.T, channelType int) {
	legacyNovelAIPrices(t)
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedRatios, savedCompletionRatios := ratio_setting.ModelRatio2JSONString(), ratio_setting.CompletionRatio2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(savedCompletionRatios))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	// $0.02 per image, and $0.06 per image as an expression; V5 Full is
	// priced by tokens.
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.02,"nai-retry-0":0.02,"nai-retry-1":0.02,"nai-retry-2":0.02,"nai-retry-3":0.02,"nai-retry-4":0.02,"nai-retry-5":0.02}`))
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"nai-diffusion-5-full":2}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"nai-diffusion-5-full":4}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": `{"nai-diffusion-3":"tiered_expr"}`,
		"billing_setting.billing_expr": `{"nai-diffusion-3":"tier(\"image\", fixed(0.06)) * image_count"}`,
		// controller.Relay records perf metrics on a goroutine that can outlive
		// a subtest and race with the fixture restoring globals.
		"perf_metrics_setting.enabled": "false",
	}))

	upstream := &novelAIUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	baseURL := server.URL + "/"
	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaitestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	channel := model.Channel{Name: "novelai-upstream", Key: "sk-novelai", Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: "nai-diffusion-4-5-full,nai-diffusion-3,nai-diffusion-5-full", BaseURL: &baseURL}
	require.NoError(t, model.DB.Create(&channel).Error)
	for _, name := range []string{"nai-diffusion-4-5-full", "nai-diffusion-3", "nai-diffusion-5-full"} {
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true}).Error)
	}
	engine := gin.New()
	SetRelayRouter(engine)

	send := func(path, contentType, accept string, body []byte, authorized bool) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		if accept != "" {
			request.Header.Set("Accept", accept)
		}
		if authorized {
			request.Header.Set("Authorization", "Bearer novelaitestkey")
		}
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	multipartRequest := func(requestJSON string) (string, []byte) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("request", "blob")
		require.NoError(t, err)
		_, err = io.WriteString(part, requestJSON)
		require.NoError(t, err)
		image, err := writer.CreateFormFile("image", "source.png")
		require.NoError(t, err)
		_, err = image.Write([]byte("\x89PNG\r\n\x1a\nsource"))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		return writer.FormDataContentType(), body.Bytes()
	}
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	for _, name := range []string{"image_0.png", "image_1.png"} {
		entry, err := zipWriter.Create(name)
		require.NoError(t, err)
		_, err = entry.Write([]byte("\x89PNG\r\n\x1a\n" + name))
		require.NoError(t, err)
	}
	require.NoError(t, zipWriter.Close())
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	consumeLogs := func() []model.Log {
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
		return logs
	}

	for _, path := range []string{"/ai/generate-images", "/v1/ai/annotate-image", "/ai/upscale"} {
		recorder := send(path, "application/json", "", []byte(`{"model":"nai-diffusion-4-5-full"}`), true)
		assert.Equal(t, http.StatusNotFound, recorder.Code, path)
	}
	// new-api's own rejections come in NovelAI's error shape, before anything
	// is reserved or sent: a missing token, an out-of-range n_samples (JSON or
	// multipart), a form without its request field, a form whose request
	// field another multipart parser reads from another part, and a JSON body
	// under another type or charset, which the distributor rejects before it
	// looks for a channel (unrouted-model has none).
	contentType, outOfRange := multipartRequest(`{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":129}}`)
	var withoutRequest bytes.Buffer
	formWriter := multipart.NewWriter(&withoutRequest)
	require.NoError(t, formWriter.WriteField("prompt", `{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":1}}`))
	require.NoError(t, formWriter.Close())
	shadowed := "--xyz\r\nContent-Disposition: form-data; name=\"request\"; name*=UTF-8''ignored\r\n\r\n" +
		`{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":128}}` +
		"\r\n--xyz\r\nContent-Disposition: form-data; name=\"unused\"; name*=UTF-8''request\r\n\r\n" +
		`{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":1}}` + "\r\n--xyz--\r\n"
	nSamplesMessage := i18n.Translate("", i18n.MsgNovelAINSamplesInvalid, map[string]any{"Max": dto.MaxImageN})
	canvasMessage := i18n.Translate("", i18n.MsgNovelAIDimensionsInvalid, map[string]any{"Max": relayconstant.NovelAIMaxPixels})
	contentTypeMessage := i18n.Translate("", i18n.MsgNovelAIContentTypeInvalid)
	for _, rejected := range []struct {
		path, contentType, body string
		authorized              bool
		status                  int
		message                 string
	}{
		{"/ai/generate-image", "application/json", `{"model":"nai-diffusion-4-5-full"}`, false, http.StatusUnauthorized, i18n.Translate("", i18n.MsgTokenInvalid)},
		{"/ai/generate-image-stream", "application/json", `{"model":"nai-diffusion-4-5-full"}`, false, http.StatusUnauthorized, i18n.Translate("", i18n.MsgTokenInvalid)},
		{"/v1/ai/generate-image", "application/json", `{"model":"nai-diffusion-4-5-full"}`, false, http.StatusUnauthorized, i18n.Translate("", i18n.MsgTokenInvalid)},
		{"/v1/ai/generate-image-stream", "application/json", `{"model":"nai-diffusion-4-5-full"}`, false, http.StatusUnauthorized, i18n.Translate("", i18n.MsgTokenInvalid)},
		{"/ai/generate-image", "application/json", `{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"n_samples":0}}`, true, http.StatusBadRequest, nSamplesMessage},
		{"/ai/generate-image", contentType, string(outOfRange), true, http.StatusBadRequest, nSamplesMessage},
		{"/ai/generate-image-stream", "application/json", `{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"width":"1536","height":2048}}`, true, http.StatusBadRequest, canvasMessage},
		{"/v1/ai/generate-image", formWriter.FormDataContentType(), withoutRequest.String(), true, http.StatusBadRequest, i18n.Translate("", i18n.MsgNovelAIRequestFieldMissing)},
		{"/ai/generate-image-stream", "multipart/form-data; boundary=xyz", shadowed, true, http.StatusBadRequest, i18n.Translate("", i18n.MsgNovelAIMultipartInvalid, map[string]any{"Error": ""})},
		{"/ai/generate-image", "text/plain", `{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":1}}`, true, http.StatusBadRequest, contentTypeMessage},
		{"/v1/ai/generate-image-stream", "application/json; charset=utf-7", `{"model":"nai-diffusion-4-5-full","parameters":{"n_samples":1}}`, true, http.StatusBadRequest, contentTypeMessage},
		{"/ai/generate-image", "text/plain", `{"model":"unrouted-model","parameters":{"n_samples":1}}`, true, http.StatusBadRequest, contentTypeMessage},
	} {
		recorder := send(rejected.path, rejected.contentType, "", []byte(rejected.body), rejected.authorized)
		require.Equal(t, rejected.status, recorder.Code, recorder.Body.String())
		var payload map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		assert.Equal(t, float64(rejected.status), payload["statusCode"], recorder.Body.String())
		assert.Contains(t, payload["message"], rejected.message)
	}
	require.Zero(t, upstream.calls)
	require.Empty(t, consumeLogs())
	require.Equal(t, 10_000_000, walletQuota())

	t.Run("JSON request settles at the images in the zip", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/zip", archive.String())
		requestJSON := []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":832,"height":1216,"n_samples":4}}`)
		before := walletQuota()

		recorder := send("/v1/ai/generate-image", "application/json", "", requestJSON, true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "application/zip", recorder.Header().Get("Content-Type"))
		assert.Equal(t, archive.Bytes(), recorder.Body.Bytes())
		assert.Equal(t, "/ai/generate-image", upstream.path)
		assert.Equal(t, "Bearer sk-novelai", upstream.authorization)
		assert.Equal(t, "application/json", upstream.contentType)
		assert.Equal(t, requestJSON, upstream.body)
		logs := consumeLogs()
		require.NotEmpty(t, logs)
		last := logs[len(logs)-1]
		assert.Equal(t, "nai-diffusion-4-5-full", last.ModelName)
		assert.Equal(t, 20_000, last.Quota, "two images at $0.02, not the four requested")
		assert.Contains(t, last.Content, "Image count 2")
		// NovelAI reports no usage: the prompt's estimate, and 1245 tokens
		// for each 832x1216 image delivered.
		assert.Equal(t, tokenkit.Estimate("nai-diffusion-4-5-full", "a cat"), last.PromptTokens)
		assert.Equal(t, 2*1245, last.CompletionTokens)
		assert.False(t, last.IsStream)
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("JSON request without a Content-Type reaches upstream typed as JSON", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/zip", archive.String())
		requestJSON := []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":2}}`)
		before := walletQuota()

		recorder := send("/ai/generate-image", "", "", requestJSON, true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "application/json", upstream.contentType, "the forwarder must parse the body as the JSON billing read")
		assert.Equal(t, requestJSON, upstream.body)
		assert.Equal(t, archive.Bytes(), recorder.Body.Bytes())
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("multipart request is forwarded with its boundary and settles by expression", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/json", `{"images":[{"image":"aGk="},{"image":""},{"image":"aGk="}]}`)
		contentType, body := multipartRequest(`{"input":"a fox","model":"nai-diffusion-3","action":"img2img","parameters":{"n_samples":3}}`)
		before := walletQuota()

		recorder := send("/ai/generate-image", contentType, "application/json", body, true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, `{"images":[{"image":"aGk="},{"image":""},{"image":"aGk="}]}`, recorder.Body.String())
		assert.Equal(t, "application/json", upstream.accept)
		assert.Equal(t, contentType, upstream.contentType)
		assert.Equal(t, body, upstream.body)
		logs := consumeLogs()
		last := logs[len(logs)-1]
		assert.Equal(t, "nai-diffusion-3", last.ModelName)
		assert.Equal(t, 60_000, last.Quota, "two images with a payload at $0.06")
		// The img2img source counts as an input image of NovelAI's default
		// 832x1216 canvas.
		assert.Equal(t, tokenkit.Estimate("nai-diffusion-3", "a fox")+1245, last.PromptTokens)
		assert.Equal(t, 2*1245, last.CompletionTokens)
		var other map[string]any
		require.NoError(t, common.Unmarshal([]byte(last.Other), &other))
		assert.Equal(t, float64(2), other["image_count"])
		assert.Equal(t, "tiered_expr", other["billing_mode"])
		assert.Equal(t, before-60_000, walletQuota())
	})

	// A model priced by tokens now bills the images too: (prompt +
	// completion x completion ratio) x model ratio x group ratio, the input
	// image at the default image ratio of 1.
	t.Run("a ratio price bills the prompts and the images as tokens", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/zip", archive.String())
		requestJSON := `{"input":"1girl","model":"nai-diffusion-5-full","action":"img2img","parameters":{"width":1024,"height":1024,"n_samples":2,"image":"aW1n",` +
			`"v4_prompt":{"caption":{"base_caption":"1girl, very aesthetic","char_captions":[{"char_caption":"red hair"}]}},"v4_negative_prompt":{"caption":{"base_caption":"lowres","char_captions":[]}}}}`
		before := walletQuota()

		recorder := send("/ai/generate-image", "application/json", "", []byte(requestJSON), true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		text := tokenkit.Estimate("nai-diffusion-5-full", "1girl, very aesthetic") + tokenkit.Estimate("nai-diffusion-5-full", "red hair") + tokenkit.Estimate("nai-diffusion-5-full", "lowres")
		logs := consumeLogs()
		last := logs[len(logs)-1]
		assert.Equal(t, text+1290, last.PromptTokens, "the captions, not input again, and the source image")
		assert.Equal(t, 2*1290, last.CompletionTokens)
		assert.Equal(t, (text+1290+2*1290*4)*2, last.Quota)
		var other map[string]any
		require.NoError(t, common.Unmarshal([]byte(last.Other), &other))
		assert.Equal(t, float64(1290), other["image_output"], "the input image tokens the log shows")
		assert.Equal(t, float64(1), other["image_ratio"])
		assert.Equal(t, before-last.Quota, walletQuota())
	})

	t.Run("stream that cannot be counted keeps the reserved count", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/x-msgpack", "\x82\xaaevent_type\xa5final")
		before := walletQuota()

		recorder := send("/ai/generate-image-stream", "application/json", "", []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"n_samples":2}}`), true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "application/x-msgpack", recorder.Header().Get("Content-Type"))
		assert.Equal(t, "\x82\xaaevent_type\xa5final", recorder.Body.String())
		assert.Equal(t, "/ai/generate-image-stream", upstream.path)
		logs := consumeLogs()
		last := logs[len(logs)-1]
		assert.Equal(t, 20_000, last.Quota)
		assert.Equal(t, 2*1245, last.CompletionTokens, "the two reserved images")
		assert.True(t, last.IsStream)
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("upstream failure is returned as sent and charges nothing", func(t *testing.T) {
		const failure = `{"statusCode":400,"message":"Prompt contains disallowed content"}`
		// Not the JSON type new-api's own errors use, to see it is the upstream one.
		upstream.respond(http.StatusBadRequest, "application/json", failure)
		before, loggedBefore := walletQuota(), len(consumeLogs())

		recorder := send("/ai/generate-image", "application/json", "", []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"n_samples":2}}`), true)

		require.Equal(t, http.StatusBadRequest, recorder.Code)
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
		assert.Equal(t, failure, recorder.Body.String())
		assert.Len(t, consumeLogs(), loggedBefore)
		// The reservation is refunded in the background.
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("Accept application/json gets the images of a zip as JSON", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/zip", archive.String())
		before := walletQuota()

		recorder := send("/ai/generate-image", "application/json", "application/json", []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"n_samples":4}}`), true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.True(t, upstream.acceptSent)
		assert.Equal(t, "application/json", upstream.accept)
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
		var payload struct {
			Images []struct {
				Image string `json:"image"`
			} `json:"images"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		require.Len(t, payload.Images, 2)
		for i, image := range payload.Images {
			png, err := base64.StdEncoding.DecodeString(image.Image)
			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("\x89PNG\r\n\x1a\nimage_%d.png", i), string(png))
		}
		logs := consumeLogs()
		assert.Equal(t, 20_000, logs[len(logs)-1].Quota, "the two PNGs at $0.02")
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("no Accept gets the images of JSON as a zip", func(t *testing.T) {
		upstream.respond(http.StatusOK, "application/json", `{"images":[{"image":"aGk="},{"image":""},{"image":"aGk="}]}`)
		before := walletQuota()

		recorder := send("/ai/generate-image", "application/json", "", []byte(`{"input":"a cat","model":"nai-diffusion-4-5-full","parameters":{"n_samples":3}}`), true)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.False(t, upstream.acceptSent, "a client without an Accept accepts any type; an empty Accept would name none")
		assert.Equal(t, "application/x-zip-compressed", recorder.Header().Get("Content-Type"))
		images, err := zip.NewReader(bytes.NewReader(recorder.Body.Bytes()), int64(recorder.Body.Len()))
		require.NoError(t, err)
		require.Len(t, images.File, 2)
		for i, file := range images.File {
			assert.Equal(t, fmt.Sprintf("image_%d.png", i), file.Name)
			entry, err := file.Open()
			require.NoError(t, err)
			png, err := io.ReadAll(entry)
			require.NoError(t, err)
			assert.Equal(t, "hi", string(png))
		}
		logs := consumeLogs()
		assert.Equal(t, 20_000, logs[len(logs)-1].Quota, "the two images with a payload at $0.02")
		assert.Equal(t, before-20_000, walletQuota())
	})

	// NovelAI may spend Anlas on any request that reached it, so the next
	// channel is tried only when the first provably received nothing (it, or
	// the HTTP or SOCKS proxy it goes through, could not be dialed) or
	// answered with an error status. A request it accepted and left
	// unanswered, or answered 2xx with a body that broke before the client
	// got a byte, is final and charges nothing.
	t.Run("another channel is tried only when the first did not take the request", func(t *testing.T) {
		retryTimes := common.RetryTimes
		common.RetryTimes = 2
		t.Cleanup(func() { common.RetryTimes = retryTimes })
		var firstCalls atomic.Int32
		// firstChannel reads the request, writes raw straight to the
		// connection and closes it; "" closes it without an answer.
		firstChannel := func(raw string) string {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstCalls.Add(1)
				_, _ = io.ReadAll(r.Body)
				conn, buffered, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}
				_, _ = buffered.WriteString(raw)
				_ = buffered.Flush()
				_ = conn.Close()
			}))
			t.Cleanup(server.Close)
			return server.URL
		}
		// Nothing listens on port 1 (tcpmux), so a dial there is refused at
		// once. A freshly closed ephemeral port is not safe: another process
		// can be handed it before the dial and then answer or stall it.
		const refusedAddr = "127.0.0.1:1"
		unreachable := "http://" + refusedAddr
		// Behind a proxy that cannot be dialed, a channel that would take the
		// request and leave it unanswered never sees it.
		const failure = `{"statusCode":500,"message":"overloaded"}`

		for i, tc := range []struct {
			name, firstURL, firstProxy string
			retried                    bool
		}{
			{name: "accepted and left unanswered", firstURL: firstChannel("")},
			{name: "answered 2xx and broke before the client got a byte", firstURL: firstChannel("HTTP/1.1 200 OK\r\nContent-Type: application/zip\r\nContent-Length: 1000\r\n\r\nPK")},
			{name: "could not be dialed", firstURL: unreachable, retried: true},
			{name: "its SOCKS proxy could not be dialed", firstURL: firstChannel(""), firstProxy: "socks5://" + refusedAddr, retried: true},
			{name: "its HTTP proxy could not be dialed", firstURL: firstChannel(""), firstProxy: "http://" + refusedAddr, retried: true},
			{name: "answered 5xx", firstURL: firstChannel(fmt.Sprintf("HTTP/1.1 500 Internal Server Error\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(failure), failure)), retried: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				modelName := fmt.Sprintf("nai-retry-%d", i)
				second := &novelAIUpstream{}
				second.respond(http.StatusOK, "application/zip", archive.String())
				secondServer := httptest.NewServer(second)
				t.Cleanup(secondServer.Close)
				for priority, baseURL := range map[int64]string{10: tc.firstURL, 0: secondServer.URL} {
					channel := model.Channel{Name: modelName, Key: "sk-novelai", Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: modelName, BaseURL: &baseURL, Priority: &priority, AutoBan: common.GetPointer(0)}
					if priority == 10 && tc.firstProxy != "" {
						channel.Setting = common.GetPointer(`{"proxy":"` + tc.firstProxy + `"}`)
					}
					require.NoError(t, model.DB.Create(&channel).Error)
					require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: &priority}).Error)
				}
				calledBefore, before, loggedBefore := firstCalls.Load(), walletQuota(), len(consumeLogs())

				recorder := send("/ai/generate-image", "application/json", "", []byte(`{"input":"a cat","model":"`+modelName+`","parameters":{"n_samples":2}}`), true)

				switch {
				case tc.firstProxy != "":
					assert.Equal(t, calledBefore, firstCalls.Load(), "nothing got past the proxy")
				case tc.firstURL != unreachable:
					assert.Equal(t, calledBefore+1, firstCalls.Load(), "the first channel got the request")
				}
				if !tc.retried {
					require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
					var payload map[string]any
					require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
					assert.Equal(t, float64(http.StatusInternalServerError), payload["statusCode"])
					assert.Contains(t, payload["message"], "(request id: ", "new-api's own NovelAI errors carry the request id")
					assert.Zero(t, second.calls, "the request must not be sent a second time")
					assert.Len(t, consumeLogs(), loggedBefore)
					assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
					return
				}
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				assert.Equal(t, archive.Bytes(), recorder.Body.Bytes())
				assert.Equal(t, 1, second.calls)
				logs := consumeLogs()
				require.Len(t, logs, loggedBefore+1, "billed once")
				assert.Equal(t, 20_000, logs[len(logs)-1].Quota)
				assert.Equal(t, before-20_000, walletQuota())
			})
		}
	})
}

// A NovelAI channel serves image generation only: on the NovelAI native
// routes NovelAI's own 201 zip passes through as sent, while a search on a
// model the channel lists, or a chat request on a channel that passes
// bodies through (which the conversion needs), is rejected with a 400
// before anything reaches NovelAI, and charges nothing
// (TestNovelAIChannelConvertsOpenAIImages covers the OpenAI routes).
func TestNovelAIChannelServesOnlyTheNativeRoutes(t *testing.T) {
	legacyNovelAIPrices(t)
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.02,"nai-diffusion-3":0.02,"deepseek-search":0.02}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))

	upstream := &novelAIUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-official", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaiofficialkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	// nai-diffusion-3 is served by a channel that passes request bodies
	// through; deepseek-search, the /v1/tools/search routing name, by a
	// channel that lists it by mistake.
	for modelName, setting := range map[string]string{"nai-diffusion-4-5-full": "", "nai-diffusion-3": `{"pass_through_body_enabled":true}`, constant.DeepSeekSearchModel: ""} {
		channel := model.Channel{Name: "novelai-" + modelName, Key: "pst-novelai", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default", Models: modelName, BaseURL: common.GetPointer(server.URL), Setting: common.GetPointer(setting)}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true}).Error)
	}
	engine := gin.New()
	SetRelayRouter(engine)
	// /v1/images/generations is a host protocol route.
	SetTaskPluginProtocolRouter(engine)
	send := func(path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer novelaiofficialkey")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, err := zipWriter.Create("image_0.png")
	require.NoError(t, err)
	_, err = entry.Write([]byte("\x89PNG\r\n\x1a\nimage"))
	require.NoError(t, err)
	require.NoError(t, zipWriter.Close())

	upstream.respond(http.StatusCreated, "application/x-zip-compressed", archive.String())
	recorder := send("/ai/generate-image", `{"input":"a cat","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":1}}`)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
	assert.Equal(t, "application/x-zip-compressed", recorder.Header().Get("Content-Type"))
	assert.Equal(t, archive.Bytes(), recorder.Body.Bytes())
	assert.Equal(t, "/ai/generate-image", upstream.path)
	assert.Equal(t, "Bearer pst-novelai", upstream.authorization)
	assert.Equal(t, 10_000_000-10_000, walletQuota(), "one image at $0.02")

	nativeOnly := i18n.Translate("", i18n.MsgNovelAIChannelNativeOnly)
	for _, rejected := range []struct{ path, body, message string }{
		{"/v1/chat/completions", `{"model":"nai-diffusion-3","messages":[{"role":"user","content":"a cat"}]}`, i18n.Translate("", i18n.MsgNovelAIPassThroughUnsupported)},
		{"/v1/alpha/search", `{"model":"nai-diffusion-4-5-full","query":"a cat"}`, nativeOnly},
		{"/v1/tools/search", `{"query":"a cat"}`, nativeOnly},
	} {
		t.Run(rejected.path+" "+rejected.body, func(t *testing.T) {
			calls, before := upstream.calls, walletQuota()

			recorder := send(rejected.path, rejected.body)

			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			var payload map[string]map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			assert.Contains(t, payload["error"]["message"], rejected.message)
			assert.Equal(t, calls, upstream.calls, "nothing reaches NovelAI")
			assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// The NovelAI native routes send the stored client body unchanged, as a
// channel that passes bodies through does: the egress hook of a request
// plugin instance, global or bound to the channel, checks that body, and its
// rejection answers 400 before anything reaches NovelAI or is billed, as on
// the OpenAI image route. The ingress hook of a bound instance cannot change
// the body, so the log shows it as unchecked.
func TestNovelAINativeRoutesRunTheRequestPluginEgress(t *testing.T) {
	legacyNovelAIPrices(t)
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"checked-image":0.02}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))
	registerRelayPlugin(t, `export const meta = {apiVersion: 1, key: "rp-novelai-check", name: "Check", version: "1.0.0", author: {name: "Test"}};
export function ingress(ctx, req) { return {action: "continue"}; }
export function egress(ctx, req) {
  return req.body.input.includes("forbidden") ? {action: "reject", code: "blocked.word", message: "Not allowed here"} : {action: "continue"};
}`)

	upstream := &novelAIUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, err := zipWriter.Create("image_0.png")
	require.NoError(t, err)
	_, err = entry.Write([]byte("\x89PNG\r\n\x1a\nimage"))
	require.NoError(t, err)
	require.NoError(t, zipWriter.Close())
	upstream.respond(http.StatusOK, "application/x-zip-compressed", archive.String())
	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-plugins", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaipluginkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	sent := func() (int, string) {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		return upstream.calls, string(upstream.body)
	}
	consumeLogs := func() []model.Log {
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
		return logs
	}
	type recordEntry struct {
		Plugin    string `json:"plugin"`
		Stage     string `json:"stage"`
		Unchecked bool   `json:"unchecked"`
	}

	for name, tc := range map[string]struct{ instances, setting string }{
		"global instance": {instances: `[{"id":"check","name":"Check","plugin":"rp-novelai-check","enabled":true,"global":true,"config":{}}]`},
		"bound instance":  {instances: `[{"id":"check","name":"Check","plugin":"rp-novelai-check","enabled":true,"config":{}}]`, setting: `{"request_plugins":["check"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: tc.instances}))
			t.Cleanup(func() {
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
			})
			require.NoError(t, model.DB.Where("1 = 1").Delete(&model.Ability{}).Error)
			require.NoError(t, model.DB.Where("1 = 1").Delete(&model.Channel{}).Error)
			channel := model.Channel{Name: "novelai-plugins", Key: "pst-novelai", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
				Models: "checked-image", BaseURL: common.GetPointer(server.URL), Setting: common.GetPointer(tc.setting)}
			require.NoError(t, model.DB.Create(&channel).Error)
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "checked-image", Group: "default", Enabled: true}).Error)
			engine := gin.New()
			SetRelayRouter(engine)
			send := func(body string) *httptest.ResponseRecorder {
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, "/ai/generate-image", strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer novelaipluginkey")
				engine.ServeHTTP(recorder, request)
				return recorder
			}

			calls, _ := sent()
			before := walletQuota()
			rejected := send(`{"input":"a forbidden cat","model":"checked-image","action":"generate","parameters":{"n_samples":1}}`)

			require.Equal(t, http.StatusBadRequest, rejected.Code, "%.200q", rejected.Body.String())
			var payload struct {
				Message string `json:"message"`
			}
			require.NoError(t, common.Unmarshal(rejected.Body.Bytes(), &payload))
			assert.Contains(t, payload.Message, "Not allowed here (code: blocked.word)")
			afterRejection, _ := sent()
			assert.Equal(t, calls, afterRejection, "nothing reaches NovelAI")
			assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)

			clean := `{"input":"a cat","model":"checked-image","action":"generate","parameters":{"n_samples":1}}`
			logged := len(consumeLogs())
			served := send(clean)

			require.Equal(t, http.StatusOK, served.Code, served.Body.String())
			assert.Equal(t, archive.Bytes(), served.Body.Bytes())
			afterServed, body := sent()
			assert.Equal(t, calls+1, afterServed)
			assert.Equal(t, clean, body, "the client body goes to NovelAI unchanged")
			assert.Eventually(t, func() bool { return walletQuota() == before-10_000 }, 5*time.Second, 10*time.Millisecond, "one image at $0.02")
			require.Eventually(t, func() bool { return len(consumeLogs()) == logged+1 }, 5*time.Second, 10*time.Millisecond)
			if tc.setting == "" {
				return
			}
			consumed := consumeLogs()[logged]
			var other struct {
				RequestPlugins []recordEntry `json:"request_plugins"`
			}
			require.NoError(t, common.UnmarshalJsonStr(consumed.Other, &other))
			assert.Contains(t, other.RequestPlugins, recordEntry{Plugin: "rp-novelai-check", Stage: "ingress", Unchecked: true}, consumed.Other)
		})
	}
}

// novelAIImagesUpstream is a fake NovelAI image host: it records every
// generation request and answers with the next queued response.
type novelAIImagesUpstream struct {
	mu        sync.Mutex
	requests  []novelAIRecordedRequest
	responses []novelAIQueuedResponse
}

type novelAIRecordedRequest struct {
	path, authorization, contentType, accept string
	acceptSent                               bool
	body                                     map[string]any
}

type novelAIQueuedResponse struct {
	status      int
	contentType string
	body        []byte
}

func (u *novelAIImagesUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var decoded map[string]any
	_ = common.Unmarshal(body, &decoded)
	u.mu.Lock()
	_, acceptSent := r.Header["Accept"]
	u.requests = append(u.requests, novelAIRecordedRequest{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("Accept"), acceptSent, decoded})
	response := novelAIQueuedResponse{status: http.StatusInternalServerError, contentType: "application/json", body: []byte(`{"statusCode":500,"message":"no response queued"}`)}
	if len(u.responses) > 0 {
		response, u.responses = u.responses[0], u.responses[1:]
	}
	u.mu.Unlock()
	w.Header().Set("Content-Type", response.contentType)
	w.WriteHeader(response.status)
	_, _ = w.Write(response.body)
}

func (u *novelAIImagesUpstream) queue(status int, contentType string, body []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.responses = append(u.responses, novelAIQueuedResponse{status, contentType, body})
}

func (u *novelAIImagesUpstream) last() novelAIRecordedRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.requests[len(u.requests)-1]
}

func (u *novelAIImagesUpstream) calls() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

// novelAIPNG is a real PNG of width x height in one colour.
func novelAIPNG(t *testing.T, width, height int, fill color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, img))
	return buffer.Bytes()
}

// novelAIZip is NovelAI's answer: a zip of image_0.png, image_1.png, ...
func novelAIZip(t *testing.T, images ...[]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for i, data := range images {
		entry, err := writer.Create(fmt.Sprintf("image_%d.png", i))
		require.NoError(t, err)
		_, err = entry.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return archive.Bytes()
}

// OpenAI images clients use a NovelAI channel through /v1/images/generations
// and /v1/images/edits: the request becomes NovelAI's (presets, the model's
// defaults, an edit's image and mask at the canvas size, the inpainting model
// for a mask) and goes to /ai/generate-image as JSON with the channel key and
// no Accept; NovelAI's zip, whether it answered 200 or 201, comes back as an
// OpenAI images response in the requested format with the real size and
// format and the final prompt's estimate as usage. Each call is billed per
// image the client received, at the per-call price or the tiered expression,
// with the prompt estimate and no completion tokens in the consume log. A
// request NovelAI cannot serve is rejected before anything is sent, an
// upstream failure keeps its status in an OpenAI error and charges nothing,
// and an answer without images after a 2xx is final.
func TestNovelAIChannelConvertsOpenAIImages(t *testing.T) {
	legacyNovelAIPrices(t)
	setupRelayRouterTestDB(t)
	// Refunds and quota cache updates finish on gopool workers, which read
	// globals the fixture restores: wait for them before it does.
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
	})
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	// The streams' idle timeout, which the server's startup sets.
	streamingTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = streamingTimeout })
	// $0.02 per image, and $0.06 per image as an expression.
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.02,"nai-diffusion-5-curated":0.02,"nai-diffusion-3":0.02,"nai-diffusion-4-full":0.02,"nai-diffusion-furry-3":0.02,"nai-diffusion-4-curated-preview":0.02,"nai-diffusion-4-5-curated":0.02,"nai-diffusion-5-full-medium":0.02}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": `{"nai-diffusion-5-full":"tiered_expr"}`,
		"billing_setting.billing_expr": `{"nai-diffusion-5-full":"tier(\"image\", fixed(0.06)) * image_count"}`,
		"perf_metrics_setting.enabled": "false",
	}))

	upstream := &novelAIImagesUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-openai", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaiopenaikey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	// The channels here describe the base pass, one call a request: their
	// HD pass is off (the HD subtests at the end use a channel of their own).
	channel := model.Channel{Name: "novelai-official", Key: "pst-openai", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
		Models: "nai-diffusion-4-5-full,nai-diffusion-5-full,nai-diffusion-5-curated,nai-diffusion-furry-3", BaseURL: common.GetPointer(server.URL), OtherSettings: `{"novelai_hd_disabled":true}`}
	require.NoError(t, model.DB.Create(&channel).Error)
	for _, name := range []string{"nai-diffusion-4-5-full", "nai-diffusion-5-full", "nai-diffusion-5-curated", "nai-diffusion-furry-3"} {
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true}).Error)
	}
	// This channel makes NovelAI's prompt presets opt-in.
	withoutPresets := model.Channel{Name: "novelai-without-presets", Key: "pst-plain", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
		Models: "nai-diffusion-4-full", BaseURL: common.GetPointer(server.URL), OtherSettings: `{"novelai_presets_disabled":true,"novelai_hd_disabled":true}`}
	require.NoError(t, model.DB.Create(&withoutPresets).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: withoutPresets.Id, Model: "nai-diffusion-4-full", Group: "default", Enabled: true}).Error)
	passThrough := model.Channel{Name: "novelai-pass-through", Key: "pst-pass", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
		Models: "nai-diffusion-3", BaseURL: common.GetPointer(server.URL), Setting: common.GetPointer(`{"pass_through_body_enabled":true}`)}
	require.NoError(t, model.DB.Create(&passThrough).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: passThrough.Id, Model: "nai-diffusion-3", Group: "default", Enabled: true}).Error)

	engine := gin.New()
	SetRelayRouter(engine)
	// /v1/images/generations and /v1/images/edits are host protocol routes.
	SetTaskPluginProtocolRouter(engine)
	send := func(path, contentType string, body []byte) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		// The OpenAI SDKs send this; NovelAI must still answer with its zip.
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Authorization", "Bearer novelaiopenaikey")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	lastLog := func() model.Log {
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
		require.NotEmpty(t, logs)
		return logs[len(logs)-1]
	}
	type imagesResponse struct {
		Created int64 `json:"created"`
		Data    []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
			Seed    int64  `json:"seed"`
			Size    string `json:"size"`
		} `json:"data"`
		Background   string `json:"background"`
		OutputFormat string `json:"output_format"`
		Size         string `json:"size"`
		Usage        struct {
			InputTokens        int `json:"input_tokens"`
			InputTokensDetails struct {
				TextTokens  int `json:"text_tokens"`
				ImageTokens int `json:"image_tokens"`
			} `json:"input_tokens_details"`
			OutputTokens int `json:"output_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	// decode reads an images response, whose usage is the consume log's.
	decode := func(recorder *httptest.ResponseRecorder) imagesResponse {
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
		var response imagesResponse
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.NotZero(t, response.Created)
		usage := response.Usage
		assert.Positive(t, usage.InputTokensDetails.TextTokens)
		assert.Equal(t, usage.InputTokensDetails.TextTokens+usage.InputTokensDetails.ImageTokens, usage.InputTokens)
		assert.Equal(t, usage.InputTokens+usage.OutputTokens, usage.TotalTokens)
		log := lastLog()
		assert.Equal(t, [2]int{log.PromptTokens, log.CompletionTokens}, [2]int{usage.InputTokens, usage.OutputTokens})
		return response
	}
	// promptText is the estimate of the prompts a NovelAI request sent.
	promptText := func(body map[string]any) int {
		model := body["model"].(string)
		negative := body["parameters"].(map[string]any)["negative_prompt"].(string)
		return tokenkit.Estimate(model, body["input"].(string)) + tokenkit.Estimate(model, negative)
	}
	red, blue := novelAIPNG(t, 16, 16, color.NRGBA{R: 255, A: 255}), novelAIPNG(t, 16, 16, color.NRGBA{B: 255, A: 128})

	t.Run("generation in b64_json, billed per image at the per-call price", func(t *testing.T) {
		upstream.queue(http.StatusCreated, "application/x-zip-compressed", novelAIZip(t, red, blue))
		before := walletQuota()

		recorder := send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"1girl, cat ears","n":2,"size":"1024x1024","negative_prompt":"bad hands","seed":42,"quality":"high","user":"u-1","parameters":{"steps":28}}`))

		response := decode(recorder)
		require.Len(t, response.Data, 2)
		got, err := base64.StdEncoding.DecodeString(response.Data[1].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, blue, got, "NovelAI's PNG as it sent it")
		assert.Empty(t, response.Data[0].URL)
		assert.Equal(t, []int64{42, 43}, []int64{response.Data[0].Seed, response.Data[1].Seed})
		assert.Equal(t, "png", response.OutputFormat)
		assert.Equal(t, "1024x1024", response.Size)
		assert.Equal(t, "opaque", response.Background)
		sent := upstream.last()
		assert.Equal(t, "/ai/generate-image", sent.path)
		assert.Equal(t, "Bearer pst-openai", sent.authorization)
		assert.Equal(t, "application/json", sent.contentType)
		assert.False(t, sent.acceptSent, "NovelAI answers its default zip")
		assert.Equal(t, "generate", sent.body["action"])
		assert.Equal(t, "nai-diffusion-4-5-full", sent.body["model"])
		assert.Equal(t, "1girl, cat ears, very aesthetic, masterpiece, no text", sent.body["input"])
		parameters := sent.body["parameters"].(map[string]any)
		assert.Equal(t, float64(2), parameters["n_samples"])
		assert.Equal(t, float64(28), parameters["steps"])
		assert.Equal(t, float64(42), parameters["seed"])
		assert.Contains(t, parameters["negative_prompt"], ", bad hands")
		assert.NotContains(t, sent.body, "n", "no top-level n reaches NovelAI")
		log := lastLog()
		assert.Equal(t, "nai-diffusion-4-5-full", log.ModelName)
		assert.Equal(t, 20_000, log.Quota, "two images at $0.02")
		assert.Contains(t, log.Content, "Image count 2")
		assert.Equal(t, promptText(sent.body), log.PromptTokens, "the final prompts' estimate, presets included")
		assert.Equal(t, 2*1290, log.CompletionTokens, "two 1024x1024 images")
		assert.Equal(t, 2*1290, response.Usage.OutputTokens)
		assert.Zero(t, response.Usage.InputTokensDetails.ImageTokens)
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("fewer images than reserved settle at the images received", func(t *testing.T) {
		upstream.queue(http.StatusOK, "binary/octet-stream", novelAIZip(t, red))
		before := walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat","n":3}`)))

		assert.Len(t, response.Data, 1)
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Contains(t, lastLog().Content, "Image count 1")
		assert.Equal(t, 1290, lastLog().CompletionTokens, "the image received, not the 3 reserved")
		assert.Equal(t, before-10_000, walletQuota())
	})

	// Other clients' names for the steps, the scale, the negative prompt and
	// the canvas reach NovelAI from the top level, extra_fields or
	// extra_body; presets the client wrote are sent once; a request without
	// steps gets 28. The price stays the per-call price.
	t.Run("other clients' field names and presets they wrote, at the per-call price", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		before := walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"1girl, Very Aesthetic, masterpiece, no text",`+
			`"size":"1024x1024","width":832,"height":1216,"extra_body":{"num_inference_steps":30,"cfg_scale":6,"negativePrompt":"nsfw, bad hands"}}`)))

		assert.Equal(t, "832x1216", response.Size)
		sent := upstream.last()
		assert.Equal(t, "1girl, Very Aesthetic, masterpiece, no text", sent.body["input"], "the quality tags the prompt holds are not added again")
		parameters := sent.body["parameters"].(map[string]any)
		assert.Equal(t, [4]any{float64(832), float64(1216), float64(30), float64(6)}, [4]any{parameters["width"], parameters["height"], parameters["steps"], parameters["scale"]})
		negative := parameters["negative_prompt"].(string)
		assert.True(t, strings.HasPrefix(negative, "lowres, ") && strings.HasSuffix(negative, ", nsfw, bad hands"), negative)
		assert.Equal(t, 1, strings.Count(negative, "nsfw"), "the client's nsfw is not added again")
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Contains(t, lastLog().Content, "Image count 1")
		assert.Equal(t, 1245, lastLog().CompletionTokens, "one 832x1216 image")
		assert.Equal(t, promptText(sent.body), lastLog().PromptTokens)
		assert.Equal(t, before-10_000, walletQuota())

		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		recorder := send("/v1/chat/completions", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"extra_fields":{"guidance_scale":4,"uc":"bad hands"}}`))

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		parameters = upstream.last().body["parameters"].(map[string]any)
		assert.Equal(t, [2]any{float64(28), float64(4)}, [2]any{parameters["steps"], parameters["scale"]}, "the default 28 steps")
		assert.True(t, strings.HasSuffix(parameters["negative_prompt"].(string), ", bad hands"))
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Equal(t, before-20_000, walletQuota())

		// Another client's canvas, guidance and steps past NovelAI's range
		// are fitted into it, as size is, and the quality tags it wrote are
		// not added again, whatever their order.
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		response = decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"masterpiece, 1girl, very aesthetic",`+
			`"width":1000,"height":1000,"cfg_scale":12,"num_inference_steps":60}`)))

		assert.Equal(t, "1024x1024", response.Size)
		sent = upstream.last()
		assert.Equal(t, "masterpiece, 1girl, very aesthetic, no text", sent.body["input"])
		parameters = sent.body["parameters"].(map[string]any)
		assert.Equal(t, [4]any{float64(1024), float64(1024), float64(50), float64(10)}, [4]any{parameters["width"], parameters["height"], parameters["steps"], parameters["scale"]})
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Contains(t, lastLog().Content, "Image count 1")
		assert.Equal(t, before-30_000, walletQuota())
	})

	t.Run("url and jpeg, settled by expression", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, blue, red))
		before := walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-5-full","prompt":"a fox","n":2,"response_format":"url","output_format":"jpeg","output_compression":80}`)))

		require.Len(t, response.Data, 2)
		encoded, ok := strings.CutPrefix(response.Data[0].URL, "data:image/jpeg;base64,")
		require.True(t, ok, response.Data[0].URL[:min(40, len(response.Data[0].URL))])
		data, err := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, err)
		_, err = jpeg.Decode(bytes.NewReader(data))
		require.NoError(t, err)
		assert.Empty(t, response.Data[0].B64JSON)
		assert.Equal(t, "jpeg", response.OutputFormat)
		assert.Equal(t, "png", upstream.last().body["parameters"].(map[string]any)["image_format"], "NovelAI makes a PNG the relay transcodes")
		log := lastLog()
		assert.Equal(t, 60_000, log.Quota, "two images at $0.06")
		var other map[string]any
		require.NoError(t, common.Unmarshal([]byte(log.Other), &other))
		assert.Equal(t, float64(2), other["image_count"])
		assert.Equal(t, "tiered_expr", other["billing_mode"])
		assert.Equal(t, before-60_000, walletQuota())
	})

	t.Run("transparent webp on V5", func(t *testing.T) {
		webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
		require.NoError(t, err)
		upstream.queue(http.StatusOK, "image/webp", webp)

		response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-5-full","prompt":"a fox","background":"transparent","output_format":"webp"}`)))

		require.Len(t, response.Data, 1)
		assert.Equal(t, "webp", response.OutputFormat)
		assert.Equal(t, "transparent", response.Background)
		parameters := upstream.last().body["parameters"].(map[string]any)
		assert.Equal(t, "webp", parameters["image_format"])
		assert.Equal(t, true, parameters["tag_hint_transparent_background"])
		assert.Contains(t, upstream.last().body["input"], "a fox, transparent background, ")
	})

	t.Run("a channel can make the prompt presets opt-in", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))

		decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-full","prompt":"a fox","negative_prompt":"blurry"}`)))

		sent := upstream.last()
		assert.Equal(t, "Bearer pst-plain", sent.authorization)
		assert.Equal(t, "a fox", sent.body["input"])
		assert.Equal(t, "blurry", sent.body["parameters"].(map[string]any)["negative_prompt"])
	})

	source := novelAIPNG(t, 300, 200, color.NRGBA{G: 200, A: 255})
	mask := novelAIPNG(t, 300, 200, color.NRGBA{})
	editForm := func(withMask bool, extra map[string]string) (string, []byte) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for key, value := range map[string]string{"model": "nai-diffusion-5-curated", "prompt": "a red scarf", "n": "1"} {
			require.NoError(t, writer.WriteField(key, value))
		}
		for key, value := range extra {
			require.NoError(t, writer.WriteField(key, value))
		}
		part, err := writer.CreateFormFile("image[]", "source.png")
		require.NoError(t, err)
		_, err = part.Write(source)
		require.NoError(t, err)
		if withMask {
			part, err = writer.CreateFormFile("mask", "mask.png")
			require.NoError(t, err)
			_, err = part.Write(mask)
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		return writer.FormDataContentType(), body.Bytes()
	}

	t.Run("multipart edit with a mask inpaints", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		before := walletQuota()
		contentType, body := editForm(true, map[string]string{"strength": "0.6", "parameters[steps]": "20", "response_format": "b64_json"})

		response := decode(send("/v1/images/edits", contentType, body))

		require.Len(t, response.Data, 1)
		assert.Equal(t, "1216x832", response.Size, "the source's aspect at about 1024x1024")
		sent := upstream.last()
		assert.Equal(t, "infill", sent.body["action"])
		assert.Equal(t, "nai-diffusion-4-5-curated-inpainting", sent.body["model"])
		assert.Equal(t, "application/json", sent.contentType, "JSON, not the client's form")
		parameters := sent.body["parameters"].(map[string]any)
		assert.Equal(t, float64(20), parameters["steps"])
		assert.Equal(t, 0.6, parameters["inpaintImg2ImgStrength"])
		assert.Equal(t, 0.6, parameters["img2img"].(map[string]any)["strength"])
		for _, key := range []string{"image", "mask"} {
			data, err := base64.StdEncoding.DecodeString(parameters[key].(string))
			require.NoError(t, err, key)
			config, err := png.DecodeConfig(bytes.NewReader(data))
			require.NoError(t, err, key)
			assert.Equal(t, [2]int{1216, 832}, [2]int{config.Width, config.Height}, key)
		}
		assert.Equal(t, 10_000, lastLog().Quota)
		// The source counts as one 1216x832 input image; the mask does not.
		assert.Equal(t, 1245, response.Usage.InputTokensDetails.ImageTokens)
		assert.Equal(t, promptText(sent.body)+1245, lastLog().PromptTokens)
		assert.Equal(t, 1245, lastLog().CompletionTokens)
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("multipart edit without a mask is img2img", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		contentType, body := editForm(false, map[string]string{"size": "512x512"})

		response := decode(send("/v1/images/edits", contentType, body))

		assert.Equal(t, "512x512", response.Size)
		assert.Equal(t, "img2img", upstream.last().body["action"])
		assert.Equal(t, "nai-diffusion-5-curated", upstream.last().body["model"])
		assert.Equal(t, 0.7, upstream.last().body["parameters"].(map[string]any)["strength"])
		// A 512x512 image is a quarter of 1024x1024: 322.5 tokens, rounded up.
		assert.Equal(t, 323, response.Usage.InputTokensDetails.ImageTokens)
		assert.Equal(t, 323, response.Usage.OutputTokens)
	})

	t.Run("JSON edit with a data URL", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		body := `{"model":"nai-diffusion-4-5-full","prompt":"a red scarf","images":[{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(source) + `"}],"input_fidelity":"high"}`

		decode(send("/v1/images/edits", "application/json", []byte(body)))

		assert.Equal(t, "img2img", upstream.last().body["action"])
	})

	encode := base64.StdEncoding.EncodeToString
	// sse is NovelAI's /ai/generate-image-stream answer.
	sse := func(events ...map[string]any) []byte {
		var body strings.Builder
		for _, event := range events {
			data, err := common.Marshal(event)
			require.NoError(t, err)
			fmt.Fprintf(&body, "event: %s\ndata: %s\n\n", event["event_type"], data)
		}
		return []byte(body.String())
	}
	type streamedEvent struct {
		name string
		data map[string]any
	}
	// streamEvents reads an SSE response; [DONE] reads as {"[DONE]": true}.
	streamEvents := func(recorder *httptest.ResponseRecorder) []streamedEvent {
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
		var events []streamedEvent
		for block := range strings.SplitSeq(recorder.Body.String(), "\n\n") {
			var event streamedEvent
			for line := range strings.SplitSeq(block, "\n") {
				if name, ok := strings.CutPrefix(line, "event: "); ok {
					event.name = name
				}
				if data, ok := strings.CutPrefix(line, "data: "); ok {
					if data == "[DONE]" {
						event.data = map[string]any{"[DONE]": true}
						continue
					}
					require.NoError(t, common.UnmarshalJsonStr(data, &event.data), data)
				}
			}
			if event.data != nil {
				events = append(events, event)
			}
		}
		return events
	}

	t.Run("stream generation relays NovelAI's events, billed per completed image", func(t *testing.T) {
		// One partial of the default 28 steps previews after step 14.
		upstream.queue(http.StatusOK, "text/event-stream", sse(
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 12, "image": encode(blue)},
			map[string]any{"event_type": "intermediate", "samp_ix": 0, "step_ix": 13, "image": encode(blue)},
			map[string]any{"event_type": "final", "samp_ix": 0, "image": encode(red)},
			map[string]any{"event_type": "final", "samp_ix": 1, "image": encode(blue)},
		))
		before := walletQuota()

		events := streamEvents(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat","n":2,"stream":true,"partial_images":1,"quality":"high"}`)))

		require.Len(t, events, 3)
		assert.Equal(t, []string{"image_generation.partial_image", "image_generation.completed", "image_generation.completed"}, []string{events[0].name, events[1].name, events[2].name})
		assert.Equal(t, float64(0), events[0].data["partial_image_index"])
		assert.Equal(t, encode(red), events[1].data["b64_json"])
		assert.Equal(t, "high", events[1].data["quality"])
		assert.Equal(t, "1024x1024", events[1].data["size"])
		sent := upstream.last()
		assert.Equal(t, "/ai/generate-image-stream", sent.path)
		assert.Equal(t, "text/event-stream", sent.accept)
		assert.Equal(t, "sse", sent.body["parameters"].(map[string]any)["stream"])
		log := lastLog()
		assert.Equal(t, 20_000, log.Quota, "two images at $0.02")
		assert.Contains(t, log.Content, "Image count 2")
		assert.Equal(t, promptText(sent.body), log.PromptTokens)
		assert.Equal(t, 2*1290, log.CompletionTokens)
		usage := events[2].data["usage"].(map[string]any)
		assert.Equal(t, []float64{float64(log.PromptTokens), 2 * 1290, float64(log.PromptTokens + 2*1290)}, []float64{usage["input_tokens"].(float64), usage["output_tokens"].(float64), usage["total_tokens"].(float64)}, "the usage on the last image")
		assert.Zero(t, events[1].data["usage"].(map[string]any)["input_tokens"])
		assert.Zero(t, events[1].data["usage"].(map[string]any)["output_tokens"])
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("a stream error after 200 bills the images delivered, before any image nothing", func(t *testing.T) {
		failure := map[string]any{"event_type": "error", "code": 500, "message": "Error generating image, an internal error occurred"}
		upstream.queue(http.StatusOK, "text/event-stream", sse(map[string]any{"event_type": "final", "samp_ix": 0, "image": encode(red)}, failure))
		before := walletQuota()

		events := streamEvents(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat","n":2,"stream":true}`)))

		require.Len(t, events, 2, "OpenAI's image streams end on the error event, without [DONE]")
		assert.Equal(t, "image_generation.completed", events[0].name)
		assert.Equal(t, "error", events[1].name)
		assert.Equal(t, "error", events[1].data["type"])
		assert.Contains(t, events[1].data["error"].(map[string]any)["message"], "Error generating image, an internal error occurred")
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Contains(t, lastLog().Content, "Image count 1")
		assert.Equal(t, 1290, lastLog().CompletionTokens, "the image delivered")
		assert.Equal(t, before-10_000, walletQuota())

		upstream.queue(http.StatusOK, "text/event-stream", sse(failure))
		before, logged := walletQuota(), lastLog().Id

		recorder := send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat","stream":true}`))

		require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), "Error generating image, an internal error occurred")
		assert.Equal(t, logged, lastLog().Id, "nothing is billed")
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("a V3 stream edit answers whole, as image_edit events", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for key, value := range map[string]string{"model": "nai-diffusion-furry-3", "prompt": "a fox", "stream": "true", "partial_images": "2"} {
			require.NoError(t, writer.WriteField(key, value))
		}
		part, err := writer.CreateFormFile("image", "source.png")
		require.NoError(t, err)
		_, err = part.Write(novelAIPNG(t, 64, 64, color.NRGBA{G: 200, A: 255}))
		require.NoError(t, err)
		require.NoError(t, writer.Close())

		events := streamEvents(send("/v1/images/edits", writer.FormDataContentType(), body.Bytes()))

		require.Len(t, events, 1, "V3 has no previews")
		assert.Equal(t, "image_edit.completed", events[0].name)
		assert.Equal(t, "image_edit.completed", events[0].data["type"])
		assert.Equal(t, encode(red), events[0].data["b64_json"])
		sent := upstream.last()
		assert.Equal(t, "/ai/generate-image", sent.path, "V3 cannot stream")
		assert.Equal(t, "img2img", sent.body["action"])
		assert.NotContains(t, sent.body["parameters"], "stream")
		assert.False(t, sent.acceptSent)
		// The 64x64 source makes a 1024x1024 canvas.
		log := lastLog()
		assert.Equal(t, promptText(sent.body)+1290, log.PromptTokens)
		assert.Equal(t, 1290, log.CompletionTokens)
		usage := events[0].data["usage"].(map[string]any)
		assert.Equal(t, []float64{float64(log.PromptTokens), 1290, 1290}, []float64{usage["input_tokens"].(float64), usage["output_tokens"].(float64), usage["input_tokens_details"].(map[string]any)["image_tokens"].(float64)})
		assert.Equal(t, 10_000, log.Quota)
		assert.Contains(t, log.Content, "Image count 1")
	})

	// chatContent reads the Markdown PNGs of an assistant message.
	chatContent := func(content string) [][]byte {
		var images [][]byte
		for part := range strings.SplitSeq(strings.TrimPrefix(content, "\n\n"), "\n\n") {
			encoded, ok := strings.CutPrefix(part, "![image](data:image/png;base64,")
			require.True(t, ok, part[:min(len(part), 40)])
			data, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, ")"))
			require.NoError(t, err)
			images = append(images, data)
		}
		return images
	}

	t.Run("chat generates from the last user message and its image, Markdown PNGs billed per image", func(t *testing.T) {
		upstream.queue(http.StatusCreated, "application/zip", novelAIZip(t, red, blue))
		before := walletQuota()
		// The history carries an earlier image as Markdown base64.
		body := `{"model":"nai-diffusion-4-5-full","n":2,"temperature":0.7,"negative_prompt":"bad hands","messages":[` +
			`{"role":"system","content":"You draw."},{"role":"user","content":"a dog"},{"role":"assistant","content":"![image](data:image/png;base64,` + encode(source) + `)"},` +
			`{"role":"user","content":[{"type":"text","text":"1girl, cat ears"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + encode(source) + `"}}]}]}`

		recorder := send("/v1/chat/completions", "application/json", []byte(body))

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var response struct {
			Object  string `json:"object"`
			Model   string `json:"model"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.Equal(t, "chat.completion", response.Object)
		assert.Equal(t, "nai-diffusion-4-5-full", response.Model)
		require.Len(t, response.Choices, 1)
		assert.Equal(t, "assistant", response.Choices[0].Message.Role)
		assert.Equal(t, "stop", response.Choices[0].FinishReason)
		assert.Equal(t, [][]byte{red, blue}, chatContent(response.Choices[0].Message.Content))
		sent := upstream.last()
		assert.Equal(t, "/ai/generate-image", sent.path)
		assert.False(t, sent.acceptSent)
		assert.Equal(t, "img2img", sent.body["action"])
		assert.Equal(t, "1girl, cat ears, very aesthetic, masterpiece, no text", sent.body["input"], "the last user message, not the history")
		parameters := sent.body["parameters"].(map[string]any)
		assert.Equal(t, float64(2), parameters["n_samples"])
		assert.Contains(t, parameters["negative_prompt"], ", bad hands")
		assert.NotEmpty(t, parameters["image"])
		log := lastLog()
		assert.Equal(t, "nai-diffusion-4-5-full", log.ModelName)
		assert.Equal(t, 20_000, log.Quota, "two images at $0.02: the n multiplier counts once")
		assert.Contains(t, log.Content, "Image count 2")
		// The 300x200 source makes a 1216x832 canvas and counts as one of
		// its images; the history counts nothing.
		assert.Equal(t, promptText(sent.body)+1245, log.PromptTokens, "the final prompts' estimate and the source, not the history")
		assert.Equal(t, 2*1245, log.CompletionTokens, "the images by their area, not as text")
		assert.Equal(t, [3]int{log.PromptTokens, 2 * 1245, log.PromptTokens + 2*1245}, [3]int{response.Usage.PromptTokens, response.Usage.CompletionTokens, response.Usage.TotalTokens})
		assert.Equal(t, before-20_000, walletQuota())
	})

	t.Run("chat stream settles by expression, one chunk per image", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red, blue))
		before := walletQuota()

		events := streamEvents(send("/v1/chat/completions", "application/json", []byte(`{"model":"nai-diffusion-5-full","stream":true,"stream_options":{"include_usage":true},"n":2,"messages":[{"role":"user","content":"a fox"}]}`)))

		require.Len(t, events, 6)
		delta := func(i int) map[string]any {
			return events[i].data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
		}
		assert.Equal(t, "assistant", delta(0)["role"])
		assert.Equal(t, [][]byte{red}, chatContent(delta(1)["content"].(string)))
		assert.Equal(t, [][]byte{blue}, chatContent(delta(2)["content"].(string)))
		assert.Equal(t, "stop", events[3].data["choices"].([]any)[0].(map[string]any)["finish_reason"])
		log := lastLog()
		assert.Equal(t, promptText(upstream.last().body), log.PromptTokens)
		assert.Equal(t, float64(log.PromptTokens), events[4].data["usage"].(map[string]any)["prompt_tokens"])
		assert.Equal(t, 2*1290.0, events[4].data["usage"].(map[string]any)["completion_tokens"])
		assert.Equal(t, map[string]any{"[DONE]": true}, events[5].data)
		assert.Equal(t, "/ai/generate-image", upstream.last().path, "chat asks NovelAI for the whole answer")
		assert.Equal(t, 60_000, log.Quota, "two images at $0.06")
		var other map[string]any
		require.NoError(t, common.Unmarshal([]byte(log.Other), &other))
		assert.Equal(t, float64(2), other["image_count"])
		assert.Equal(t, "tiered_expr", other["billing_mode"])
		assert.Contains(t, log.Content, "Image count 2")
		assert.Equal(t, 2*1290, log.CompletionTokens)
		assert.Equal(t, before-60_000, walletQuota())
	})

	t.Run("a one-image chat stream without usage costs one call", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		before := walletQuota()

		events := streamEvents(send("/v1/chat/completions", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","stream":true,"stream_options":{"include_usage":false},"messages":[{"role":"user","content":"a fox"}]}`)))

		require.Len(t, events, 4, "role, image, stop, [DONE]")
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Contains(t, lastLog().Content, "Image count 1")
		assert.Equal(t, before-10_000, walletQuota())
	})

	// A chat's images are reserved before NovelAI is asked for them, so a
	// wallet that covers one image cannot be charged for two afterwards.
	t.Run("a chat reserves its images before the send", func(t *testing.T) {
		poor := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-poor", AffCode: "novelai-poor", Status: common.UserStatusEnabled, Group: "default", Quota: 15_000}
		require.NoError(t, model.DB.Create(&poor).Error)
		require.NoError(t, model.DB.Create(&model.Token{UserId: poor.Id, Key: "novelaipoorkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
		chat := func(n int) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":"nai-diffusion-4-5-full","n":%d,"messages":[{"role":"user","content":"a fox"}]}`, n)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer novelaipoorkey")
			engine.ServeHTTP(recorder, request)
			return recorder
		}
		poorQuota := func() int {
			quota, err := model.GetUserQuota(poor.Id, true)
			require.NoError(t, err)
			return quota
		}
		calls := upstream.calls()

		recorder := chat(2)

		assert.NotEqual(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, calls, upstream.calls(), "NovelAI is not asked for images the wallet cannot pay")
		assert.Eventually(t, func() bool { return poorQuota() == 15_000 }, 5*time.Second, 10*time.Millisecond)

		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, red))
		require.Equal(t, http.StatusOK, chat(1).Code)
		assert.Eventually(t, func() bool { return poorQuota() == 5_000 }, 5*time.Second, 10*time.Millisecond)
	})

	// A chat whose NovelAI attempt reserved its images and failed before
	// NovelAI took it is retried on another channel as a plain chat call.
	t.Run("a chat retried on another channel is billed as one call there", func(t *testing.T) {
		retryTimes := common.RetryTimes
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = retryTimes })
		forwarder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"nai-diffusion-4-curated-preview","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`))
		}))
		t.Cleanup(forwarder.Close)
		for priority, channelType := range map[int64]int{10: constant.ChannelTypeNovelAI, 0: constant.ChannelTypeOpenAI} {
			baseURL := server.URL
			if channelType == constant.ChannelTypeOpenAI {
				baseURL = forwarder.URL
			}
			retried := model.Channel{Name: "novelai-retry", Key: "pst-retry", Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: "nai-diffusion-4-curated-preview", BaseURL: &baseURL, Priority: &priority, AutoBan: common.GetPointer(0), OtherSettings: `{"novelai_hd_disabled":true}`}
			require.NoError(t, model.DB.Create(&retried).Error)
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: retried.Id, Model: "nai-diffusion-4-curated-preview", Group: "default", Enabled: true, Priority: &priority}).Error)
		}
		upstream.queue(http.StatusTooManyRequests, "application/json", []byte(`{"statusCode":429,"message":"Concurrent generation is locked"}`))
		calls, before := upstream.calls(), walletQuota()

		recorder := send("/v1/chat/completions", "application/json", []byte(`{"model":"nai-diffusion-4-curated-preview","n":2,"messages":[{"role":"user","content":"a fox"}]}`))

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), `"content":"done"`)
		assert.Equal(t, calls+1, upstream.calls(), "NovelAI was tried first")
		log := lastLog()
		assert.Equal(t, 10_000, log.Quota, "one call at $0.02, not the two images NovelAI was asked for")
		assert.NotContains(t, log.Content, "Image count")
		assert.Eventually(t, func() bool { return walletQuota() == before-10_000 }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("requests NovelAI cannot serve are rejected before sending and charge nothing", func(t *testing.T) {
		calls, before := upstream.calls(), walletQuota()
		for _, tc := range []struct {
			path, body string
			message    string
		}{
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","n":5,"size":"1024x1024"}`, "n must be at most 4 for 1024x1024 images"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","background":"transparent"}`, "needs a NovelAI V5 model"},
			{"/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"a cat","background":"transparent","output_format":"jpeg"}`, "needs a NovelAI V5 model"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","output_format":"gif"}`, "output_format gif"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","svg":{"model":"x"}}`, "svg is not supported"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","cfg":5}`, "cfg is not supported"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","parameters":{"n_samples":2}}`, "parameters.n_samples must equal n (1)"},
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","stream":true,"partial_images":4}`, "partial_images must be between 0 and 3"},
			{"/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a cat"}`, "no image to edit"},
			{"/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","images":[{"file_id":"file-1"}]}`, "file_id is not supported"},
			{"/v1/images/edits", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","images":[{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(source) + `"},{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(source) + `"}]}`, "the request carries 2"},
			{"/v1/images/generations", `{"model":"nai-diffusion-3","prompt":"a cat"}`, i18n.Translate("", i18n.MsgNovelAIPassThroughUnsupported)},
			{"/v1/chat/completions", `{"model":"nai-diffusion-3","messages":[{"role":"user","content":"a cat"}]}`, i18n.Translate("", i18n.MsgNovelAIPassThroughUnsupported)},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"system","content":"a cat"}]}`, i18n.Translate("", i18n.MsgNovelAIChatPromptMissing)},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"n":5}`, "n must be at most 4 for 1024x1024 images"},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"a cat"}],"extra_body":{"SMEA":true}}`, "SMEA is not supported"},
		} {
			recorder := send(tc.path, "application/json", []byte(tc.body))
			require.Equal(t, http.StatusBadRequest, recorder.Code, tc.body+" -> "+recorder.Body.String())
			var payload map[string]map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			assert.Contains(t, payload["error"]["message"], tc.message, tc.body)
		}
		assert.Equal(t, calls, upstream.calls(), "nothing reaches NovelAI")
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	// A channel's parameter override applies after the images were reserved:
	// one that changes parameters.n_samples, the count NovelAI generates, is
	// refused before the send, on images and chat; any other override
	// applies.
	t.Run("a parameter override cannot change the image count", func(t *testing.T) {
		override := `{"operations":[{"path":"parameters.n_samples","mode":"set","value":3}]}`
		overridden := model.Channel{Name: "novelai-override", Key: "pst-override", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
			Models: "nai-diffusion-4-5-curated", BaseURL: common.GetPointer(server.URL), ParamOverride: &override, AutoBan: common.GetPointer(0), OtherSettings: `{"novelai_hd_disabled":true}`}
		require.NoError(t, model.DB.Create(&overridden).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: overridden.Id, Model: "nai-diffusion-4-5-curated", Group: "default", Enabled: true}).Error)
		calls, before := upstream.calls(), walletQuota()

		for _, tc := range []struct{ path, body string }{
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-curated","prompt":"a cat","n":1}`},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-curated","n":1,"messages":[{"role":"user","content":"a cat"}]}`},
		} {
			recorder := send(tc.path, "application/json", []byte(tc.body))

			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "sets parameters.n_samples to 3; it must stay 1")
		}
		assert.Equal(t, calls, upstream.calls(), "NovelAI is not asked for images nobody reserved")
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)

		// The tokens are those of the body NovelAI received: a 1536x1024
		// canvas (1935 tokens an image) and the overridden negative caption.
		const negative = "lowres, bad anatomy, bad hands, text, error, missing fingers, extra digit, fewer digits, cropped, worst quality, low quality, normal quality, jpeg artifacts, signature, watermark, username, blurry, artist name"
		require.NoError(t, model.DB.Model(&overridden).Update("param_override", `{"operations":[{"path":"parameters.steps","mode":"set","value":28},`+
			`{"path":"parameters.width","mode":"set","value":1536},{"path":"parameters.height","mode":"set","value":1024},`+
			`{"path":"parameters.v4_negative_prompt.caption.base_caption","mode":"set","value":"`+negative+`"}]}`).Error)
		for _, tc := range []struct {
			path, body string
			n          int
		}{
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-curated","prompt":"a cat","n":1,"size":"1024x1024"}`, 1},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-curated","n":2,"messages":[{"role":"user","content":"a cat"}]}`, 2},
		} {
			images := [][]byte{red, blue}[:tc.n]
			upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, images...))
			before := walletQuota()

			recorder := send(tc.path, "application/json", []byte(tc.body))

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			if tc.n == 1 {
				decode(recorder)
			}
			sent := upstream.last().body
			parameters := sent["parameters"].(map[string]any)
			assert.Equal(t, float64(28), parameters["steps"])
			assert.Equal(t, float64(tc.n), parameters["n_samples"])
			assert.Equal(t, [2]any{1536.0, 1024.0}, [2]any{parameters["width"], parameters["height"]})
			log := lastLog()
			text := tokenkit.Estimate("nai-diffusion-4-5-curated", sent["input"].(string)) + tokenkit.Estimate("nai-diffusion-4-5-curated", negative)
			assert.Equal(t, text, log.PromptTokens, tc.path+": the overridden negative caption")
			assert.Equal(t, tc.n*1935, log.CompletionTokens, tc.path+": the 1536x1024 images NovelAI made")
			assert.Equal(t, tc.n*10_000, log.Quota, tc.path+": the per-image price is unchanged")
			assert.Equal(t, before-tc.n*10_000, walletQuota())
		}

		// A request plugin's outbound effect changes the body before the
		// override does and is held to the same rule: parameters.n_samples
		// is no billing field the plugin host guards, so the NovelAI check
		// refuses it.
		require.NoError(t, model.DB.Model(&overridden).Update("param_override", "").Error)
		registerRelayPlugin(t, `export const meta = {apiVersion: 1, key: "rp-novelai-samples", name: "Samples", version: "1.0.0", author: {name: "Test"}};
export function outbound(ctx, req) {
  return {action: "continue", effects: [{type: "json.patch", ops: [{op: "replace", path: "/parameters/n_samples", value: 3}]}]};
}`)
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: `[{"id":"samples","name":"Samples","plugin":"rp-novelai-samples","enabled":true,"global":true,"models":["nai-diffusion-4-5-curated"],"config":{}}]`}))
		t.Cleanup(func() {
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
		})
		calls, before = upstream.calls(), walletQuota()
		for _, tc := range []struct{ path, body string }{
			{"/v1/images/generations", `{"model":"nai-diffusion-4-5-curated","prompt":"a cat","n":1}`},
			{"/v1/chat/completions", `{"model":"nai-diffusion-4-5-curated","n":1,"messages":[{"role":"user","content":"a cat"}]}`},
		} {
			recorder := send(tc.path, "application/json", []byte(tc.body))

			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "sets parameters.n_samples to 3; it must stay 1")
		}
		assert.Equal(t, calls, upstream.calls(), "NovelAI is not asked for images a request plugin added")
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("NovelAI errors keep their status in an OpenAI error and charge nothing", func(t *testing.T) {
		for _, tc := range []struct {
			status  int
			message string
		}{
			{http.StatusBadRequest, "A validation error occurred."},
			{http.StatusUnauthorized, "Access Token is incorrect."},
			{http.StatusTooManyRequests, "Concurrent generation is locked"},
			{http.StatusInternalServerError, "Error generating image"},
		} {
			upstream.queue(tc.status, "application/json", []byte(fmt.Sprintf(`{"statusCode":%d,"message":%q}`, tc.status, tc.message)))
			before := walletQuota()

			recorder := send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat"}`))

			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			var payload map[string]map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			assert.Contains(t, payload["error"]["message"], tc.message)
			assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
		}
		// NovelAI's English 402 never reaches the client: the relay's own
		// message, in a 503 that is not retried and charges nothing.
		upstream.queue(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`))
		before := walletQuota()
		recorder := send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat"}`))
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		var payload map[string]map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		assert.Contains(t, payload["error"]["message"], i18n.Translate("", i18n.MsgNovelAINoAnlas))
		assert.NotContains(t, payload["error"]["message"], "Insufficient Anlas")
		assert.Equal(t, "service_quota_exhausted", payload["error"]["code"])
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("a 2xx without images is final and charges nothing", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/json", []byte(`{"statusCode":500,"message":"Error generating image"}`))
		calls, before := upstream.calls(), walletQuota()

		recorder := send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","prompt":"a cat"}`))

		require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), i18n.Translate("", i18n.MsgNovelAINoImage))
		assert.Equal(t, calls+1, upstream.calls())
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond)
	})

	// HD, NovelAI's 1.5x Enhance, runs when a request asks for it ("hd":
	// true, or quality hd or high): novelai-hd serves V4.5 Full and V5 Full
	// ahead of novelai-official, which would take a retry. Each HD request
	// is one more call to NovelAI; with the price table off it costs the
	// user exactly what it costs without HD, in quota and in usage tokens,
	// whatever HD manages; HD never fails or retries a request.
	hdPriority := int64(5)
	hdChannel := model.Channel{Name: "novelai-hd", Key: "pst-hd", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
		Models: "nai-diffusion-4-5-full,nai-diffusion-5-full", BaseURL: common.GetPointer(server.URL), Priority: &hdPriority}
	require.NoError(t, model.DB.Create(&hdChannel).Error)
	for _, name := range []string{"nai-diffusion-4-5-full", "nai-diffusion-5-full"} {
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: hdChannel.Id, Model: name, Group: "default", Enabled: true, Priority: &hdPriority}).Error)
	}
	base, hd := novelAIPNG(t, 1216, 832, color.NRGBA{G: 255, A: 255}), novelAIPNG(t, 1856, 1280, color.NRGBA{R: 255, B: 255, A: 255})
	enhanced := novelAIZip(t, hd)
	failed := []byte(`{"statusCode":500,"message":"Error generating image"}`)
	// requested is what NovelAI got since calls.
	requested := func(calls int) []novelAIRecordedRequest {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		return slices.Clone(upstream.requests[calls:])
	}
	const hdPrompt = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1216x832"`
	const hdAsked = hdPrompt + `,"hd":true`

	t.Run("HD images cost what standard ones do", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
		upstream.queue(http.StatusOK, "application/zip", enhanced)
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(hdAsked+`}`)))

		sent := requested(calls)
		require.Len(t, sent, 2)
		assert.Equal(t, "generate", sent[0].body["action"])
		assert.Equal(t, "img2img", sent[1].body["action"])
		parameters := sent[1].body["parameters"].(map[string]any)
		assert.Equal(t, [2]any{1856.0, 1280.0}, [2]any{parameters["width"], parameters["height"]})
		assert.Equal(t, "Bearer pst-hd", sent[1].authorization)
		assert.Equal(t, "1856x1280", response.Size)
		assert.Equal(t, "1856x1280", response.Data[0].Size)
		got, err := base64.StdEncoding.DecodeString(response.Data[0].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, hd, got)
		log := lastLog()
		assert.Contains(t, log.Content, "HD 1856x1280")
		assert.Equal(t, 10_000, log.Quota, "one image at $0.02, as without HD")
		assert.Equal(t, 1245, log.CompletionTokens, "the 1216x832 image the request is priced at")
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("an account without Anlas gets the standard image at the same price", func(t *testing.T) {
		t.Cleanup(func() { novelai.NoteAnlas("pst-hd", 1_000_000) })
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
		upstream.queue(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`))
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(hdAsked+`}`)))

		assert.Equal(t, calls+2, upstream.calls())
		assert.Equal(t, "1216x832", response.Size)
		got, err := base64.StdEncoding.DecodeString(response.Data[0].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, base, got)
		log := lastLog()
		assert.Contains(t, log.Content, "HD unavailable, delivered at the standard size")
		assert.Equal(t, 10_000, log.Quota)
		assert.Equal(t, 1245, log.CompletionTokens)
		assert.Equal(t, before-10_000, walletQuota())
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, log.Other)
		diagnostics := adminInfo["conversion_diagnostics"].([]any)
		require.Len(t, diagnostics, 1)
		assert.Equal(t, "novelai_hd_fallback", diagnostics[0].(map[string]any)["code"])

		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
		calls = upstream.calls()
		decode(send("/v1/images/generations", "application/json", []byte(hdAsked+`}`)))
		assert.Equal(t, calls+1, upstream.calls(), "the key skips HD after its 402")
		assert.Contains(t, lastLog().Content, "HD unavailable, delivered at the standard size")
	})

	t.Run("a failed enhance is not retried on another channel", func(t *testing.T) {
		retryTimes := common.RetryTimes
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = retryTimes })
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
		upstream.queue(http.StatusInternalServerError, "application/json", failed)
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(hdAsked+`}`)))

		sent := requested(calls)
		require.Len(t, sent, 2, "the base and its one enhance")
		for _, request := range sent {
			assert.Equal(t, "Bearer pst-hd", request.authorization, "novelai-official is never asked")
		}
		got, err := base64.StdEncoding.DecodeString(response.Data[0].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, base, got)
		assert.Equal(t, 10_000, lastLog().Quota)
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("an image_count expression settles the same whatever HD does", func(t *testing.T) {
		two := novelAIZip(t, base, base)
		for _, tc := range []struct {
			name     string
			answers  [][]byte
			statuses []int
			images   int
		}{
			{"both enhanced", [][]byte{two, enhanced, enhanced}, []int{200, 200, 200}, 2},
			{"none enhanced", [][]byte{two, failed}, []int{200, 500}, 2},
			{"one enhanced", [][]byte{two, enhanced, failed}, []int{200, 200, 500}, 2},
			{"fewer images than reserved", [][]byte{novelAIZip(t, base), failed}, []int{200, 500}, 1},
		} {
			for i, answer := range tc.answers {
				contentType := "application/zip"
				if tc.statuses[i] != http.StatusOK {
					contentType = "application/json"
				}
				upstream.queue(tc.statuses[i], contentType, answer)
			}
			calls, before := upstream.calls(), walletQuota()

			response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1216x832","n":2,"quality":"high"}`)))

			assert.Equal(t, calls+len(tc.answers), upstream.calls(), tc.name)
			assert.Len(t, response.Data, tc.images, tc.name)
			log := lastLog()
			assert.Equal(t, tc.images*30_000, log.Quota, tc.name+": $0.06 an image delivered")
			assert.Equal(t, tc.images*1245, log.CompletionTokens, tc.name)
			assert.Equal(t, before-tc.images*30_000, walletQuota(), tc.name)
		}
	})

	t.Run("a request that does not ask for HD gets none", func(t *testing.T) {
		for _, extra := range []string{``, `,"hd":false`, `,"quality":"low"`, `,"quality":"standard"`, `,"quality":"hd","hd":false`} {
			upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
			calls := upstream.calls()

			decode(send("/v1/images/generations", "application/json", []byte(hdPrompt+extra+`}`)))

			assert.Equal(t, calls+1, upstream.calls(), extra)
			assert.NotContains(t, lastLog().Content, "HD", extra)
		}
	})

	t.Run("a chat stream gets HD images at the base usage", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, base))
		upstream.queue(http.StatusOK, "application/zip", enhanced)
		before := walletQuota()

		events := streamEvents(send("/v1/chat/completions", "application/json", []byte(`{"model":"nai-diffusion-4-5-full","size":"1216x832","hd":true,"stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"1girl"}]}`)))

		require.Len(t, events, 5, "role, image, stop, usage, [DONE]")
		content := events[1].data["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string)
		assert.Equal(t, [][]byte{hd}, chatContent(content))
		assert.Equal(t, 1245.0, events[3].data["usage"].(map[string]any)["completion_tokens"])
		log := lastLog()
		assert.Contains(t, log.Content, "HD 1856x1280")
		assert.Equal(t, 10_000, log.Quota)
		assert.Equal(t, before-10_000, walletQuota())
	})

	// The upscale, NovelAI's 2x upscaler, is a channel's opt-in: novelai-upscale
	// serves V4.5 Curated ahead of novelai-override; its requests say
	// "hd": false. Each upscale is one
	// more call to NovelAI after the base (and HD), and the user pays exactly
	// what a request without it costs, in quota and in usage tokens; the
	// consume log notes what became of each image.
	upscaleChannel := model.Channel{Name: "novelai-upscale", Key: "pst-up", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
		Models: "nai-diffusion-4-5-curated", BaseURL: common.GetPointer(server.URL), Priority: &hdPriority, OtherSettings: `{"novelai_upscale_enabled":true}`}
	require.NoError(t, model.DB.Create(&upscaleChannel).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: upscaleChannel.Id, Model: "nai-diffusion-4-5-curated", Group: "default", Enabled: true, Priority: &hdPriority}).Error)
	square, doubled := novelAIPNG(t, 1024, 1024, color.NRGBA{G: 255, A: 255}), novelAIPNG(t, 2048, 2048, color.NRGBA{R: 255, G: 200, A: 255})
	const upscalePrompt = `{"model":"nai-diffusion-4-5-curated","prompt":"1girl","size":"1024x1024"`
	paths := func(sent []novelAIRecordedRequest) []string {
		var paths []string
		for _, request := range sent {
			paths = append(paths, request.path)
		}
		return paths
	}

	t.Run("an upscaled image costs what a standard one does", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		upstream.queue(http.StatusOK, "application/x-zip-compressed", novelAIZip(t, doubled))
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(upscalePrompt+`,"hd":false}`)))

		sent := requested(calls)
		assert.Equal(t, []string{"/ai/generate-image", "/ai/upscale"}, paths(sent))
		assert.Equal(t, map[string]any{"image": base64.StdEncoding.EncodeToString(square), "model": "nai-diffusion-5-curated", "declared_blur_sigma": 0.0}, sent[1].body)
		assert.Equal(t, "Bearer pst-up", sent[1].authorization)
		assert.False(t, sent[1].acceptSent)
		assert.Equal(t, "2048x2048", response.Size)
		assert.Equal(t, "2048x2048", response.Data[0].Size)
		got, err := base64.StdEncoding.DecodeString(response.Data[0].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, doubled, got)
		log := lastLog()
		assert.Contains(t, log.Content, "Upscaled 2x: 1")
		assert.Contains(t, log.Content, "Image count 1")
		assert.NotContains(t, log.Content, "HD")
		assert.Equal(t, 10_000, log.Quota, "one image at $0.02, as without the upscale")
		assert.Equal(t, novelai.ImageTokens(1024, 1024), log.CompletionTokens, "the 1024x1024 image the request is priced at")
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("HD, then the upscale, at the same price", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, novelAIPNG(t, 1536, 1536, color.NRGBA{B: 255, A: 255})))
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, novelAIPNG(t, 3072, 3072, color.NRGBA{R: 255, A: 255})))
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(upscalePrompt+`,"hd":true}`)))

		sent := requested(calls)
		assert.Equal(t, []string{"/ai/generate-image", "/ai/generate-image", "/ai/upscale"}, paths(sent))
		assert.Equal(t, "img2img", sent[1].body["action"])
		assert.Equal(t, "3072x3072", response.Size)
		log := lastLog()
		assert.Contains(t, log.Content, "HD 1536x1536")
		assert.Contains(t, log.Content, "Upscaled 2x: 1")
		assert.Equal(t, 10_000, log.Quota)
		assert.Equal(t, novelai.ImageTokens(1024, 1024), log.CompletionTokens)
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("an account without Anlas gets the image before the upscale at the same price", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		upstream.queue(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Insufficient Anlas"}`))
		calls, before := upstream.calls(), walletQuota()

		response := decode(send("/v1/images/generations", "application/json", []byte(upscalePrompt+`,"hd":false}`)))

		assert.Equal(t, calls+2, upstream.calls())
		assert.Equal(t, "1024x1024", response.Size)
		got, err := base64.StdEncoding.DecodeString(response.Data[0].B64JSON)
		require.NoError(t, err)
		assert.Equal(t, square, got)
		log := lastLog()
		assert.Contains(t, log.Content, "Not upscaled, not enough Anlas: 1")
		assert.Equal(t, 10_000, log.Quota)
		assert.Equal(t, before-10_000, walletQuota())
	})

	t.Run("upscale false skips it, as a JSON field and as a form field", func(t *testing.T) {
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		calls := upstream.calls()
		decode(send("/v1/images/generations", "application/json", []byte(upscalePrompt+`,"hd":false,"upscale":false}`)))
		assert.Equal(t, calls+1, upstream.calls())
		assert.NotContains(t, lastLog().Content, "pscale")

		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for key, value := range map[string]string{"model": "nai-diffusion-4-5-curated", "prompt": "a red scarf", "upscale": "false"} {
			require.NoError(t, writer.WriteField(key, value))
		}
		part, err := writer.CreateFormFile("image", "source.png")
		require.NoError(t, err)
		_, err = part.Write(square)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		calls = upstream.calls()
		decode(send("/v1/images/edits", writer.FormDataContentType(), body.Bytes()))
		assert.Equal(t, calls+1, upstream.calls())
		assert.Equal(t, "img2img", upstream.last().body["action"])
		assert.NotContains(t, upstream.last().body["parameters"], "upscale")
		assert.NotContains(t, lastLog().Content, "pscale")
	})

	t.Run("an edit is upscaled, a masked one noted not applicable", func(t *testing.T) {
		edit := func(mask bool) (string, []byte) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			for key, value := range map[string]string{"model": "nai-diffusion-4-5-curated", "prompt": "a red scarf"} {
				require.NoError(t, writer.WriteField(key, value))
			}
			for _, name := range []string{"image", "mask"}[:map[bool]int{false: 1, true: 2}[mask]] {
				part, err := writer.CreateFormFile(name, name+".png")
				require.NoError(t, err)
				_, err = part.Write(square)
				require.NoError(t, err)
			}
			require.NoError(t, writer.Close())
			return writer.FormDataContentType(), body.Bytes()
		}
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, doubled))
		calls := upstream.calls()
		contentType, body := edit(false)
		response := decode(send("/v1/images/edits", contentType, body))
		assert.Equal(t, []string{"/ai/generate-image", "/ai/upscale"}, paths(requested(calls)))
		assert.Equal(t, "img2img", requested(calls)[0].body["action"])
		assert.Equal(t, "2048x2048", response.Size)
		assert.Contains(t, lastLog().Content, "Upscaled 2x: 1")

		upstream.queue(http.StatusOK, "application/zip", novelAIZip(t, square))
		calls = upstream.calls()
		contentType, body = edit(true)
		decode(send("/v1/images/edits", contentType, body))
		assert.Equal(t, []string{"/ai/generate-image"}, paths(requested(calls)))
		assert.Equal(t, "infill", requested(calls)[0].body["action"])
		assert.Contains(t, lastLog().Content, "Not upscaled, not applicable: 1")
	})

	// The free fallback is a channel's opt-in: novelai-free serves V4 Curated
	// Preview ahead of novelai-retry, and novelai-free-masked V5 Full Medium
	// while hiding upstream balance errors. A generation NovelAI refuses with
	// 402 for want of Anlas goes again within Opus's free limits, on every
	// route, and the user pays for the images generated; the consume log says
	// what changed without naming Anlas, and the admins' diagnostic why. A
	// fallback that makes no image fails with the relay's own message, never
	// NovelAI's 402, and charges nothing.
	freePriority := int64(20)
	for _, freeChannel := range []model.Channel{
		{Name: "novelai-free", Key: "pst-free", Models: "nai-diffusion-4-curated-preview", OtherSettings: `{"novelai_free_fallback":true}`},
		{Name: "novelai-free-masked", Key: "pst-free-masked", Models: "nai-diffusion-5-full-medium", OtherSettings: `{"novelai_free_fallback":true,"upstream_quota_error_mask_enabled":true}`},
	} {
		freeChannel.Status, freeChannel.Type, freeChannel.Group, freeChannel.Priority = common.ChannelStatusEnabled, constant.ChannelTypeNovelAI, "default", &freePriority
		freeChannel.BaseURL = common.GetPointer(server.URL)
		require.NoError(t, model.DB.Create(&freeChannel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: freeChannel.Id, Model: freeChannel.Models, Group: "default", Enabled: true, Priority: &freePriority}).Error)
	}
	refused := []byte(`{"statusCode":402,"message":"Not enough Anlas. Required: 62, Available: 0"}`)
	freeImage := novelAIZip(t, novelAIPNG(t, 1024, 1024, color.NRGBA{G: 120, B: 200, A: 255}))
	canvasOf := func(request novelAIRecordedRequest) [3]any {
		parameters := request.body["parameters"].(map[string]any)
		return [3]any{parameters["width"], parameters["height"], parameters["n_samples"]}
	}
	diagnosticCode := func(t *testing.T, log model.Log) any {
		t.Helper()
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, log.Other)
		diagnostics := adminInfo["conversion_diagnostics"].([]any)
		require.Len(t, diagnostics, 1)
		return diagnostics[0].(map[string]any)["code"]
	}

	for _, tc := range []struct{ name, model string }{
		{"a refused generation is generated within Opus's free limits", "nai-diffusion-4-curated-preview"},
		{"a channel that hides upstream balance errors names no Anlas either", "nai-diffusion-5-full-medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream.queue(http.StatusPaymentRequired, "application/json", refused)
			upstream.queue(http.StatusOK, "application/zip", freeImage)
			upstream.queue(http.StatusOK, "application/zip", freeImage)
			calls, before := upstream.calls(), walletQuota()

			response := decode(send("/v1/images/generations", "application/json", []byte(`{"model":"`+tc.model+`","prompt":"1girl","n":2,"size":"1536x1536"}`)))

			sent := requested(calls)
			require.Len(t, sent, 3)
			assert.Equal(t, [3]any{1536.0, 1536.0, 2.0}, canvasOf(sent[0]))
			for _, request := range sent[1:] {
				assert.Equal(t, [3]any{1024.0, 1024.0, 1.0}, canvasOf(request))
			}
			require.Len(t, response.Data, 2)
			assert.Equal(t, []string{"1024x1024", "1024x1024"}, []string{response.Data[0].Size, response.Data[1].Size})
			log := lastLog()
			assert.Equal(t, 20_000, log.Quota, "two images at $0.02")
			assert.Equal(t, before-20_000, walletQuota())
			assert.Equal(t, 2*1290, log.CompletionTokens, "two 1024x1024 images")
			for _, note := range []string{"Size 1536x1536 → 1024x1024", "2 images generated one at a time", "Image count 2"} {
				assert.Contains(t, log.Content, note)
			}
			assert.NotContains(t, log.Content, "Anlas", "the account's Anlas are the operator's business")
			assert.NotContains(t, log.Content, "free limits", "the log says what changed, not that it was free")
			assert.Equal(t, "novelai_free_fallback", diagnosticCode(t, log))
		})
	}

	t.Run("the native routes get the free fallback too", func(t *testing.T) {
		upstream.queue(http.StatusPaymentRequired, "application/json", refused)
		upstream.queue(http.StatusOK, "application/zip", freeImage)
		upstream.queue(http.StatusOK, "application/zip", freeImage)
		calls, before := upstream.calls(), walletQuota()

		recorder := send("/ai/generate-image", "application/json", []byte(`{"input":"1girl","model":"nai-diffusion-4-curated-preview","action":"generate","parameters":{"width":1536,"height":1536,"n_samples":2}}`))

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, calls+3, upstream.calls())
		assert.Equal(t, "application/json", recorder.Header().Get("Content-Type"), "the client accepts JSON")
		var answer struct {
			Images []struct {
				Image string `json:"image"`
			} `json:"images"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
		assert.Len(t, answer.Images, 2)
		log := lastLog()
		assert.Equal(t, 20_000, log.Quota)
		assert.Equal(t, before-20_000, walletQuota())
		assert.Equal(t, 2*1290, log.CompletionTokens, "the canvas generated")
		for _, note := range []string{"2 images generated one at a time", "Image count 2"} {
			assert.Contains(t, log.Content, note)
		}

		events := "event: final\ndata: {\"event_type\":\"final\",\"samp_ix\":0,\"image\":\"aGk=\"}\n\n"
		upstream.queue(http.StatusPaymentRequired, "application/json", refused)
		upstream.queue(http.StatusOK, "text/event-stream", []byte(events))
		calls, before = upstream.calls(), walletQuota()
		recorder = send("/ai/generate-image-stream", "application/json", []byte(`{"input":"1girl","model":"nai-diffusion-4-curated-preview","action":"generate","parameters":{"n_samples":2}}`))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, events, recorder.Body.String())
		assert.Equal(t, calls+2, upstream.calls(), "one free call for the first image")
		assert.Equal(t, 1.0, upstream.last().body["parameters"].(map[string]any)["n_samples"])
		assert.Equal(t, 10_000, lastLog().Quota, "the one image generated")
		assert.Contains(t, lastLog().Content, "1 of 2 images generated")
		assert.Equal(t, before-10_000, walletQuota())

		upstream.queue(http.StatusPaymentRequired, "application/json", refused)
		upstream.queue(http.StatusPaymentRequired, "application/json", []byte(`{"statusCode":402,"message":"Not enough Anlas. Required: 20, Available: 0"}`))
		calls, before = upstream.calls(), walletQuota()
		recorder = send("/ai/generate-image", "application/json", []byte(`{"input":"1girl","model":"nai-diffusion-4-curated-preview","action":"generate","parameters":{"width":1536,"height":1536,"n_samples":1}}`))
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		var payload map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		assert.Equal(t, float64(http.StatusServiceUnavailable), payload["statusCode"], "NovelAI's error shape")
		assert.Contains(t, payload["message"], i18n.Translate("", i18n.MsgNovelAINoAnlas), "the relay's own message")
		assert.NotContains(t, payload["message"], "Required", "never NovelAI's English 402")
		assert.Equal(t, calls+2, upstream.calls())
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "nothing charged")
	})
}

// novelAIPricedUpstream is NovelAI's host for the price table test, reached
// through a channel's proxy: it answers each key's account read
// (/user/subscription) with its subscription, a generation with its key's
// queued answers first and then with a zip of n_samples PNGs at the canvas,
// and records each generation's key and canvas.
type novelAIPricedUpstream struct {
	mu            sync.Mutex
	subscriptions map[string]string
	answers       map[string][]novelAIQueuedResponse
	reads         map[string]int
	generations   []novelAIRecordedRequest
}

func (u *novelAIPricedUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	w.Header().Set("Content-Type", "application/json")
	u.mu.Lock()
	if r.URL.Path == "/user/subscription" {
		u.reads[key]++
		subscription := u.subscriptions[key]
		u.mu.Unlock()
		if subscription == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"statusCode":404,"message":"Not found"}`))
			return
		}
		_, _ = w.Write([]byte(subscription))
		return
	}
	body, _ := io.ReadAll(r.Body)
	var decoded map[string]any
	_ = common.Unmarshal(body, &decoded)
	u.generations = append(u.generations, novelAIRecordedRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: decoded})
	var answer *novelAIQueuedResponse
	if queued := u.answers[key]; len(queued) > 0 {
		answer, u.answers[key] = &queued[0], queued[1:]
	}
	u.mu.Unlock()
	if answer != nil {
		w.Header().Set("Content-Type", answer.contentType)
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body)
		return
	}
	parameters, _ := decoded["parameters"].(map[string]any)
	width, _ := parameters["width"].(float64)
	height, _ := parameters["height"].(float64)
	samples, _ := parameters["n_samples"].(float64)
	var images [][]byte
	for range max(int(samples), 1) {
		images = append(images, novelAIPNGNoTest(int(width), int(height)))
	}
	w.Header().Set("Content-Type", "application/zip")
	_, _ = w.Write(novelAIZipNoTest(images...))
}

func (u *novelAIPricedUpstream) answer(key string, status int, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.answers[key] = append(u.answers[key], novelAIQueuedResponse{status, "application/json", []byte(body)})
}

// since is what NovelAI generated after the first n generations.
func (u *novelAIPricedUpstream) since(n int) []novelAIRecordedRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.generations[n:])
}

func (u *novelAIPricedUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.generations)
}

func (u *novelAIPricedUpstream) readsOf(key string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reads[key]
}

// novelAIPNGNoTest is novelAIPNG for the fake server's goroutine.
func novelAIPNGNoTest(width, height int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, max(width, 1), max(height, 1)))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{G: 160, B: 90, A: 255}), image.Point{}, draw.Src)
	var buffer bytes.Buffer
	_ = png.Encode(&buffer, img)
	return buffer.Bytes()
}

// novelAIZipNoTest is novelAIZip for the fake server's goroutine.
func novelAIZipNoTest(images ...[]byte) []byte {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for i, data := range images {
		entry, _ := writer.Create(fmt.Sprintf("image_%d.png", i))
		_, _ = entry.Write(data)
	}
	_ = writer.Close()
	return archive.Bytes()
}

// With the NovelAI price table on (the default), a NovelAI channel on
// NovelAI's host bills each request by the table through the real router:
// the key's account is read (tier, Anlas, the V5 allowance), an Opus image
// within the free limits costs its class price, anything else its Anlas at
// the table's price, and the consume log lists the items without naming
// Anlas while admin_info carries the whole bill. A model priced by the table
// needs no model price. A request the key cannot generate without Anlas
// fails with the relay's own message, in the client's language or the
// channel's own words, refunds its reservation and disables nothing. With
// the table off, the model's own price applies as before and no account is
// read.
func TestNovelAIPriceTableBillsThroughTheRouter(t *testing.T) {
	billing_setting.ResetNovelAIPricingForTest()
	t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate, autoDisable := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.AutomaticDisableChannelEnabled
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.AutomaticDisableChannelEnabled = logConsume, batchUpdate, autoDisable
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.AutomaticDisableChannelEnabled = true, false, true
	// No model price: the table prices nai-diffusion-* models.
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))
	pricing := billing_setting.GetNovelAIPricing()
	require.True(t, pricing.Enabled)

	const opus = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`
	const usedUp = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":1},"usage":{"percent":0,"purchasedPercent":0,"isNegative":true}}`
	const opusWithoutAnlas = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":0},"usage":{"percent":40,"purchasedPercent":0,"isNegative":false}}`
	upstream := &novelAIPricedUpstream{subscriptions: map[string]string{
		"pst-price-opus": opus, "pst-price-used-up": usedUp, "pst-price-custom": usedUp, "pst-price-free": opusWithoutAnlas, "pst-price-legacy": opus,
	}, answers: map[string][]novelAIQueuedResponse{}, reads: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
	})

	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-priced", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaipricedkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	// serve makes the next requests go to a NovelAI channel on NovelAI's
	// host (the proxy plays it) with key and its other settings, alone.
	host, proxy := "http://image.novelai.net", `{"proxy":"`+server.URL+`"}`
	serve := func(t *testing.T, key, otherSettings string) model.Channel {
		t.Helper()
		require.NoError(t, model.DB.Where("1 = 1").Delete(&model.Ability{}).Error)
		channel := model.Channel{Name: "novelai-" + key, Key: key, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: "default",
			Models: "nai-diffusion-5-full,nai-diffusion-4-5-full", BaseURL: &host, Setting: &proxy, OtherSettings: otherSettings, AutoBan: common.GetPointer(1)}
		require.NoError(t, model.DB.Create(&channel).Error)
		for _, name := range channel.GetModels() {
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true}).Error)
		}
		return channel
	}
	engine := gin.New()
	SetRelayRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	send := func(path, body string, header ...string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer novelaipricedkey")
		for i := 0; i+1 < len(header); i += 2 {
			request.Header.Set(header[i], header[i+1])
		}
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	consumeLogs := func() []model.Log {
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", user.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
		return logs
	}
	quotaOf := func(usd float64) int { return int(math.Round(usd * common.QuotaPerUnit)) }
	providerBill := func(t *testing.T, log model.Log) map[string]any {
		t.Helper()
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		assert.Equal(t, "novelai", other["provider_bill"])
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, log.Other)
		bill, ok := adminInfo["provider_bill"].(map[string]any)
		require.True(t, ok, log.Other)
		return bill
	}

	t.Run("an Opus image within the free limits costs its class", func(t *testing.T) {
		serve(t, "pst-price-opus", "")
		for _, tc := range []struct {
			name, path, body, note string
			usd                    float64
		}{
			{"V5 at 28 steps", "/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, "V5 image (24 steps or more) ×1", pricing.V5LongImage},
			{"the chat's random image on V5", "/v1/chat/completions", `{"model":"nai-diffusion-5-full","messages":[{"role":"user","content":"随机图片"}]}`, "V5 image (24 steps or more) ×1", pricing.V5LongImage},
			{"V4.5", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl"}`, "Image ×1", pricing.UnlimitedImage},
			{"three V4.5 images: one free, two by their Anlas", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","n":3,"size":"832x1216"}`, "Extra image ×2", pricing.UnlimitedImage + 2*20*pricing.Anlas},
			{"native V5 at 1024x1536", "/ai/generate-image", `{"input":"1girl","model":"nai-diffusion-5-full","action":"generate","parameters":{"width":1024,"height":1536,"n_samples":1}}`, "Full-price image ×1", 45 * pricing.Anlas},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before, logged := walletQuota(), len(consumeLogs())
				recorder := send(tc.path, tc.body)
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				logs := consumeLogs()
				require.Len(t, logs, logged+1)
				log := logs[len(logs)-1]
				assert.Equal(t, quotaOf(tc.usd), log.Quota)
				assert.Equal(t, before-log.Quota, walletQuota())
				assert.Contains(t, log.Content, tc.note)
				assert.NotContains(t, log.Content, "Anlas", "the account's Anlas are the operator's business")
				bill := providerBill(t, log)
				assert.LessOrEqual(t, bill["actual_usd"].(float64), bill["reserved_usd"].(float64)+1e-9, "the reservation covers the bill")
				detail := bill["detail"].(map[string]any)
				assert.Equal(t, "available", detail["account"].(map[string]any)["v5_allowance"])
			})
		}
		assert.Equal(t, 1, upstream.readsOf("pst-price-opus"), "one account read a minute")
	})

	t.Run("the production case: V5 without its allowance or Anlas", func(t *testing.T) {
		channel := serve(t, "pst-price-used-up", `{"novelai_free_fallback":true}`)
		upstream.answer("pst-price-used-up", http.StatusPaymentRequired, `{"statusCode":402,"message":"Not enough Anlas. Required: 30, Available: 1"}`)
		before, logged, calls := walletQuota(), len(consumeLogs()), upstream.count()

		recorder := send("/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, "Accept-Language", "zh-CN")

		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		var payload map[string]map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		message := payload["error"]["message"].(string)
		assert.True(t, strings.HasPrefix(message, "NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。"), message)
		assert.NotContains(t, message, "Required")
		assert.Equal(t, "service_quota_exhausted", payload["error"]["code"])
		assert.Len(t, upstream.since(calls), 1, "sent once, never to another channel")
		assert.Len(t, consumeLogs(), logged, "nothing billed")
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "the reservation is refunded")
		var stored model.Channel
		require.NoError(t, model.DB.First(&stored, channel.Id).Error)
		assert.Equal(t, common.ChannelStatusEnabled, stored.Status, "an account out of Anlas disables nothing")
	})

	t.Run("the channel's own message", func(t *testing.T) {
		serve(t, "pst-price-custom", `{"novelai_free_fallback":true,"novelai_no_anlas_message":"绘图额度暂时用完了，请联系客服。"}`)
		upstream.answer("pst-price-custom", http.StatusPaymentRequired, `{"statusCode":402,"message":"Not enough Anlas. Required: 30, Available: 1"}`)
		before := walletQuota()
		recorder := send("/ai/generate-image", `{"input":"1girl","model":"nai-diffusion-5-full","action":"generate","parameters":{"width":1024,"height":1024,"n_samples":1}}`)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		var payload map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		assert.True(t, strings.HasPrefix(payload["message"].(string), "绘图额度暂时用完了，请联系客服。"), payload["message"])
		assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "the reservation is refunded")
	})

	t.Run("the fallback's reduced images cost their class", func(t *testing.T) {
		serve(t, "pst-price-free", `{"novelai_free_fallback":true}`)
		before, calls := walletQuota(), upstream.count()

		recorder := send("/ai/generate-image", `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"width":1536,"height":1536,"n_samples":2,"steps":40}}`, "Accept", "application/json")

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		sent := upstream.since(calls)
		require.Len(t, sent, 2, "known out of Anlas: the free form at once, one image a call")
		for _, request := range sent {
			parameters := request.body["parameters"].(map[string]any)
			assert.Equal(t, [4]any{1024.0, 1024.0, 28.0, 1.0}, [4]any{parameters["width"], parameters["height"], parameters["steps"], parameters["n_samples"]})
		}
		log := consumeLogs()[len(consumeLogs())-1]
		assert.Equal(t, quotaOf(2*pricing.UnlimitedImage), log.Quota)
		assert.Equal(t, before-log.Quota, walletQuota())
		assert.Contains(t, log.Content, "Image ×2")
		assert.Contains(t, log.Content, "Size 1536x1536 → 1024x1024")
		assert.Equal(t, true, providerBill(t, log)["detail"].(map[string]any)["free_fallback"])
	})

	// An auto token with cross-group retry tries its groups in turn, its
	// retries counted again in each group. A channel whose keys are out of
	// Anlas hands the request on while a later attempt reaches another
	// channel, which serves it as asked; the free fallback comes on the last
	// group's last attempt only, and with it off that attempt's no-Anlas 503
	// reaches the client.
	t.Run("auto groups with cross-group retry: the free fallback waits for the last group's last attempt", func(t *testing.T) {
		retryTimes := common.RetryTimes
		previousUsable, previousAuto := setting.UserUsableGroups2JSONString(), setting.AutoGroups2JsonString()
		t.Cleanup(func() {
			common.RetryTimes = retryTimes
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsable))
			require.NoError(t, setting.UpdateAutoGroupsByJsonString(previousAuto))
		})
		common.RetryTimes = 1
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","auto":"Auto"}`))
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default"]`))
		require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaiautokey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: "auto", CrossGroupRetry: true}).Error)
		// groups puts one NovelAI channel on NovelAI's host in each group,
		// vip first, each with its key, account and other settings.
		groups := func(t *testing.T, vipKey, vipAccount, vipSettings, defaultKey, defaultAccount, defaultSettings string) {
			t.Helper()
			require.NoError(t, model.DB.Where("1 = 1").Delete(&model.Ability{}).Error)
			for _, group := range []struct{ name, key, account, settings string }{{"vip", vipKey, vipAccount, vipSettings}, {"default", defaultKey, defaultAccount, defaultSettings}} {
				upstream.mu.Lock()
				upstream.subscriptions[group.key] = group.account
				upstream.mu.Unlock()
				channel := model.Channel{Name: "novelai-" + group.key, Key: group.key, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeNovelAI, Group: group.name,
					Models: "nai-diffusion-4-5-full", BaseURL: &host, Setting: &proxy, OtherSettings: group.settings, AutoBan: common.GetPointer(1)}
				require.NoError(t, model.DB.Create(&channel).Error)
				require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "nai-diffusion-4-5-full", Group: group.name, Enabled: true}).Error)
			}
		}
		sendAuto := func(body string) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept-Language", "zh-CN")
			request.Header.Set("Authorization", "Bearer novelaiautokey")
			engine.ServeHTTP(recorder, request)
			return recorder
		}
		// About 62 Anlas: the free form is 1024x1024 at 28 steps.
		const large = `{"model":"nai-diffusion-4-5-full","prompt":"1girl","size":"1536x1536","steps":40}`
		const refusal = `{"statusCode":402,"message":"Not enough Anlas. Required: 62, Available: 0"}`
		generated := func(calls int) []string {
			var sent []string
			for _, request := range upstream.since(calls) {
				parameters := request.body["parameters"].(map[string]any)
				sent = append(sent, fmt.Sprintf("%s %vx%v", strings.TrimPrefix(request.authorization, "Bearer "), parameters["width"], parameters["height"]))
			}
			return sent
		}

		t.Run("another group's channel serves the request as asked", func(t *testing.T) {
			groups(t, "pst-xg-vip-1", opusWithoutAnlas, `{"novelai_free_fallback":true}`, "pst-xg-default-1", opus, "")
			calls := upstream.count()
			recorder := sendAuto(large)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, []string{"pst-xg-default-1 1536x1536"}, generated(calls), "the vip channel's key, known out of Anlas from its read, sends nothing")
			detail := providerBill(t, consumeLogs()[len(consumeLogs())-1])["detail"].(map[string]any)
			assert.Equal(t, false, detail["free_fallback"])
			assert.Equal(t, "1536x1536", detail["canvas"])
		})

		t.Run("the last group's last attempt falls back", func(t *testing.T) {
			groups(t, "pst-xg-vip-2", opusWithoutAnlas, "", "pst-xg-default-2", opusWithoutAnlas, `{"novelai_free_fallback":true}`)
			upstream.answer("pst-xg-vip-2", http.StatusPaymentRequired, refusal)
			calls := upstream.count()
			recorder := sendAuto(large)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, []string{"pst-xg-default-2 1024x1024"}, generated(calls))
			assert.Equal(t, true, providerBill(t, consumeLogs()[len(consumeLogs())-1])["detail"].(map[string]any)["free_fallback"])
		})

		t.Run("with the fallback off the client gets the no-Anlas message", func(t *testing.T) {
			groups(t, "pst-xg-vip-3", opusWithoutAnlas, "", "pst-xg-default-3", opusWithoutAnlas, "")
			upstream.answer("pst-xg-vip-3", http.StatusPaymentRequired, refusal)
			upstream.answer("pst-xg-default-3", http.StatusPaymentRequired, refusal)
			before, logged, calls := walletQuota(), len(consumeLogs()), upstream.count()
			recorder := sendAuto(large)
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
			var payload map[string]map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			message := payload["error"]["message"].(string)
			assert.True(t, strings.HasPrefix(message, "NovelAI 账号的 Anlas 已用完，这次请求需要 Anlas（例如精准参考、多张参考图、超大尺寸），暂时无法生成。"), message)
			assert.Equal(t, "service_quota_exhausted", payload["error"]["code"])
			assert.Equal(t, []string{"pst-xg-default-3 1536x1536"}, generated(calls), "the last attempt sends the request as asked once, NovelAI's 402 decides")
			assert.Len(t, consumeLogs(), logged, "nothing billed")
			assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "the reservation is refunded")
		})
	})

	// A token that uses the free allowance only gets the free form, billed at
	// the image prices, and never pays Anlas: by its own choice or by the site
	// default it follows. A request no key generates free fails with the
	// relay's own message, refunded, disabling nothing; another channel type
	// does not get a NovelAI model of such a token at all.
	t.Run("the free allowance only", func(t *testing.T) {
		upstream.mu.Lock()
		upstream.subscriptions["pst-price-free-only"] = opus
		upstream.subscriptions["pst-price-free-only-used-up"] = `{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":0,"purchasedTrainingSteps":500},"usage":{"percent":0,"purchasedPercent":0,"isNegative":true,"timeUntilNextPercent":5400}}`
		upstream.mu.Unlock()
		for key, choice := range map[string]string{"novelaifreeonlykey": common.TokenNovelAIAnlasFreeOnly, "novelaiallowanlaskey": common.TokenNovelAIAnlasAllow} {
			require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: key, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, NovelAIAnlas: choice}).Error)
		}
		const large = `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1536x1536","n":2}`
		canvases := func(calls int) []string {
			var canvases []string
			for _, request := range upstream.since(calls) {
				parameters := request.body["parameters"].(map[string]any)
				canvases = append(canvases, fmt.Sprintf("%vx%v steps %v n %v", parameters["width"], parameters["height"], parameters["steps"], parameters["n_samples"]))
			}
			return canvases
		}
		errorMessage := func(t *testing.T, recorder *httptest.ResponseRecorder) string {
			t.Helper()
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
			var payload map[string]map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
			assert.Equal(t, "service_quota_exhausted", payload["error"]["code"])
			return payload["error"]["message"].(string)
		}

		t.Run("two V5 images as two free images", func(t *testing.T) {
			serve(t, "pst-price-free-only", "")
			before, calls := walletQuota(), upstream.count()
			recorder := send("/v1/images/generations", large, "Authorization", "Bearer novelaifreeonlykey")
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, []string{"1024x1024 steps 28 n 1", "1024x1024 steps 28 n 1"}, canvases(calls))
			log := consumeLogs()[len(consumeLogs())-1]
			assert.Equal(t, quotaOf(2*pricing.V5LongImage), log.Quota)
			assert.Equal(t, before-log.Quota, walletQuota())
			for _, note := range []string{"Free allowance only", "Size 1536x1536 → 1024x1024", "V5 image (24 steps or more) ×2"} {
				assert.Contains(t, log.Content, note)
			}
			assert.NotContains(t, log.Content, "Anlas")
			bill := providerBill(t, log)
			assert.InDelta(t, 2*pricing.V5LongImage, bill["reserved_usd"].(float64), 1e-12, "reserved at the free form, not at its Anlas")
			assert.Equal(t, true, bill["detail"].(map[string]any)["free_only"])
		})

		t.Run("the site default, and a token's own choice over it", func(t *testing.T) {
			billing_setting.LoadNovelAIPricing(`{"free_only":true}`)
			t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
			serve(t, "pst-price-free-only", "")
			calls := upstream.count()
			require.Equal(t, http.StatusOK, send("/v1/images/generations", large).Code)
			assert.Equal(t, []string{"1024x1024 steps 28 n 1", "1024x1024 steps 28 n 1"}, canvases(calls), "a token that follows the site")
			calls = upstream.count()
			require.Equal(t, http.StatusOK, send("/v1/images/generations", large, "Authorization", "Bearer novelaiallowanlaskey").Code)
			assert.Equal(t, []string{"1536x1536 steps 28 n 2"}, canvases(calls), "a token that allows Anlas")
		})

		// The free form of a native stream streams its first image alone: a
		// balance that covers one image is enough for three asked, with the
		// table on (its image price) and off (the model's price). The balance
		// covers one image of each, never three of either.
		t.Run("a native stream is reserved and billed as one image", func(t *testing.T) {
			const modelPriceImage = 10_000 // $0.02, the model's price with the table off
			poor := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-free-only-poor", AffCode: "nfop", Status: common.UserStatusEnabled, Group: "default",
				Quota: quotaOf(pricing.V5LongImage) + modelPriceImage + 1_000}
			require.NoError(t, model.DB.Create(&poor).Error)
			require.NoError(t, model.DB.Create(&model.Token{UserId: poor.Id, Key: "novelaifreeonlypoorkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true,
				NovelAIAnlas: common.TokenNovelAIAnlasFreeOnly}).Error)
			const stream = "event: final\ndata: {\"event_type\":\"final\",\"samp_ix\":0,\"image\":\"aGk=\"}\n\n"
			serve(t, "pst-price-free-only", "")
			for _, tc := range []struct {
				name, table string
				quota       int
			}{
				{"by the table", "", quotaOf(pricing.V5LongImage)},
				{"with the table off", `{"enabled":false}`, modelPriceImage},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.table != "" {
						billing_setting.LoadNovelAIPricing(tc.table)
						t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
						require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-5-full":0.02}`))
						t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`)) })
					}
					upstream.mu.Lock()
					upstream.answers["pst-price-free-only"] = append(upstream.answers["pst-price-free-only"], novelAIQueuedResponse{http.StatusOK, "text/event-stream", []byte(stream)})
					upstream.mu.Unlock()
					var balance model.User
					require.NoError(t, model.DB.First(&balance, poor.Id).Error)
					require.Less(t, balance.Quota, 3*tc.quota, "three images are past the balance")
					calls := upstream.count()

					recorder := send("/ai/generate-image-stream", `{"input":"1girl","model":"nai-diffusion-5-full","action":"generate","parameters":{"width":1024,"height":1024,"n_samples":3,"stream":"sse"}}`,
						"Authorization", "Bearer novelaifreeonlypoorkey")

					require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
					assert.Equal(t, stream, recorder.Body.String())
					sent := upstream.since(calls)
					require.Len(t, sent, 1)
					assert.Equal(t, 1.0, sent[0].body["parameters"].(map[string]any)["n_samples"])
					var logs []model.Log
					require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", poor.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
					require.NotEmpty(t, logs)
					assert.Equal(t, tc.quota, logs[len(logs)-1].Quota)
					assert.Eventually(t, func() bool {
						var after model.User
						return model.DB.First(&after, poor.Id).Error == nil && after.Quota == balance.Quota-tc.quota
					}, 5*time.Second, 10*time.Millisecond)
				})
			}
		})

		t.Run("V5 with its allowance used up: about when it is back", func(t *testing.T) {
			channel := serve(t, "pst-price-free-only-used-up", "")
			before, logged, calls := walletQuota(), len(consumeLogs()), upstream.count()
			recorder := send("/v1/images/generations", `{"model":"nai-diffusion-5-full","prompt":"1girl","size":"1024x1024"}`, "Authorization", "Bearer novelaifreeonlykey", "Accept-Language", "zh-CN")
			message := errorMessage(t, recorder)
			assert.True(t, strings.HasPrefix(message, "V5 非 Anlas 额度已用完，约 3 小时后恢复；可以改用 V4.5，或在令牌设置里允许使用 Anlas。"), message)
			assert.Empty(t, upstream.since(calls), "nothing generated")
			assert.Len(t, consumeLogs(), logged, "nothing billed")
			assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "the reservation is refunded")
			var stored model.Channel
			require.NoError(t, model.DB.First(&stored, channel.Id).Error)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
		})

		// On every route a NovelAI model reaches, as asked or as the channel
		// maps a name of its own (priced by its model price) to it.
		t.Run("another channel type does not get a NovelAI model", func(t *testing.T) {
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"house-painter":0.02}`))
			t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`)) })
			require.NoError(t, model.DB.Where("1 = 1").Delete(&model.Ability{}).Error)
			baseURL, mapping := server.URL, `{"house-painter":"nai-diffusion-4-5-full"}`
			channel := model.Channel{Name: "openai-nai", Key: "sk-forwarder", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default",
				Models: "nai-diffusion-4-5-full,house-painter", BaseURL: &baseURL, ModelMapping: &mapping, AutoBan: common.GetPointer(1)}
			require.NoError(t, model.DB.Create(&channel).Error)
			for _, name := range channel.GetModels() {
				require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true}).Error)
			}
			for _, tc := range []struct{ name, path, body string }{
				{"images", "/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl"}`},
				{"chat", "/v1/chat/completions", `{"model":"nai-diffusion-4-5-full","messages":[{"role":"user","content":"1girl"}]}`},
				{"native", "/ai/generate-image", `{"input":"1girl","model":"nai-diffusion-4-5-full","action":"generate","parameters":{"n_samples":1}}`},
				{"a name the channel maps to a NovelAI model", "/v1/images/generations", `{"model":"house-painter","prompt":"1girl"}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before, logged, calls := walletQuota(), len(consumeLogs()), upstream.count()
					recorder := send(tc.path, tc.body, "Authorization", "Bearer novelaifreeonlykey", "Accept-Language", "zh-CN")
					require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
					// The native routes answer in NovelAI's error shape.
					var payload struct {
						Error   struct{ Message, Code string }
						Message string
					}
					require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
					message := cmp.Or(payload.Error.Message, payload.Message)
					assert.True(t, strings.HasPrefix(message, "只用非 Anlas 额度时，这个渠道不能生成 NovelAI 图片；请稍后再试，或在令牌设置里允许使用 Anlas。"), message)
					if payload.Error.Message != "" {
						assert.Equal(t, "service_quota_exhausted", payload.Error.Code)
					}
					assert.Equal(t, calls, upstream.count(), "nothing sent")
					assert.Len(t, consumeLogs(), logged)
					assert.Eventually(t, func() bool { return walletQuota() == before }, 5*time.Second, 10*time.Millisecond, "the reservation is refunded")
					var stored model.Channel
					require.NoError(t, model.DB.First(&stored, channel.Id).Error)
					assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
				})
			}
		})
	})

	t.Run("with the table off the model's price applies as before", func(t *testing.T) {
		billing_setting.LoadNovelAIPricing(`{"enabled":false}`)
		t.Cleanup(billing_setting.ResetNovelAIPricingForTest)
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.02}`))
		serve(t, "pst-price-legacy", "")
		before := walletQuota()

		recorder := send("/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"1girl","n":2,"size":"1024x1024"}`)

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		log := consumeLogs()[len(consumeLogs())-1]
		assert.Equal(t, 20_000, log.Quota, "two images at $0.02")
		assert.Equal(t, before-20_000, walletQuota())
		assert.NotContains(t, log.Other, "provider_bill")
		assert.Zero(t, upstream.readsOf("pst-price-legacy"), "no account read")
	})
}

// novelAIQueueUpstream is NovelAI's image host for the queue test, reached
// through a channel's proxy: it records the key of every generation, holds
// the requests of a closed key until the test opens it, and answers a key's
// queued statuses before its default answer, a zip of one PNG.
type novelAIQueueUpstream struct {
	mu      sync.Mutex
	seen    map[string]int
	held    map[string]int
	gates   map[string]chan struct{}
	answers map[string][]int
	zip     []byte
}

func (u *novelAIQueueUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	u.mu.Lock()
	u.seen[key]++
	status := http.StatusOK
	if queued := u.answers[key]; len(queued) > 0 {
		status, u.answers[key] = queued[0], queued[1:]
	}
	gate := u.gates[key]
	if gate != nil {
		u.held[key]++
	}
	u.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
		}
		u.mu.Lock()
		u.held[key]--
		u.mu.Unlock()
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"statusCode":%d,"message":"refused"}`, status)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	_, _ = w.Write(u.zip)
}

// close holds the next requests of keys until open.
func (u *novelAIQueueUpstream) close(keys ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, key := range keys {
		if u.gates[key] == nil {
			u.gates[key] = make(chan struct{})
		}
	}
}

// open answers the held requests of keys, and their next ones at once.
func (u *novelAIQueueUpstream) open(keys ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, key := range keys {
		if gate := u.gates[key]; gate != nil {
			close(gate)
			delete(u.gates, key)
		}
	}
}

func (u *novelAIQueueUpstream) answer(key string, statuses ...int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.answers[key] = append(u.answers[key], statuses...)
}

// requests is how many generations reached NovelAI with key.
func (u *novelAIQueueUpstream) requests(key string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.seen[key]
}

// holding is how many generations with key NovelAI holds right now.
func (u *novelAIQueueUpstream) holding(key string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.held[key]
}

// A NovelAI channel on NovelAI's host generates one request at a time per
// key and queues the others, up to the channel's queue limit per key, on the
// least loaded enabled key of a multi-key channel. A request past every
// key's limit fails at once with a 429 that disables neither the channel nor
// a key, charges nothing, and goes to the next channel when retries are on.
// The key the queue chose is the attempt's key: NovelAI gets it, and an
// automatic disable and the error log name it. A retry after NovelAI's error
// answer does not wait behind its own attempt. The queue works alike with
// the channels read from the database and from the memory cache.
func TestNovelAIChannelQueuesGenerationsPerKey(t *testing.T) {
	legacyNovelAIPrices(t)
	for _, run := range []struct {
		name        string
		memoryCache bool
	}{{"database", false}, {"memory cache", true}} {
		t.Run(run.name, func(t *testing.T) {
			testNovelAIQueue(t, strings.ReplaceAll(run.name, " ", "-"), run.memoryCache)
		})
	}
}

func testNovelAIQueue(t *testing.T, tag string, memoryCache bool) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate, cacheEnabled := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.MemoryCacheEnabled
	autoDisable, errorLog, retryTimes := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes
	disableCodes := operation_setting.AutomaticDisableStatusCodesToString()
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.MemoryCacheEnabled = logConsume, batchUpdate, cacheEnabled
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = autoDisable, errorLog, retryTimes
		require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString(disableCodes))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, true
	require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("401,429"))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.02,"nai-queue-retry":0.02,"nai-queue-c":0.02,"nai-queue-self":0.02,"nai-diffusion-3":0.02}`))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))

	upstream := &novelAIQueueUpstream{seen: map[string]int{}, held: map[string]int{}, gates: map[string]chan struct{}{}, answers: map[string][]int{},
		zip: novelAIZip(t, novelAIPNG(t, 64, 64, color.RGBA{R: 200, A: 255}))}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	// Refunds, quota updates and automatic disables finish on gopool
	// workers, and a failed test may leave a generation held: both end
	// before the fixture goes.
	var keys []string
	t.Cleanup(func() {
		upstream.open(keys...)
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
	})
	q0, q1, b, r0, r1, d := "pst-q0-"+tag, "pst-q1-"+tag, "pst-b-"+tag, "pst-r0-"+tag, "pst-r1-"+tag, "pst-d-"+tag
	keys = []string{q0, q1, b, r0, r1, d}

	user := model.User{Id: 6400000 + int(relayRouterTestUsers.Add(1)), Username: "novelai-queue", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "novelaiqueuekey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	// Every channel is on NovelAI's host, which the proxy plays.
	host, proxy := "http://image.novelai.net", `{"proxy":"`+server.URL+`"}`
	create := func(channel model.Channel, priority int64) model.Channel {
		channel.Type, channel.Status, channel.Group = constant.ChannelTypeNovelAI, common.ChannelStatusEnabled, "default"
		channel.BaseURL, channel.Setting, channel.Priority, channel.AutoBan = &host, &proxy, &priority, common.GetPointer(1)
		require.NoError(t, model.DB.Create(&channel).Error)
		for _, name := range channel.GetModels() {
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true, Priority: &priority}).Error)
		}
		return channel
	}
	multiKey := model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}
	channelA := create(model.Channel{Name: "novelai-queue-a", Key: q0 + "\n" + q1, Models: "nai-diffusion-4-5-full,nai-queue-retry", OtherSettings: `{"novelai_queue_limit":1}`, ChannelInfo: multiKey}, 10)
	create(model.Channel{Name: "novelai-queue-b", Key: b, Models: "nai-queue-retry"}, 0)
	withDisabledKey := multiKey
	withDisabledKey.MultiKeyStatusList = map[int]int{1: common.ChannelStatusManuallyDisabled}
	create(model.Channel{Name: "novelai-queue-c", Key: r0 + "\n" + r1, Models: "nai-queue-c", OtherSettings: `{"novelai_queue_limit":1}`, ChannelInfo: withDisabledKey}, 0)
	create(model.Channel{Name: "novelai-queue-d", Key: d, Models: "nai-queue-self,nai-diffusion-3"}, 0)
	if memoryCache {
		common.MemoryCacheEnabled = true
		model.InitChannelCache()
	}

	// pointPollingAt makes channelID's next polling pick its key index.
	pointPollingAt := func(channelID, index int) {
		lock := model.GetChannelPollingLock(channelID)
		lock.Lock()
		defer lock.Unlock()
		if memoryCache {
			channel, err := model.CacheGetChannel(channelID)
			require.NoError(t, err)
			channel.ChannelInfo.MultiKeyPollingIndex = index
			return
		}
		channel, err := model.GetChannelById(channelID, true)
		require.NoError(t, err)
		channel.ChannelInfo.MultiKeyPollingIndex = index
		require.NoError(t, channel.SaveChannelInfo())
	}
	// keyStatus is channelID's status and its keys' status list.
	keyStatus := func(channelID int) (int, map[int]int) {
		if !memoryCache {
			channel, err := model.GetChannelById(channelID, true)
			require.NoError(t, err)
			return channel.Status, channel.ChannelInfo.MultiKeyStatusList
		}
		channel, err := model.CacheGetChannel(channelID)
		require.NoError(t, err)
		lock := model.GetChannelPollingLock(channelID)
		lock.Lock()
		defer lock.Unlock()
		return channel.Status, maps.Clone(channel.ChannelInfo.MultiKeyStatusList)
	}

	engine := gin.New()
	SetRelayRouter(engine)
	// /v1/images/generations is a host protocol route.
	SetTaskPluginProtocolRouter(engine)
	send := func(path, body string, responses chan<- *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer novelaiqueuekey")
		engine.ServeHTTP(recorder, request)
		responses <- recorder
	}
	native := func(modelName string) string {
		return `{"input":"a cat","model":"` + modelName + `","action":"generate","parameters":{"n_samples":1}}`
	}
	// awaitResponse is the next response, failing the test after 5 s.
	awaitResponse := func(responses <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case recorder := <-responses:
			return recorder
		case <-time.After(5 * time.Second):
			require.FailNow(t, "no response")
			return nil
		}
	}
	walletQuota := func() int {
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	setRetryTimes := func(t *testing.T, times int) {
		common.RetryTimes = times
		t.Cleanup(func() { common.RetryTimes = retryTimes })
	}

	t.Run("a full queue answers 429 and disables nothing", func(t *testing.T) {
		setRetryTimes(t, 0)
		upstream.close(q0, q1)
		before := walletQuota()
		responses := make(chan *httptest.ResponseRecorder, 5)
		for range 5 {
			go send("/ai/generate-image", native("nai-diffusion-4-5-full"), responses)
		}

		rejected := awaitResponse(responses)
		require.Equal(t, http.StatusTooManyRequests, rejected.Code, rejected.Body.String())
		var payload map[string]any
		require.NoError(t, common.Unmarshal(rejected.Body.Bytes(), &payload))
		assert.Equal(t, float64(http.StatusTooManyRequests), payload["statusCode"])
		assert.Contains(t, payload["message"], i18n.Translate("", i18n.MsgNovelAIQueueFull))
		require.Eventually(t, func() bool { return upstream.holding(q0) == 1 && upstream.holding(q1) == 1 }, 5*time.Second, 5*time.Millisecond, "each key generates one request")
		images := make(chan *httptest.ResponseRecorder, 1)
		send("/v1/images/generations", `{"model":"nai-diffusion-4-5-full","prompt":"a cat","n":1,"size":"1024x1024"}`, images)
		openAI := <-images
		require.Equal(t, http.StatusTooManyRequests, openAI.Code, openAI.Body.String())
		var openAIPayload map[string]map[string]any
		require.NoError(t, common.Unmarshal(openAI.Body.Bytes(), &openAIPayload))
		assert.Equal(t, "novelai_key_busy", openAIPayload["error"]["code"])

		upstream.open(q0, q1)
		for range 4 {
			recorder := awaitResponse(responses)
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		}
		assert.Equal(t, 2, upstream.requests(q0))
		assert.Equal(t, 2, upstream.requests(q1))
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		status, keys := keyStatus(channelA.Id)
		assert.Equal(t, common.ChannelStatusEnabled, status, "the queue's 429 is not the channel's")
		assert.Empty(t, keys)
		assert.Eventually(t, func() bool { return walletQuota() == before-4*10_000 }, 5*time.Second, 10*time.Millisecond, "four images at $0.02, the rejected requests refunded")
	})

	t.Run("a request past the limit goes to the next channel", func(t *testing.T) {
		setRetryTimes(t, 1)
		upstream.close(q0, q1)
		responses := make(chan *httptest.ResponseRecorder, 5)
		for range 5 {
			go send("/ai/generate-image", native("nai-queue-retry"), responses)
		}

		retried := awaitResponse(responses)
		require.Equal(t, http.StatusOK, retried.Code, retried.Body.String())
		assert.Equal(t, 1, upstream.requests(b), "the one request that found the channel full")
		upstream.open(q0, q1)
		for range 4 {
			recorder := awaitResponse(responses)
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		}
		assert.Equal(t, 1, upstream.requests(b))
		assert.Equal(t, 4, upstream.requests(q0))
		assert.Equal(t, 4, upstream.requests(q1))
	})

	t.Run("the key the queue chose is the attempt's key", func(t *testing.T) {
		setRetryTimes(t, 0)
		upstream.close(q0)
		pointPollingAt(channelA.Id, 0)
		held := make(chan *httptest.ResponseRecorder, 1)
		go send("/ai/generate-image", native("nai-diffusion-4-5-full"), held)
		require.Eventually(t, func() bool { return upstream.holding(q0) == 1 }, 5*time.Second, 5*time.Millisecond)

		// The distributor picks the busy q0 again; the queue sends to q1.
		pointPollingAt(channelA.Id, 0)
		upstream.answer(q1, http.StatusUnauthorized)
		sentToQ1 := upstream.requests(q1)
		refused := make(chan *httptest.ResponseRecorder, 1)
		go send("/ai/generate-image", native("nai-diffusion-4-5-full"), refused)
		recorder := awaitResponse(refused)
		assert.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
		assert.Equal(t, sentToQ1+1, upstream.requests(q1))
		assert.Eventually(t, func() bool {
			status, keys := keyStatus(channelA.Id)
			_, q0Disabled := keys[0]
			return status == common.ChannelStatusEnabled && keys[1] == common.ChannelStatusAutoDisabled && !q0Disabled
		}, 5*time.Second, 10*time.Millisecond, "q1 is disabled, q0 and the channel stay enabled")
		var errorLog model.Log
		require.NoError(t, model.LOG_DB.Where("user_id = ? AND type = ?", user.Id, model.LogTypeError).Order("id desc").First(&errorLog).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(errorLog.Other, &other))
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, errorLog.Other)
		assert.Equal(t, float64(1), adminInfo["multi_key_index"])

		upstream.open(q0)
		recorder = awaitResponse(held)
		assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})

	t.Run("a disabled key gets no requests", func(t *testing.T) {
		setRetryTimes(t, 0)
		upstream.close(r0)
		held := make(chan *httptest.ResponseRecorder, 1)
		go send("/ai/generate-image", native("nai-queue-c"), held)
		require.Eventually(t, func() bool { return upstream.holding(r0) == 1 }, 5*time.Second, 5*time.Millisecond)

		// One of two more requests waits for r0, the other finds its line
		// full: r1 is not a candidate.
		responses := make(chan *httptest.ResponseRecorder, 2)
		go send("/ai/generate-image", native("nai-queue-c"), responses)
		go send("/ai/generate-image", native("nai-queue-c"), responses)
		rejected := awaitResponse(responses)
		assert.Equal(t, http.StatusTooManyRequests, rejected.Code, rejected.Body.String())
		assert.Equal(t, 1, upstream.requests(r0), "the waiting request has not reached NovelAI")

		upstream.open(r0)
		for _, recorder := range []*httptest.ResponseRecorder{awaitResponse(held), awaitResponse(responses)} {
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		}
		assert.Equal(t, 2, upstream.requests(r0))
		assert.Zero(t, upstream.requests(r1))
	})

	// The generation wait is not shortened: an attempt that kept its key
	// would keep the retry waiting past the test's 5 s.
	t.Run("a retry does not wait behind its own attempt", func(t *testing.T) {
		setRetryTimes(t, 1)
		for i, request := range []struct{ path, body string }{
			{"/ai/generate-image", native("nai-queue-self")},
			{"/v1/images/generations", `{"model":"nai-diffusion-3","prompt":"a cat","n":1,"size":"1024x1024"}`},
		} {
			upstream.answer(d, http.StatusInternalServerError)
			responses := make(chan *httptest.ResponseRecorder, 1)
			go send(request.path, request.body, responses)
			recorder := awaitResponse(responses)
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, 2*(i+1), upstream.requests(d), "the failed attempt and its retry")
		}
	})
}

// NovelAI clients read the subscription before generating. new-api answers
// for the calling token without an upstream: Opus (tier 3) with unlimited
// image generation, and the quota the token can still spend as Anlas at
// 1 Anlas = 0.01 USD, capped by the wallet. A request without a valid token
// gets NovelAI's error shape there, while other token routes keep their own.
func TestNovelAIAccountRoutesDescribeTheCallingToken(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, i18n.Init())
	// $3 in the wallet.
	user := model.User{Username: "novelai-account", Status: common.UserStatusEnabled, Group: "default", Quota: 1_500_000}
	require.NoError(t, model.DB.Create(&user).Error)
	expiry := time.Now().Add(time.Hour).Unix()
	tokens := []struct {
		token     model.Token
		anlas     float64
		expiresAt float64
	}{
		{model.Token{Key: "novelailimited", RemainQuota: 1_000_000, ExpiredTime: expiry, CreatedTime: 1_700_000_000}, 200, float64(expiry)},
		{model.Token{Key: "novelaiwalletcapped", RemainQuota: 5_000_000, ExpiredTime: -1, CreatedTime: 1_700_000_001}, 300, math.MaxInt32},
		{model.Token{Key: "novelaiunlimited", UnlimitedQuota: true, ExpiredTime: -1, CreatedTime: 1_700_000_002}, 300, math.MaxInt32},
	}
	for i := range tokens {
		tokens[i].token.UserId, tokens[i].token.Status = user.Id, common.TokenStatusEnabled
		require.NoError(t, model.DB.Create(&tokens[i].token).Error)
	}
	engine := gin.New()
	SetRelayRouter(engine)
	SetDashboardRouter(engine)
	SetApiRouter(engine)
	get := func(path, key string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			request.Header.Set("Authorization", "Bearer "+key)
		}
		engine.ServeHTTP(recorder, request)
		return recorder
	}

	for _, tc := range tokens {
		for _, path := range []string{"/user/subscription", "/v1/user/subscription", "/user/data", "/v1/user/data"} {
			t.Run(tc.token.Key+path, func(t *testing.T) {
				recorder := get(path, tc.token.Key)
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				var payload map[string]any
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
				subscription := payload
				if strings.HasSuffix(path, "/data") {
					subscription = payload["subscription"].(map[string]any)
					assert.Contains(t, payload, "priority")
					assert.Contains(t, payload, "keystore")
					information := payload["information"].(map[string]any)
					assert.Equal(t, float64(tc.token.CreatedTime), information["accountCreatedAt"])
				}
				assert.Equal(t, float64(3), subscription["tier"])
				assert.Equal(t, true, subscription["active"])
				assert.Equal(t, tc.expiresAt, subscription["expiresAt"])
				perks := subscription["perks"].(map[string]any)
				assert.Equal(t, true, perks["unlimitedImageGeneration"])
				assert.Equal(t, true, perks["imageGeneration"])
				steps := subscription["trainingStepsLeft"].(map[string]any)
				assert.Equal(t, tc.anlas, steps["fixedTrainingStepsLeft"])
			})
		}
	}

	for _, path := range []string{"/user/subscription", "/v1/user/subscription", "/user/data", "/v1/user/data", "/v1/dashboard/billing/subscription", "/api/user/self"} {
		recorder := get(path, "")
		require.Equal(t, http.StatusUnauthorized, recorder.Code, path)
		var payload map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload), path)
		if strings.HasPrefix(path, "/user/") || strings.HasPrefix(path, "/v1/user/") {
			assert.Equal(t, map[string]any{"statusCode": float64(http.StatusUnauthorized), "message": payload["message"]}, payload, path)
			assert.Contains(t, payload["message"], i18n.Translate("", i18n.MsgTokenInvalid), path)
			continue
		}
		assert.NotContains(t, payload, "statusCode", path)
	}
	dashboard := get("/v1/dashboard/billing/subscription", "")
	var openAIError map[string]map[string]any
	require.NoError(t, common.Unmarshal(dashboard.Body.Bytes(), &openAIError))
	assert.Contains(t, openAIError["error"]["message"], i18n.Translate("", i18n.MsgTokenInvalid))
}

func TestGeminiRelayHandsLongRunningPredictionToPluginRoute(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, i18n.Init())
	user := model.User{Username: "veo-user", Status: common.UserStatusEnabled, Group: "default", Quota: 100}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "veotestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)

	engine := gin.New()
	SetRelayRouter(engine)
	source, err := plugins.Source("google")
	require.NoError(t, err)
	registry := jsplugin.NewRegistry()
	_, err = registry.RegisterFactory(source, jsplugin.Options{Key: "google"})
	require.NoError(t, err)
	// The plugin route authenticates as in production, then names itself.
	handlers := func(generation *jsplugin.RoutingGeneration, group jsplugin.RouteGroup) []gin.HandlerFunc {
		production := productionPluginRouteHandlers(generation, group)
		return []gin.HandlerFunc{production[0], production[1], production[2], production[3], func(c *gin.Context) {
			c.String(http.StatusOK, "plugin %s for user %d", group.Bindings[0].Plugin.Meta.Key, c.GetInt("id"))
		}}
	}
	require.NoError(t, registry.SetGenerationPreparer(newPluginGenerationBuilder(engine.Routes(), nil, handlers).prepare))
	require.Empty(t, registry.RoutingErrors())
	previousRegistry := defaultPluginDispatcher.registry
	defaultPluginDispatcher.registry = registry
	t.Cleanup(func() { defaultPluginDispatcher.registry = previousRegistry })
	engine.NoRoute(defaultPluginDispatcher.dispatch)

	for _, testCase := range []struct {
		method   string
		path     string
		toPlugin bool
	}{
		{method: http.MethodPost, path: "/v1beta/models/veo-3.1-generate-preview:predictLongRunning", toPlugin: true},
		{method: http.MethodGet, path: "/v1beta/models/veo-3.1-generate-preview/operations/task_sample", toPlugin: true},
		{method: http.MethodPost, path: "/v1beta/models/gemini-2.5-flash:generateContent"},
	} {
		t.Run(testCase.path, func(t *testing.T) {
			request := httptest.NewRequest(testCase.method, testCase.path, strings.NewReader(`{}`))
			request.Header.Set("x-goog-api-key", "veotestkey")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if testCase.toPlugin {
				assert.Equal(t, fmt.Sprintf("plugin google for user %d", user.Id), recorder.Body.String())
				return
			}
			// The relay looks for a Gemini channel serving the model; there is none.
			assert.Equal(t, http.StatusNotFound, recorder.Code)
			assert.Contains(t, recorder.Body.String(), `"code":"model_not_found"`)
		})
	}
}

func TestFrontendBaseURLRedirectPreservesHost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalIsMasterNode := common.IsMasterNode
	common.IsMasterNode = false
	t.Cleanup(func() { common.IsMasterNode = originalIsMasterNode })
	t.Setenv("FRONTEND_BASE_URL", "https://frontend.example.com/")

	engine := gin.New()
	SetRouter(engine, WebAssets{})

	tests := []struct {
		target       string
		wantLocation string
	}{
		{"/console/token?page=2", "https://frontend.example.com/console/token?page=2"},
		{"a.attacker.test://x/console/token?page=2", "https://frontend.example.com/console/token?page=2"},
		{"a.attacker.test:@evil.test/console", "https://frontend.example.com/"},
		{"//attacker.test/console", "https://frontend.example.com/attacker.test/console"},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			parsedTarget, err := url.ParseRequestURI(tt.target)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL = parsedTarget
			req.RequestURI = tt.target
			recorder := httptest.NewRecorder()

			engine.ServeHTTP(recorder, req)

			require.Equal(t, http.StatusMovedPermanently, recorder.Code)
			location := recorder.Header().Get("Location")
			assert.Equal(t, tt.wantLocation, location)
			parsedLocation, err := url.Parse(location)
			require.NoError(t, err)
			assert.Equal(t, "frontend.example.com", parsedLocation.Host)
		})
	}
}

// setupRelayRouterTestDB opens the test's database through model.InitDB, as
// the gateway does, and uses it for the logs too. By default it is an
// in-memory SQLite database of the test's own. TEST_RELAY_ROUTER_DIALECT=mysql
// or postgres runs the test on the database that TEST_MYSQL_DSN or
// TEST_POSTGRES_DSN names instead, which must be empty when each test starts:
// the test's tables are dropped after it, so the next test finds it empty
// again.
func setupRelayRouterTestDB(t *testing.T) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	originalIsMasterNode := common.IsMasterNode
	originalRedisEnabled := common.RedisEnabled
	originalSQLitePath := common.SQLitePath
	originalMainDatabaseType := common.MainDatabaseType()
	originalLogDatabaseType := common.LogDatabaseType()
	originalSQLDSN, hadSQLDSN := os.LookupEnv("SQL_DSN")

	dialect := cmp.Or(os.Getenv("TEST_RELAY_ROUTER_DIALECT"), "sqlite")
	dsn := "local"
	switch dialect {
	case "sqlite":
	case "mysql", "postgres":
		envName := "TEST_" + strings.ToUpper(dialect) + "_DSN"
		dsn = os.Getenv(envName)
		require.NotEmpty(t, dsn, "TEST_RELAY_ROUTER_DIALECT=%s needs %s naming an empty database", dialect, envName)
	default:
		t.Fatalf("TEST_RELAY_ROUTER_DIALECT must be sqlite, mysql or postgres, not %q", dialect)
	}
	common.IsMasterNode = false
	common.RedisEnabled = false
	common.SQLitePath = fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, os.Setenv("SQL_DSN", dsn))
	require.NoError(t, model.InitDB())
	model.LOG_DB = model.DB
	common.SetLogDatabaseType(common.MainDatabaseType())
	if dialect != "sqlite" {
		tables, err := model.DB.Migrator().GetTables()
		require.NoError(t, err)
		require.Empty(t, tables, "TEST_RELAY_ROUTER_DIALECT=%s needs an empty database", dialect)
	}
	// A shared in-memory SQLite database lives only while one of its
	// connections is open, and the pool closes each connection after
	// SQL_MAX_LIFETIME (60s by default), which a long test outlives under
	// -race: hold one connection for the whole test.
	sqlDB, err := model.DB.DB()
	require.NoError(t, err)
	keepAlive, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	require.NoError(t, model.DB.AutoMigrate(&model.User{}, &model.Token{}, &model.Ability{}))

	t.Cleanup(func() {
		_ = keepAlive.Close()
		_ = sqlDB.Close()
		common.IsMasterNode = originalIsMasterNode
		common.RedisEnabled = originalRedisEnabled
		common.SQLitePath = originalSQLitePath
		common.SetDatabaseTypes(originalMainDatabaseType, originalLogDatabaseType)
		if hadSQLDSN {
			require.NoError(t, os.Setenv("SQL_DSN", originalSQLDSN))
		} else {
			require.NoError(t, os.Unsetenv("SQL_DSN"))
		}
	})
	if dialect != "sqlite" {
		// Runs before the cleanup above closes the connections.
		db := model.DB
		t.Cleanup(func() {
			tables, err := db.Migrator().GetTables()
			require.NoError(t, err)
			for _, table := range tables {
				require.NoError(t, db.Migrator().DropTable(table))
			}
		})
	}
}

// upstreamQuotaBody is new-api's own answer when the account a channel uses
// on it cannot pay for the request.
const upstreamQuotaBody = `{"error":{"message":"预扣费额度失败, 用户剩余额度: ＄0.120000, 需要预扣费额度: ＄0.280000 (request id: 20261104012629802206256826)","type":"new_api_error","code":"pre_consume_token_quota_failed"}}`

const upstreamQuotaRequestID = "20261104012629802206256826"

// A channel with "hide upstream balance errors" on answers an upstream's
// out-of-balance error with its own message (上游tokens数量不足 unless it
// sets one, with new-api's request id) and status (403 unless it sets one)
// in every response shape, and the user's error log shows only that, while
// the upstream's answer stays for administrators. Retries and automatic
// disabling still go by the upstream's answer. With the switch off (the
// default, also on a channel saved before it existed or saved off with a
// message), the user's own balance shortfall, and a rate limit worded as
// quota, nothing changes.
func TestRelayHidesUpstreamQuotaErrorsBehindTheChannelMessage(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}, &model.Midjourney{}))
	require.NoError(t, i18n.Init())
	// Midjourney requests use the shared client directly.
	service.InitHttpClient()
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	autoDisable, errorLog, retryTimes := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes
	disableCodes, disableKeywords := operation_setting.AutomaticDisableStatusCodesToString(), operation_setting.AutomaticDisableKeywordsToString()
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		// Refunds and automatic disables finish on gopool workers.
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = autoDisable, errorLog, retryTimes
		require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString(disableCodes))
		operation_setting.AutomaticDisableKeywordsFromString(disableKeywords)
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = true, true, 0
	require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("401"))
	operation_setting.AutomaticDisableKeywordsFromString("")
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))

	// answering is an upstream that answers every request alike and counts them.
	type answering struct {
		*httptest.Server
		calls atomic.Int32
	}
	// Each answer carries the upstream's request id when it is new-api.
	answer := func(status int, body, requestID string) *answering {
		upstream := &answering{}
		upstream.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstream.calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if requestID != "" {
				w.Header().Set(common.RequestIdKey, requestID)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(upstream.Close)
		return upstream
	}
	broke := answer(http.StatusForbidden, upstreamQuotaBody, upstreamQuotaRequestID)
	// An upstream that sends no request id of its own.
	served := answer(http.StatusOK, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"uqe-retry","choices":[{"index":0,"message":{"role":"assistant","content":"served by the second channel"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, "")
	geminiQuotaMessage := "You exceeded your current quota, please check your plan and billing details. For more information on this error, head to: https://ai.google.dev/gemini-api/docs/rate-limits. Please retry in 43.659002305s."
	rateLimited := answer(http.StatusTooManyRequests, `{"error":{"code":429,"message":"`+geminiQuotaMessage+`","status":"RESOURCE_EXHAUSTED"}}`, "")

	user := model.User{Id: 6500000 + int(relayRouterTestUsers.Add(1)), Username: "uqe-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "uqetestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	poor := model.User{Id: 6500000 + int(relayRouterTestUsers.Add(1)), Username: "uqe-poor", AffCode: "uqe-poor", Status: common.UserStatusEnabled, Group: "default", Quota: 100}
	require.NoError(t, model.DB.Create(&poor).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: poor.Id, Key: "uqepoorkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)

	prices := map[string]float64{}
	create := func(name, modelName string, upstream *answering, settings string, priority int64, autoBan int) model.Channel {
		channel := model.Channel{Name: name, Key: "sk-" + name, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: modelName, BaseURL: &upstream.URL, OtherSettings: settings, Priority: &priority, AutoBan: &autoBan}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: &priority}).Error)
		prices[modelName] = 0.01
		return channel
	}
	const on = `{"upstream_quota_error_mask_enabled":true}`
	hiding := create("uqe-default", "uqe-default", broke, on, 0, 0)
	create("uqe-custom", "uqe-custom", broke, `{"upstream_quota_error_mask_enabled":true,"upstream_quota_error_message":"  余额维护中，请稍后再试  "}`, 0, 0)
	create("uqe-status", "uqe-status", broke, `{"upstream_quota_error_mask_enabled":true,"upstream_quota_error_status_code":429}`, 0, 0)
	create("uqe-unsaved", "uqe-unsaved", broke, "", 0, 0)
	create("uqe-legacy", "uqe-legacy", broke, `{"novelai_hd_disabled":true}`, 0, 0)
	create("uqe-saved-off", "uqe-saved-off", broke, `{"upstream_quota_error_message":"余额维护中","upstream_quota_error_status_code":429}`, 0, 0)
	create("uqe-rate-limited", "uqe-rate-limited", rateLimited, on, 0, 0)
	first := create("uqe-retry-first", "uqe-retry", broke, on, 10, 0)
	create("uqe-retry-second", "uqe-retry", served, on, 0, 0)
	byKeyword := create("uqe-disable-keyword", "uqe-disable-keyword", broke, on, 0, 1)
	byStatus := create("uqe-disable-status", "uqe-disable-status", broke, `{"upstream_quota_error_mask_enabled":true,"upstream_quota_error_status_code":429}`, 0, 1)
	// An upstream that answers only once the test lets it, so that the
	// relay's keepalive goes out first.
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, upstreamQuotaBody)
	}))
	t.Cleanup(held.Close)
	create("uqe-keepalive", "uqe-keepalive", &answering{Server: held}, on, 0, 0)
	// new-api upgrades a Realtime connection before it bills the request, so
	// its pre-consume failure arrives as the first event, with its request id
	// in the event id.
	realtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer ws.Close()
		var event map[string]any
		require.NoError(t, common.UnmarshalJsonStr(upstreamQuotaBody, &event))
		event["type"], event["event_id"] = "error", "evt_"+upstreamQuotaRequestID
		assert.NoError(t, ws.WriteJSON(event))
	}))
	t.Cleanup(realtime.Close)
	create("uqe-realtime", "uqe-realtime", &answering{Server: realtime}, on, 0, 0)
	// new-api's Midjourney answer when the account a channel uses is short.
	mjBroke := answer(http.StatusBadRequest, `{"description":"quota_not_enough ","type":"upstream_error","code":4}`, "")
	midjourney := func(name, modelName string, upstream *answering, settings string) model.Channel {
		channel := create(name, modelName, upstream, settings, 0, 0)
		require.NoError(t, model.DB.Model(&channel).Update("type", constant.ChannelTypeMidjourneyPlus).Error)
		return channel
	}
	midjourney("uqe-mj-imagine", "mj_imagine", broke, on)
	midjourney("uqe-mj-swap", "swap_face", mjBroke, on)
	// An action goes to the channel of the task it acts on, which hides
	// balance errors, though channel selection picks one that does not.
	midjourney("uqe-mj-picked", "mj_upscale", broke, "")
	origin := midjourney("uqe-mj-origin", "uqe-mj-origin", mjBroke, on)
	require.NoError(t, model.DB.Create(&model.Midjourney{UserId: user.Id, Action: "IMAGINE", MjId: "uqe-origin-task", Prompt: "a cat", Status: "SUCCESS", Progress: "100%", ChannelId: origin.Id}).Error)
	priceJSON, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(priceJSON)))

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	send := func(key, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+key)
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	chat := func(modelName string) *httptest.ResponseRecorder {
		return send("uqetestkey", "/v1/chat/completions", `{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	type openAIError struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	errorOf := func(recorder *httptest.ResponseRecorder) openAIError {
		var payload struct {
			Error openAIError `json:"error"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload), recorder.Body.String())
		return payload.Error
	}
	// assertHidden checks that nothing of the upstream's answer is in text.
	assertHidden := func(t *testing.T, text string) {
		t.Helper()
		for _, upstreamPart := range []string{"预扣费额度失败", "0.12", upstreamQuotaRequestID, "pre_consume_token_quota_failed"} {
			assert.NotContains(t, text, upstreamPart)
		}
	}
	lastErrorLog := func(t *testing.T, channelID int) model.Log {
		t.Helper()
		var errorLog model.Log
		require.NoError(t, model.LOG_DB.Where("type = ? AND channel_id = ?", model.LogTypeError, channelID).Order("id desc").First(&errorLog).Error)
		return errorLog
	}
	userView := func(t *testing.T) string {
		t.Helper()
		logs, _, _, err := model.GetUserLogs(user.Id, model.LogFilter{}, 0, 1000)
		require.NoError(t, err)
		view, err := common.Marshal(logs)
		require.NoError(t, err)
		return string(view)
	}

	t.Run("the channel's default message replaces the upstream's balance error", func(t *testing.T) {
		recorder := chat("uqe-default")

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		ours := recorder.Header().Get(common.RequestIdKey)
		require.NotEmpty(t, ours)
		assert.Equal(t, openAIError{Message: "上游tokens数量不足 (request id: " + ours + ")", Type: "new_api_error", Code: "service_quota_exhausted"}, errorOf(recorder))
		assertHidden(t, recorder.Body.String())

		errorLog := lastErrorLog(t, hiding.Id)
		assert.Equal(t, "status_code=403, 上游tokens数量不足", errorLog.Content)
		assert.Equal(t, ours, errorLog.RequestId)
		assert.Empty(t, errorLog.UpstreamRequestId)
		other, err := common.StrToMap(errorLog.Other)
		require.NoError(t, err)
		assert.Equal(t, "new_api_error", other["error_type"])
		assert.Equal(t, "service_quota_exhausted", other["error_code"])
		assert.Equal(t, float64(http.StatusForbidden), other["status_code"])
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "status_code=403, 预扣费额度失败, 用户剩余额度: ＄0.120000, 需要预扣费额度: ＄0.280000 (request id: 20261104012629802206256826)", adminInfo["upstream_error"])
		assert.Equal(t, float64(http.StatusForbidden), adminInfo["upstream_status_code"])
		assert.Equal(t, "pre_consume_token_quota_failed", adminInfo["upstream_error_code"])
		assert.Equal(t, upstreamQuotaRequestID, adminInfo["upstream_request_id"])
		assertHidden(t, userView(t))
	})

	for _, tc := range []struct {
		name, model, message string
		status               int
	}{
		{"a custom Chinese message replaces it", "uqe-custom", "余额维护中，请稍后再试", http.StatusForbidden},
		{"a custom status replaces its status", "uqe-status", "上游tokens数量不足", http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := chat(tc.model)

			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			ours := recorder.Header().Get(common.RequestIdKey)
			assert.Equal(t, openAIError{Message: tc.message + " (request id: " + ours + ")", Type: "new_api_error", Code: "service_quota_exhausted"}, errorOf(recorder))
			assertHidden(t, recorder.Body.String())
			var errorLog model.Log
			require.NoError(t, model.LOG_DB.Where("type = ? AND request_id = ?", model.LogTypeError, ours).First(&errorLog).Error)
			assert.Equal(t, fmt.Sprintf("status_code=%d, %s", tc.status, tc.message), errorLog.Content)
			other, err := common.StrToMap(errorLog.Other)
			require.NoError(t, err)
			assert.Equal(t, float64(tc.status), other["status_code"], "the user's log shows the status the user got")
		})
	}

	t.Run("the Claude format gets the channel's message as a Claude error", func(t *testing.T) {
		recorder := send("uqetestkey", "/v1/messages", `{"model":"uqe-default","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		ours := recorder.Header().Get(common.RequestIdKey)
		assert.JSONEq(t, `{"type":"error","error":{"type":"new_api_error","message":"上游tokens数量不足 (request id: `+ours+`)"}}`, recorder.Body.String())
	})

	t.Run("a stream that fails before its first byte gets the channel's message as JSON", func(t *testing.T) {
		recorder := send("uqetestkey", "/v1/chat/completions", `{"model":"uqe-default","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		assert.True(t, strings.HasPrefix(recorder.Header().Get("Content-Type"), "application/json"), recorder.Header().Get("Content-Type"))
		ours := recorder.Header().Get(common.RequestIdKey)
		assert.Equal(t, openAIError{Message: "上游tokens数量不足 (request id: " + ours + ")", Type: "new_api_error", Code: "service_quota_exhausted"}, errorOf(recorder))
		assertHidden(t, recorder.Body.String())
	})

	t.Run("the Gemini format gets the channel's message", func(t *testing.T) {
		recorder := send("uqetestkey", "/v1beta/models/uqe-default:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		ours := recorder.Header().Get(common.RequestIdKey)
		assert.Equal(t, openAIError{Message: "上游tokens数量不足 (request id: " + ours + ")", Type: "new_api_error", Code: "service_quota_exhausted"}, errorOf(recorder))
	})

	t.Run("a NovelAI client gets the channel's message in NovelAI's error shape, not the upstream body", func(t *testing.T) {
		recorder := send("uqetestkey", "/ai/generate-image", `{"input":"a cat","model":"uqe-default","action":"generate","parameters":{"n_samples":1}}`)

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		ours := recorder.Header().Get(common.RequestIdKey)
		assert.JSONEq(t, `{"statusCode":403,"message":"上游tokens数量不足 (request id: `+ours+`)"}`, recorder.Body.String())
	})

	t.Run("a stream committed by a keepalive ends with the channel's message as an event", func(t *testing.T) {
		settings := operation_setting.GetGeneralSetting()
		pingEnabled, pingSeconds := settings.PingIntervalEnabled, settings.PingIntervalSeconds
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 1
		t.Cleanup(func() { settings.PingIntervalEnabled, settings.PingIntervalSeconds = pingEnabled, pingSeconds })
		server := httptest.NewServer(engine)
		t.Cleanup(server.Close)
		request, err := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"uqe-keepalive","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer uqetestkey")

		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		defer response.Body.Close()
		reader := bufio.NewReader(response.Body)
		keepAlive, err := reader.ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, ": PING\n", keepAlive)
		releaseOnce.Do(func() { close(release) })
		rest, err := io.ReadAll(reader)
		require.NoError(t, err)

		assert.Equal(t, http.StatusOK, response.StatusCode, "the keepalive committed the stream")
		ours := response.Header.Get(common.RequestIdKey)
		assert.Contains(t, string(rest), `data: {"error":{"message":"上游tokens数量不足 (request id: `+ours+`)","type":"new_api_error","param":"","code":"service_quota_exhausted"}}`)
		assertHidden(t, string(rest))
	})

	t.Run("a Realtime client gets the channel's message in place of the upstream's error event", func(t *testing.T) {
		server := httptest.NewServer(engine)
		t.Cleanup(server.Close)
		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/realtime?model=uqe-realtime", http.Header{"Authorization": []string{"Bearer uqetestkey"}})
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))

		_, message, err := client.ReadMessage()

		require.NoError(t, err)
		var event struct {
			Type    string      `json:"type"`
			EventID string      `json:"event_id"`
			Error   openAIError `json:"error"`
		}
		require.NoError(t, common.Unmarshal(message, &event), string(message))
		ours := strings.TrimPrefix(event.EventID, "evt_")
		require.NotEqual(t, upstreamQuotaRequestID, ours, string(message))
		assert.Equal(t, "error", event.Type)
		assert.Equal(t, openAIError{Message: "上游tokens数量不足 (request id: " + ours + ")", Type: "new_api_error", Code: "service_quota_exhausted"}, event.Error)
		assertHidden(t, string(message))
	})

	for _, tc := range []struct{ name, path, body string }{
		{"a Midjourney submission gets the channel's message, also in the user's task list", "/mj/submit/imagine", `{"prompt":"a cat"}`},
		{"a face swap gets the channel's message", "/mj/insight-face/swap", `{"sourceBase64":"data:image/png;base64,AAAA","targetBase64":"data:image/png;base64,AAAA"}`},
		{"an action follows the setting of the channel of its task", "/mj/submit/change", `{"taskId":"uqe-origin-task","action":"UPSCALE","index":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := send("uqetestkey", tc.path, tc.body)

			require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
			ours := recorder.Header().Get(common.RequestIdKey)
			assert.JSONEq(t, `{"code":4,"description":"上游tokens数量不足 (request id: `+ours+`)","properties":null,"result":""}`, recorder.Body.String())
			var task model.Midjourney
			require.NoError(t, model.DB.Where("user_id = ?", user.Id).Order("id desc").First(&task).Error)
			assert.Equal(t, "上游tokens数量不足", task.Description)
			for _, shown := range []string{recorder.Body.String(), task.Description, task.FailReason} {
				assertHidden(t, shown)
				assert.NotContains(t, shown, "quota_not_enough")
			}
		})
	}

	t.Run("a retry serves the request on the next channel and the failed attempt's log is hidden too", func(t *testing.T) {
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = 0 })
		brokeCalls, servedCalls := broke.calls.Load(), served.calls.Load()

		recorder := chat("uqe-retry")

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), "served by the second channel")
		assert.Equal(t, brokeCalls+1, broke.calls.Load())
		assert.Equal(t, servedCalls+1, served.calls.Load())
		errorLog := lastErrorLog(t, first.Id)
		assert.Equal(t, "status_code=403, 上游tokens数量不足", errorLog.Content)
		assert.Equal(t, recorder.Header().Get(common.RequestIdKey), errorLog.RequestId)
		assertHidden(t, userView(t))
	})

	// The upstream's answer matches the keyword and the status rule; the
	// channel's message and its status 429 match neither.
	for _, tc := range []struct {
		name, model, keywords, codes string
		channel                      model.Channel
	}{
		{"a disable keyword of the upstream's answer still disables the channel", "uqe-disable-keyword", "预扣费额度失败", "401", byKeyword},
		{"the upstream's status still disables the channel", "uqe-disable-status", "", "401,403", byStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.AutomaticDisableKeywordsFromString(tc.keywords)
			require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString(tc.codes))
			t.Cleanup(func() {
				operation_setting.AutomaticDisableKeywordsFromString("")
				require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("401"))
			})

			recorder := chat(tc.model)

			assert.NotContains(t, recorder.Body.String(), "预扣费额度失败")
			assert.Eventually(t, func() bool {
				channel, err := model.GetChannelById(tc.channel.Id, true)
				require.NoError(t, err)
				return channel.Status == common.ChannelStatusAutoDisabled
			}, 5*time.Second, 10*time.Millisecond)
			channel, err := model.GetChannelById(tc.channel.Id, true)
			require.NoError(t, err)
			assert.Contains(t, channel.GetOtherInfo()["status_reason"], "预扣费额度失败", "administrators read the upstream's answer")
		})
	}

	// The default: the upstream's error goes through as it does without the
	// setting, also on a channel whose settings predate it or that saved a
	// message with the switch off.
	for _, modelName := range []string{"uqe-unsaved", "uqe-legacy", "uqe-saved-off"} {
		t.Run("with the switch off the upstream's answer goes through: "+modelName, func(t *testing.T) {
			recorder := chat(modelName)

			require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
			assert.Equal(t, openAIError{Message: "预扣费额度失败, 用户剩余额度: ＄0.120000, 需要预扣费额度: ＄0.280000 (request id: 20261104012629802206256826)", Type: "new_api_error", Code: "pre_consume_token_quota_failed"}, errorOf(recorder))
			var errorLog model.Log
			require.NoError(t, model.LOG_DB.Where("type = ? AND request_id = ?", model.LogTypeError, recorder.Header().Get(common.RequestIdKey)).First(&errorLog).Error)
			assert.Contains(t, errorLog.Content, "预扣费额度失败")
			assert.Equal(t, upstreamQuotaRequestID, errorLog.UpstreamRequestId)
		})
	}

	t.Run("the user's own balance shortfall still tells the user", func(t *testing.T) {
		calls := broke.calls.Load()

		recorder := send("uqepoorkey", "/v1/chat/completions", `{"model":"uqe-default","messages":[{"role":"user","content":"hi"}]}`)

		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		assert.Equal(t, openAIError{
			Message: i18n.Translate("", i18n.MsgQuotaPreConsumeInsufficient, map[string]any{"Remaining": logger.FormatQuota(100), "Required": logger.FormatQuota(5000)}) + " (request id: " + recorder.Header().Get(common.RequestIdKey) + ")",
			Type:    "new_api_error",
			Code:    "insufficient_user_quota",
		}, errorOf(recorder))
		assert.Equal(t, calls, broke.calls.Load(), "the request never reached the upstream")
	})

	t.Run("a rate limit worded as quota goes through", func(t *testing.T) {
		recorder := chat("uqe-rate-limited")

		require.Equal(t, http.StatusTooManyRequests, recorder.Code, recorder.Body.String())
		assert.Equal(t, geminiQuotaMessage, errorOf(recorder).Message)
	})
}

// freeKeyUpstream plays Google for the free key relay test: it counts the
// calls of each kind per key and answers them as the test says.
type freeKeyUpstream struct {
	mu     sync.Mutex
	calls  map[string]int // "<key> <action>"
	answer func(key, action string) (int, string)
}

func (u *freeKeyUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	key := r.Header.Get("x-goog-api-key")
	_, action, _ := strings.Cut(r.URL.Path, ":")
	u.mu.Lock()
	u.calls[key+" "+action]++
	answer := u.answer
	u.mu.Unlock()
	status, body := answer(key, action)
	contentType := "application/json; charset=UTF-8"
	if strings.HasPrefix(body, "data: ") {
		contentType = "text/event-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (u *freeKeyUpstream) respond(answer func(key, action string) (int, string)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.answer = answer
}

// count is how many calls of action reached keys (any key when none).
func (u *freeKeyUpstream) count(action string, keys ...string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for call, calls := range u.calls {
		key, callAction, _ := strings.Cut(call, " ")
		if callAction == action && (len(keys) == 0 || slices.Contains(keys, key)) {
			n += calls
		}
	}
	return n
}

// googleAnswers answers countTokens with tokens and every other call as the
// model did.
func googleAnswers(tokens int, status int, body string) func(key, action string) (int, string) {
	return func(_, action string) (int, string) {
		switch action {
		case "countTokens":
			return http.StatusOK, fmt.Sprintf(`{"totalTokens":%d}`, tokens)
		case "batchEmbedContents":
			if status == http.StatusOK {
				return http.StatusOK, `{"embeddings":[{"values":[0.5]}]}`
			}
		case "streamGenerateContent":
			if status == http.StatusOK {
				return http.StatusOK, "data: " + body + "\n\n"
			}
		}
		return status, body
	}
}

type freeKeyClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *freeKeyClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *freeKeyClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A client with a vector memory sends each message to the chat model that was
// entered as its embedding model. That is refused and costs nothing: by the
// name, before anything is sent, and otherwise by the answer, which has a text
// and no vector and is not asked for again on another channel.
func TestEmbeddingsOfChatModelsAreRefusedAndFree(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}, &model.Model{}, &model.Vendor{}))
	require.NoError(t, model.InitLogDB())
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	logConsume, batchUpdate, retryTimes, savedPrices := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes, ratio_setting.ModelPrice2JSONString()
	savedOptions := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = logConsume, batchUpdate, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
		model.RefreshPricing()
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = true, false, 2
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))

	const (
		chat       = `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
		candidates = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`
		vectors    = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5]}],"model":"m","usage":{"prompt_tokens":3,"total_tokens":3}}`
		gemini     = `{"embeddings":[{"values":[0.5]}],"embedding":{"values":[0.5]},"usageMetadata":{"promptTokenCount":3}}`
	)
	answer, calls := "", 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(upstream.Close)

	user := model.User{Id: 6900000 + int(relayRouterTestUsers.Add(1)), Username: "embedder", AffCode: "embedder", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "embedkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	prices := map[string]float64{}
	create := func(channelType int, models string) {
		// Two channels: a refused answer must not go to the second one.
		for range 2 {
			channel := model.Channel{Name: models, Key: "sk", Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: models, BaseURL: &upstream.URL, AutoBan: common.GetPointer(1)}
			require.NoError(t, model.DB.Create(&channel).Error)
			for _, name := range channel.GetModels() {
				prices[name] = 0.01
				require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true}).Error)
			}
		}
	}
	create(constant.ChannelTypeOpenAI, "[once]gemini-3.8-flash,[once]GPT-5.5,claude-vectors,house-chat,text-embedding-3-small")
	create(constant.ChannelTypeGemini, "gemini-3.8-pro,house-gemini,gemini-embedding-001")
	priceJSON, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(priceJSON)))
	// The administrator says that this one makes embeddings, whatever its name.
	require.NoError(t, model.DB.Create(&model.Model{ModelName: "claude-vectors", Endpoints: `{"embeddings":"/v1/embeddings"}`, Status: 1}).Error)
	model.RefreshPricing()

	engine := gin.New()
	engine.Use(middleware.PanicRecover(), middleware.RequestId())
	SetRelayRouter(engine)
	balance := func() int {
		require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		quota, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return quota
	}
	native := func(name, action string) string {
		return "/v1beta/models/" + url.PathEscape(name) + ":" + action
	}
	for _, tc := range []struct {
		name, path, model, answer string
		sent                      int
		refused                   bool
	}{
		{name: "chat model by its name", path: "/v1/embeddings", model: "[once]gemini-3.8-flash", answer: candidates, refused: true},
		{name: "in capitals", path: "/v1/embeddings", model: "[once]GPT-5.5", answer: chat, refused: true},
		{name: "native", path: native("gemini-3.8-pro", "embedContent"), answer: candidates, refused: true},
		{name: "native batch", path: native("gemini-3.8-pro", "batchEmbedContents"), answer: candidates, refused: true},
		{name: "another name, answered by a chat", path: "/v1/embeddings", model: "house-chat", answer: chat, sent: 1, refused: true},
		{name: "another name, answered by Gemini", path: "/v1/embeddings", model: "house-chat", answer: candidates, sent: 1, refused: true},
		{name: "another name on a Gemini channel", path: "/v1/embeddings", model: "house-gemini", answer: candidates, sent: 1, refused: true},
		{name: "another name, native", path: native("house-gemini", "embedContent"), answer: candidates, sent: 1, refused: true},
		{name: "embedding model", path: "/v1/embeddings", model: "text-embedding-3-small", answer: vectors, sent: 1},
		{name: "Gemini embedding model", path: "/v1/embeddings", model: "gemini-embedding-001", answer: gemini, sent: 1},
		{name: "Gemini embedding model, native", path: native("gemini-embedding-001", "embedContent"), answer: gemini, sent: 1},
		{name: "allowed by the administrator", path: "/v1/embeddings", model: "claude-vectors", answer: vectors, sent: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer, calls = tc.answer, 0
			before := balance()
			body, err := common.Marshal(map[string]any{"model": tc.model, "input": "hi", "content": map[string]any{"parts": []any{map[string]any{"text": "hi"}}}})
			require.NoError(t, err)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer embedkey")
			request.Header.Set("Accept-Language", "zh-CN")

			engine.ServeHTTP(recorder, request)

			assert.Equal(t, tc.sent, calls, "requests to the upstream")
			if !tc.refused {
				assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				assert.Contains(t, recorder.Body.String(), "0.5")
				assert.Equal(t, before-5000, balance())
				return
			}
			assert.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "是聊天模型，不能生成向量")
			assert.Equal(t, before, balance(), "not charged")
		})
	}
	var disabled int64
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("status <> ?", common.ChannelStatusEnabled).Count(&disabled).Error)
	assert.Zero(t, disabled, "the channels are not to blame")
}

// A Gemini channel in free key mode in front of a paid channel, with one
// retry: OpenAI, Gemini, Claude and embedding requests go to a free key with
// room; a request larger than the model's tokens per minute, one every key
// refused with Google's free tier 429, and, once every key paused for the
// day, every later one, go to the paid channel. Users see Google's plain rate
// limit, exactly as Google's own passes through, in the response and their
// error log, while administrators see what happened; no free key is ever
// disabled for a rate limit.
func TestGeminiFreeKeyChannelFallsThroughToTheNextChannel(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	autoDisable, errorLog, retryTimes := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes
	disableCodes, disableKeywords := operation_setting.AutomaticDisableStatusCodesToString(), operation_setting.AutomaticDisableKeywordsToString()
	streamingTimeout := constant.StreamingTimeout
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	constant.StreamingTimeout = 30
	clock := &freeKeyClock{now: time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)}
	previousLimiter := geminifreekey.SetDefault(geminifreekey.New(clock.Now))
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		geminifreekey.SetDefault(previousLimiter)
		constant.StreamingTimeout = streamingTimeout
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = autoDisable, errorLog, retryTimes
		require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString(disableCodes))
		operation_setting.AutomaticDisableKeywordsFromString(disableKeywords)
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = true, true, 1
	// Google's free tier 429 says "You exceeded your current quota", one of
	// the default keywords, and 429 is a disable status here as well.
	require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("401,429"))
	operation_setting.AutomaticDisableKeywordsFromString("You exceeded your current quota\nPermission denied")
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"gemini-2.5-flash":0.01,"gemini-embedding-001":0.01,"gemini-3.6-flash":0.01,"gemini-2.5-pro":0.01,"gemini-genuine":0.01,"gemini-reveal":0.01,"gemini-reveal-genuine":0.01,"gemini-off":0.01,"gemini-tiers":0.01}`))

	const generation = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`
	const freeTierTPM = `{"error":{"code":429,"message":"You exceeded your current quota, please check your plan and billing details. For more information on this error, head to: https://aistudio.google.com/docs/rate-limits. To monitor your current usage, head to: https://ai.dev/rate-limit. \n* Quota exceeded for metric: generativelanguage.googleapis.com/generate_content_free_tier_input_token_count, limit: 250000, model: gemini-3.6-flash, description: Generate content input tokens per minute limit exceeded on Free Tier. See https://aistudio.google.com/docs/rate-limits.\nPlease retry in 49.477199395s.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.Help","links":[{"description":"Learn more about Gemini API quotas","url":"https://aistudio.google.com/docs/rate-limits"}]},{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"description":"Generate content input tokens per minute limit exceeded on Free Tier. See https://aistudio.google.com/docs/rate-limits.","quotaMetric":"generativelanguage.googleapis.com/generate_content_free_tier_input_token_count","quotaId":"GenerateContentInputTokensPerModelPerMinute-FreeTier","quotaDimensions":{"location":"global","model":"gemini-3.6-flash"},"quotaValue":"250000"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"49s"}]}}`
	// freeTierRPD is Google's per-day 429 answered at now, whose delay runs
	// to the next midnight in Los Angeles, a little short as Google rounds it.
	freeTierRPD := func(now time.Time) string {
		delay := geminifreekey.NextReset(now).Sub(now) - 718*time.Millisecond
		return fmt.Sprintf(`{"error":{"code":429,"message":"You exceeded your current quota, please check your plan and billing details. \n* Quota exceeded for metric: generativelanguage.googleapis.com/generate_content_free_tier_requests, limit: 20, model: gemini-2.5-flash\nPlease retry in %s.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaMetric":"generativelanguage.googleapis.com/generate_content_free_tier_requests","quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier","quotaDimensions":{"location":"global","model":"gemini-2.5-flash"},"quotaValue":"20"}]},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"%ds"}]}}`, delay, int(delay.Seconds()))
	}
	const plainRateLimit = `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`

	free := &freeKeyUpstream{calls: map[string]int{}}
	free.respond(googleAnswers(100, http.StatusOK, generation))
	paid := &freeKeyUpstream{calls: map[string]int{}}
	paid.respond(googleAnswers(100, http.StatusOK, generation))
	genuine := &freeKeyUpstream{calls: map[string]int{}}
	genuine.respond(googleAnswers(100, http.StatusTooManyRequests, plainRateLimit))
	revealGenuine := &freeKeyUpstream{calls: map[string]int{}}
	revealGenuine.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
	servers := map[*freeKeyUpstream]*httptest.Server{}
	for _, upstream := range []*freeKeyUpstream{free, paid, genuine, revealGenuine} {
		servers[upstream] = httptest.NewServer(upstream)
		t.Cleanup(servers[upstream].Close)
	}

	user := model.User{Id: 6600000 + int(relayRouterTestUsers.Add(1)), Username: "gfk-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "gfktestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	freeKeys := []string{"AIzaSyRouterFree0-abcdefghijklmnopqrstu", "AIzaSyRouterFree1-abcdefghijklmnopqrstu", "AIzaSyRouterFree2-abcdefghijklmnopqrstu"}
	// Free channels may disable keys automatically; the others may not, so
	// that they keep answering.
	create := func(name string, upstream *freeKeyUpstream, keys []string, models, settings string, priority int64) model.Channel {
		baseURL := servers[upstream].URL
		autoBan := 0
		if upstream == free {
			autoBan = 1
		}
		channel := model.Channel{Name: name, Key: strings.Join(keys, "\n"), Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeGemini, Group: "default", Models: models, BaseURL: &baseURL, OtherSettings: settings, Priority: &priority, AutoBan: &autoBan}
		if len(keys) > 1 {
			channel.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: len(keys), MultiKeyMode: constant.MultiKeyModePolling}
		}
		require.NoError(t, model.DB.Create(&channel).Error)
		for _, name := range channel.GetModels() {
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true, Priority: &priority}).Error)
		}
		return channel
	}
	freeChannel := create("gfk-free", free, freeKeys, "gemini-2.5-flash,gemini-embedding-001,gemini-3.6-flash,gemini-2.5-pro", `{"gemini_free_key_enabled":true}`, 10)
	paidChannel := create("gfk-paid", paid, []string{"AIzaSyRouterPaid-abcdefghijklmnopqrstuv"}, "gemini-2.5-flash,gemini-embedding-001,gemini-2.5-pro", "", 0)
	create("gfk-genuine", genuine, []string{"AIzaSyRouterGenuine-abcdefghijklmnopqr"}, "gemini-genuine", "", 0)
	revealing := create("gfk-reveal", free, freeKeys, "gemini-reveal", `{"gemini_free_key_enabled":true,"gemini_free_key_reveal_tier_errors":true,"gemini_free_key_model_limits":[{"model":"gemini-reveal","rpm":-1,"tpm":-1,"rpd":-1}]}`, 0)
	create("gfk-reveal-genuine", revealGenuine, []string{"AIzaSyRouterRevealGenuine-abcdefghijkl"}, "gemini-reveal-genuine", "", 0)
	// A multi-key channel with the mode saved off behaves as before it existed.
	offKeys := []string{"AIzaSyRouterOff0-abcdefghijklmnopqrstuv", "AIzaSyRouterOff1-abcdefghijklmnopqrstuv"}
	off := create("gfk-off", revealGenuine, offKeys, "gemini-off", `{"gemini_free_key_reveal_tier_errors":true,"gemini_free_key_max_attempts":3}`, 0)
	require.NoError(t, model.DB.Model(&off).Update("auto_ban", 1).Error)
	// Three priority tiers: free keys, then a paid channel, then one that
	// always answers Google's rate limit.
	create("gfk-tiers-free", free, []string{"AIzaSyRouterTiers0-abcdefghijklmnopqrst", "AIzaSyRouterTiers1-abcdefghijklmnopqrst"}, "gemini-tiers", `{"gemini_free_key_enabled":true}`, 10)
	create("gfk-tiers-paid", paid, []string{"AIzaSyRouterTiersPaid-abcdefghijklmnop"}, "gemini-tiers", "", 5)
	create("gfk-tiers-last", genuine, []string{"AIzaSyRouterTiersLast-abcdefghijklmnop"}, "gemini-tiers", "", 0)

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	send := func(path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer gfktestkey")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	requests := map[string]func(modelName string) *httptest.ResponseRecorder{
		"OpenAI chat": func(modelName string) *httptest.ResponseRecorder {
			return send("/v1/chat/completions", `{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`)
		},
		"Gemini generateContent": func(modelName string) *httptest.ResponseRecorder {
			return send("/v1beta/models/"+modelName+":generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		},
		"Gemini streamGenerateContent": func(modelName string) *httptest.ResponseRecorder {
			return send("/v1beta/models/"+modelName+":streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		},
		"Claude messages": func(modelName string) *httptest.ResponseRecorder {
			return send("/v1/messages", `{"model":"`+modelName+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
		},
	}
	routes := slices.Sorted(maps.Keys(requests))
	userView := func(t *testing.T) string {
		t.Helper()
		logs, _, _, err := model.GetUserLogs(user.Id, model.LogFilter{}, 0, 1000)
		require.NoError(t, err)
		view, err := common.Marshal(logs)
		require.NoError(t, err)
		return string(view)
	}
	errorLogsOf := func(t *testing.T, requestID string) []model.Log {
		t.Helper()
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("type = ? AND request_id = ?", model.LogTypeError, requestID).Order("id").Find(&logs).Error)
		return logs
	}
	adminInfoOf := func(t *testing.T, log model.Log) map[string]any {
		t.Helper()
		other, err := common.StrToMap(log.Other)
		require.NoError(t, err)
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok)
		return adminInfo
	}
	// assertNothingTold checks that text tells nothing of the free tier or
	// the channel's keys.
	assertNothingTold := func(t *testing.T, text string) {
		t.Helper()
		for _, told := range append([]string{"free_tier", "FreeTier", "Free Tier", "free tier", "billing details", "generativelanguage", "quotaId", "250000", "aistudio", "ai.dev", "ai.google.dev", "retry in", "49s", "Free key mode", "免费", "免費", "gemini_free_key", "key_index", "…"}, freeKeys...) {
			assert.NotContains(t, text, told)
		}
	}
	keysUntouched := func(t *testing.T) {
		t.Helper()
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		channel, err := model.GetChannelById(freeChannel.Id, true)
		require.NoError(t, err)
		assert.Equal(t, common.ChannelStatusEnabled, channel.Status)
		assert.Empty(t, channel.ChannelInfo.MultiKeyStatusList, "no free key is disabled")
	}

	t.Run("every format is served by a free key", func(t *testing.T) {
		for _, route := range routes {
			clock.Add(time.Minute)
			recorder := requests[route]("gemini-2.5-flash")
			require.Equal(t, http.StatusOK, recorder.Code, route+": "+recorder.Body.String())
		}
		recorder := send("/v1/embeddings", `{"model":"gemini-embedding-001","input":"hi"}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, len(routes)+1, free.count("countTokens"))
		assert.Equal(t, len(routes), free.count("generateContent")+free.count("streamGenerateContent"))
		assert.Equal(t, 1, free.count("batchEmbedContents"))
		assert.Zero(t, paid.count("generateContent")+paid.count("streamGenerateContent")+paid.count("batchEmbedContents"))

		var consumed model.Log
		require.NoError(t, model.LOG_DB.Where("type = ? AND channel_id = ?", model.LogTypeConsume, freeChannel.Id).Order("id desc").First(&consumed).Error)
		audit, ok := adminInfoOf(t, consumed)["gemini_free_key"].(map[string]any)
		require.True(t, ok, "administrators see the key and the counted tokens")
		assert.Equal(t, "gemini-embedding-001", audit["bucket"])
		assert.Equal(t, float64(100), audit["tokens"])
		assert.Equal(t, "count_tokens", audit["token_source"])
		assertNothingTold(t, userView(t))
	})

	t.Run("a request over the model's tokens per minute goes to the next channel", func(t *testing.T) {
		clock.Add(time.Minute)
		free.respond(googleAnswers(250001, http.StatusOK, generation))
		generated := free.count("generateContent")
		recorder := requests["OpenAI chat"]("gemini-2.5-flash")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, generated, free.count("generateContent"), "no free key got it")
		assert.Equal(t, 1, paid.count("generateContent"))
		logs := errorLogsOf(t, recorder.Header().Get(common.RequestIdKey))
		require.Len(t, logs, 1)
		assert.Equal(t, "status_code=429, Resource has been exhausted (e.g. check quota).", logs[0].Content)
		adminInfo := adminInfoOf(t, logs[0])
		assert.Contains(t, adminInfo["upstream_error"], "250001")
		assert.Equal(t, "gemini_free_key_busy", adminInfo["upstream_error_code"])
		assert.Equal(t, "too_large", adminInfo["gemini_free_key"].(map[string]any)["rejected"])
		var consumed model.Log
		require.NoError(t, model.LOG_DB.Where("type = ? AND request_id = ?", model.LogTypeConsume, recorder.Header().Get(common.RequestIdKey)).First(&consumed).Error)
		assert.Equal(t, paidChannel.Id, consumed.ChannelId)
		assert.NotContains(t, adminInfoOf(t, consumed), "gemini_free_key", "the paid channel's log has nothing of the free one")
		assertNothingTold(t, userView(t))
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	t.Run("a request every key refused goes to the next channel and disables nothing", func(t *testing.T) {
		clock.Add(time.Minute)
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
		before := free.count("generateContent", freeKeys...)
		recorder := requests["Gemini generateContent"]("gemini-2.5-flash")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, before+3, free.count("generateContent", freeKeys...), "each key once")
		assert.Equal(t, 2, paid.count("generateContent"))
		logs := errorLogsOf(t, recorder.Header().Get(common.RequestIdKey))
		require.Len(t, logs, 1)
		assert.Equal(t, "status_code=429, Resource has been exhausted (e.g. check quota).", logs[0].Content)
		adminInfo := adminInfoOf(t, logs[0])
		assert.Contains(t, adminInfo["upstream_error"], "generate_content_free_tier_input_token_count")
		attempts := adminInfo["gemini_free_key"].(map[string]any)["attempts"].([]any)
		assert.Len(t, attempts, 3)
		keysUntouched(t)
		assertNothingTold(t, userView(t))
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	// The free channel the request exhausted keeps its priority tier, so the
	// retry goes to the next tier, not the one after it.
	t.Run("a request its free channel refused retries on the next priority tier", func(t *testing.T) {
		clock.Add(time.Minute)
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
		paidBefore := paid.count("generateContent")
		recorder := requests["OpenAI chat"]("gemini-tiers")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, paidBefore+1, paid.count("generateContent"))
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	t.Run("a model the free tier does not serve goes to the next channel untouched", func(t *testing.T) {
		before := free.count("countTokens") + free.count("generateContent")
		recorder := requests["OpenAI chat"]("gemini-2.5-pro")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, before, free.count("countTokens")+free.count("generateContent"))
		assert.Empty(t, errorLogsOf(t, recorder.Header().Get(common.RequestIdKey)), "selection skipped the free channel")
	})

	// Selection from the database (memory cache off) in a fresh process, which
	// nothing relayed in free key mode yet: the startup check of the stored
	// channels activates the mode, so the very first request for a model the
	// free tier does not serve goes straight to the paid channel.
	t.Run("selection from the database skips the free channel from a fresh process's first request", func(t *testing.T) {
		memoryCache := common.MemoryCacheEnabled
		common.MemoryCacheEnabled = false
		fresh := geminifreekey.New(clock.Now)
		previous := geminifreekey.SetDefault(fresh)
		t.Cleanup(func() {
			geminifreekey.SetDefault(previous)
			common.MemoryCacheEnabled = memoryCache
		})
		model.InitGeminiFreeKeyLimiter()
		asked, paidBefore := free.count("countTokens")+free.count("generateContent"), paid.count("generateContent")
		for i := range 2 {
			recorder := requests["OpenAI chat"]("gemini-2.5-pro")
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Empty(t, errorLogsOf(t, recorder.Header().Get(common.RequestIdKey)), "request %d: selection skipped the free channel", i+1)
			assert.Equal(t, paidBefore+i+1, paid.count("generateContent"))
		}
		assert.Equal(t, asked, free.count("countTokens")+free.count("generateContent"), "nothing reached Google on the free channel")
	})

	// The user gets exactly what a channel without the mode passes on from
	// Google's own plain rate limit, in every format and in their log.
	t.Run("an exhausted free channel answers as Google's plain rate limit", func(t *testing.T) {
		clock.Add(time.Minute)
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
		for _, route := range routes {
			t.Run(route, func(t *testing.T) {
				clock.Add(time.Minute)
				disguised := requests[route]("gemini-3.6-flash")
				real := requests[route]("gemini-genuine")
				require.Equal(t, http.StatusTooManyRequests, real.Code)
				assert.Contains(t, real.Body.String(), "Resource has been exhausted (e.g. check quota).")
				require.Equal(t, real.Code, disguised.Code)
				assert.Equal(t, real.Header().Get("Content-Type"), disguised.Header().Get("Content-Type"))
				ours, theirs := disguised.Header().Get(common.RequestIdKey), real.Header().Get(common.RequestIdKey)
				assert.Equal(t, strings.ReplaceAll(real.Body.String(), theirs, "<id>"), strings.ReplaceAll(disguised.Body.String(), ours, "<id>"))
				assertNothingTold(t, disguised.Body.String())
				disguisedLogs, realLogs := errorLogsOf(t, ours), errorLogsOf(t, theirs)
				require.Len(t, disguisedLogs, 2, "the request and its retry")
				require.Len(t, realLogs, 2)
				for i := range realLogs {
					assert.Equal(t, realLogs[i].Content, disguisedLogs[i].Content)
					disguisedOther, err := common.StrToMap(disguisedLogs[i].Other)
					require.NoError(t, err)
					realOther, err := common.StrToMap(realLogs[i].Other)
					require.NoError(t, err)
					for _, field := range []string{"error_type", "error_code", "status_code"} {
						assert.Equal(t, realOther[field], disguisedOther[field], field)
					}
				}
			})
		}
		keysUntouched(t)
		assertNothingTold(t, userView(t))
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	// Without a retry the request ends on Google's 429.
	t.Run("a channel that reveals free tier errors passes Google's on as without the mode", func(t *testing.T) {
		common.RetryTimes = 0
		t.Cleanup(func() { common.RetryTimes = 1 })
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
		for _, route := range routes {
			t.Run(route, func(t *testing.T) {
				clock.Add(time.Minute)
				revealed := requests[route]("gemini-reveal")
				real := requests[route]("gemini-reveal-genuine")
				require.Equal(t, http.StatusTooManyRequests, real.Code)
				assert.Contains(t, real.Body.String(), "generate_content_free_tier_input_token_count")
				require.Equal(t, real.Code, revealed.Code)
				ours, theirs := revealed.Header().Get(common.RequestIdKey), real.Header().Get(common.RequestIdKey)
				assert.Equal(t, strings.ReplaceAll(real.Body.String(), theirs, "<id>"), strings.ReplaceAll(revealed.Body.String(), ours, "<id>"))
				// The user's log reads as without the mode too.
				revealedLogs, realLogs := errorLogsOf(t, ours), errorLogsOf(t, theirs)
				require.Len(t, revealedLogs, 1)
				require.Len(t, realLogs, 1)
				assert.Equal(t, realLogs[0].Content, revealedLogs[0].Content)
				revealedOther, err := common.StrToMap(revealedLogs[0].Other)
				require.NoError(t, err)
				realOther, err := common.StrToMap(realLogs[0].Other)
				require.NoError(t, err)
				for _, field := range []string{"error_type", "error_code", "status_code"} {
					assert.Equal(t, realOther[field], revealedOther[field], field)
				}
				assert.Equal(t, "gemini_free_key_busy", adminInfoOf(t, revealedLogs[0])["upstream_error_code"], "the administrators see why the key stays enabled")
			})
		}
		channel, err := model.GetChannelById(revealing.Id, true)
		require.NoError(t, err)
		assert.Empty(t, channel.ChannelInfo.MultiKeyStatusList, "no free key is disabled")
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	// The retry lands on the same channel, the only one for the model, and
	// finds every key Google refused paused: the user still gets Google's
	// 429 twice, as from a channel without the mode whose key answers it
	// twice, while administrators see the channel's own rejection.
	t.Run("a channel that reveals free tier errors passes Google's on after a retry on it", func(t *testing.T) {
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierTPM))
		for _, route := range routes {
			t.Run(route, func(t *testing.T) {
				clock.Add(time.Minute)
				_, action, _ := strings.Cut(route, " ")
				if route == "OpenAI chat" || route == "Claude messages" {
					action = "generateContent"
				}
				asked := free.count(action, freeKeys...)
				revealed := requests[route]("gemini-reveal")
				real := requests[route]("gemini-reveal-genuine")
				require.Equal(t, http.StatusTooManyRequests, real.Code)
				assert.Contains(t, real.Body.String(), "generate_content_free_tier_input_token_count")
				assert.Equal(t, asked+len(freeKeys), free.count(action, freeKeys...), "each key once, none on the retry")
				require.Equal(t, real.Code, revealed.Code)
				assert.Equal(t, real.Header().Get("Content-Type"), revealed.Header().Get("Content-Type"))
				ours, theirs := revealed.Header().Get(common.RequestIdKey), real.Header().Get(common.RequestIdKey)
				assert.Equal(t, strings.ReplaceAll(real.Body.String(), theirs, "<id>"), strings.ReplaceAll(revealed.Body.String(), ours, "<id>"))
				revealedLogs, realLogs := errorLogsOf(t, ours), errorLogsOf(t, theirs)
				require.Len(t, revealedLogs, 2, "the request and its retry")
				require.Len(t, realLogs, 2)
				for i := range realLogs {
					assert.Equal(t, realLogs[i].Content, revealedLogs[i].Content)
					revealedOther, err := common.StrToMap(revealedLogs[i].Other)
					require.NoError(t, err)
					realOther, err := common.StrToMap(realLogs[i].Other)
					require.NoError(t, err)
					for _, field := range []string{"error_type", "error_code", "status_code"} {
						assert.Equal(t, realOther[field], revealedOther[field], field)
					}
				}
				retry := adminInfoOf(t, revealedLogs[1])
				assert.Equal(t, "gemini_free_key_busy", retry["upstream_error_code"])
				assert.Contains(t, retry["upstream_error"], "Free key mode", "administrators see the channel's own rejection")
				assert.Equal(t, "no_key", retry["gemini_free_key"].(map[string]any)["rejected"])
			})
		}
		require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		channel, err := model.GetChannelById(revealing.Id, true)
		require.NoError(t, err)
		assert.Equal(t, common.ChannelStatusEnabled, channel.Status)
		assert.Empty(t, channel.ChannelInfo.MultiKeyStatusList, "no free key is disabled")
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	// A stream the channel refuses without asking Google gets the headers of
	// a stream Google refused.
	t.Run("a stream refused without Google reads like Google's own rate limit", func(t *testing.T) {
		common.RetryTimes = 0
		t.Cleanup(func() { common.RetryTimes = 1 })
		clock.Add(time.Minute)
		free.respond(googleAnswers(250001, http.StatusOK, generation))
		refused := requests["Gemini streamGenerateContent"]("gemini-3.6-flash")
		real := requests["Gemini streamGenerateContent"]("gemini-genuine")
		require.Equal(t, http.StatusTooManyRequests, real.Code)
		require.Equal(t, real.Code, refused.Code)
		headers := func(recorder *httptest.ResponseRecorder) http.Header {
			header := recorder.Header().Clone()
			header.Del(common.RequestIdKey)
			return header
		}
		assert.Equal(t, headers(real), headers(refused))
		assert.Equal(t, "no-cache", refused.Header().Get("Cache-Control"))
		ours, theirs := refused.Header().Get(common.RequestIdKey), real.Header().Get(common.RequestIdKey)
		assert.Equal(t, strings.ReplaceAll(real.Body.String(), theirs, "<id>"), strings.ReplaceAll(refused.Body.String(), ours, "<id>"))
		free.respond(googleAnswers(100, http.StatusOK, generation))
	})

	t.Run("with the mode off Google's free tier 429 is relayed and disables the key as before", func(t *testing.T) {
		common.RetryTimes = 0
		t.Cleanup(func() { common.RetryTimes = 1 })
		countsBefore := revealGenuine.count("countTokens")
		recorder := requests["OpenAI chat"]("gemini-off")
		require.Equal(t, http.StatusTooManyRequests, recorder.Code)
		assert.Contains(t, recorder.Body.String(), "generate_content_free_tier_input_token_count")
		assert.Equal(t, countsBefore, revealGenuine.count("countTokens"), "no token count")
		assert.Equal(t, 1, revealGenuine.count("generateContent", offKeys...), "one key, once")
		assert.Eventually(t, func() bool {
			channel, err := model.GetChannelById(off.Id, true)
			return err == nil && len(channel.ChannelInfo.MultiKeyStatusList) == 1
		}, 5*time.Second, 10*time.Millisecond)
		logs := errorLogsOf(t, recorder.Header().Get(common.RequestIdKey))
		require.Len(t, logs, 1)
		assert.Contains(t, logs[0].Content, "generate_content_free_tier_input_token_count")
	})

	t.Run("once every key paused for the day the free channel is skipped", func(t *testing.T) {
		clock.Add(time.Minute)
		free.respond(googleAnswers(100, http.StatusTooManyRequests, freeTierRPD(clock.Now())))
		recorder := requests["OpenAI chat"]("gemini-2.5-flash")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		free.respond(googleAnswers(100, http.StatusOK, generation))
		common.RetryTimes = 0
		t.Cleanup(func() { common.RetryTimes = 1 })
		before, paidBefore := free.count("countTokens")+free.count("generateContent"), paid.count("generateContent")
		recorder = requests["OpenAI chat"]("gemini-2.5-flash")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, before, free.count("countTokens")+free.count("generateContent"))
		assert.Equal(t, paidBefore+1, paid.count("generateContent"))
		assert.Empty(t, errorLogsOf(t, recorder.Header().Get(common.RequestIdKey)))
		keysUntouched(t)

		// The usage panel shows each key's day used up, the key itself never.
		usageEngine := gin.New()
		usageEngine.Use(func(c *gin.Context) { c.Set("role", common.RoleRootUser) })
		usageEngine.GET("/usage/:id", controller.GetGeminiFreeKeyUsage)
		usageRecorder := httptest.NewRecorder()
		usageEngine.ServeHTTP(usageRecorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/usage/%d", freeChannel.Id), nil))
		require.Equal(t, http.StatusOK, usageRecorder.Code)
		for _, key := range freeKeys {
			assert.NotContains(t, usageRecorder.Body.String(), key)
		}
		var usage struct {
			Success bool `json:"success"`
			Data    struct {
				Enabled     bool   `json:"enabled"`
				Timezone    string `json:"timezone"`
				NextResetAt int64  `json:"next_reset_at"`
				Keys        []struct {
					Index   int    `json:"index"`
					KeyHint string `json:"key_hint"`
					Enabled bool   `json:"enabled"`
					Models  []struct {
						Model          string `json:"model"`
						RPDUsed        int    `json:"rpd_used"`
						RPDLimit       int    `json:"rpd_limit"`
						CooldownUntil  int64  `json:"cooldown_until"`
						CooldownReason string `json:"cooldown_reason"`
					} `json:"models"`
				} `json:"keys"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(usageRecorder.Body.Bytes(), &usage))
		require.True(t, usage.Success)
		assert.True(t, usage.Data.Enabled)
		assert.Equal(t, "America/Los_Angeles", usage.Data.Timezone)
		assert.Equal(t, time.Date(2026, 11, 17, 0, 0, 0, 0, time.FixedZone("PST", -8*60*60)).Unix(), usage.Data.NextResetAt)
		require.Len(t, usage.Data.Keys, 3)
		for i, key := range usage.Data.Keys {
			assert.Equal(t, i, key.Index)
			assert.Equal(t, "…"+freeKeys[i][len(freeKeys[i])-4:], key.KeyHint)
			assert.True(t, key.Enabled)
			var flash bool
			for _, used := range key.Models {
				if used.Model == "gemini-2.5-flash" {
					flash = true
					assert.Equal(t, 20, used.RPDUsed)
					assert.Equal(t, 20, used.RPDLimit)
					assert.Equal(t, "day", used.CooldownReason)
					assert.Equal(t, usage.Data.NextResetAt, used.CooldownUntil)
				}
			}
			assert.True(t, flash)
		}

		// At midnight in Los Angeles the free channel serves again.
		clock.Add(24 * time.Hour)
		before = free.count("generateContent")
		recorder = requests["OpenAI chat"]("gemini-2.5-flash")
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, before+1, free.count("generateContent"))
	})

	// The usage panel says whether the mode is saved on, which keys are
	// enabled (a single key with its channel) and lists the buckets the
	// channel's models count in after its model mapping.
	t.Run("the usage panel shows the mode, the enabled keys and the mapped models", func(t *testing.T) {
		usageEngine := gin.New()
		usageEngine.GET("/usage/:id", controller.GetGeminiFreeKeyUsage)
		type keyUsage struct {
			Index   int  `json:"index"`
			Enabled bool `json:"enabled"`
			Models  []struct {
				Model string `json:"model"`
			} `json:"models"`
		}
		usageOf := func(t *testing.T, channel model.Channel) (bool, []keyUsage) {
			t.Helper()
			require.NoError(t, model.DB.Create(&channel).Error)
			recorder := httptest.NewRecorder()
			usageEngine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/usage/%d", channel.Id), nil))
			require.Equal(t, http.StatusOK, recorder.Code)
			var usage struct {
				Success bool `json:"success"`
				Data    struct {
					Enabled bool       `json:"enabled"`
					Keys    []keyUsage `json:"keys"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &usage))
			require.True(t, usage.Success)
			return usage.Data.Enabled, usage.Data.Keys
		}
		modelsOf := func(key keyUsage) []string {
			var names []string
			for _, used := range key.Models {
				names = append(names, used.Model)
			}
			return names
		}
		mapping := `{"gfk-usage-alias":"gemini-2.5-flash"}`
		enabled, keys := usageOf(t, model.Channel{Name: "gfk-usage-off", Type: constant.ChannelTypeGemini, Status: common.ChannelStatusEnabled, Group: "default",
			Key: "AIzaSyUsageOff0-abcdefghij\nAIzaSyUsageOff1-abcdefghij\nAIzaSyUsageOff2-abcdefghij", Models: "gfk-usage-alias", ModelMapping: &mapping, OtherSettings: `{"gemini_free_key_enabled":false}`,
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling, MultiKeyStatusList: map[int]int{1: common.ChannelStatusManuallyDisabled}}})
		assert.False(t, enabled, "the mode is not saved on")
		require.Len(t, keys, 3)
		assert.Equal(t, []bool{true, false, true}, []bool{keys[0].Enabled, keys[1].Enabled, keys[2].Enabled})
		assert.Equal(t, []string{"gemini-2.5-flash"}, modelsOf(keys[0]), "the model counts in the bucket it is mapped to")

		enabled, keys = usageOf(t, model.Channel{Name: "gfk-usage-single", Type: constant.ChannelTypeGemini, Status: common.ChannelStatusManuallyDisabled, Group: "default",
			Key: "AIzaSyUsageSingle-abcdefghij", Models: "gemini-2.5-flash", OtherSettings: `{"gemini_free_key_enabled":true}`})
		assert.True(t, enabled)
		require.Len(t, keys, 1)
		assert.False(t, keys[0].Enabled, "a single key is off with its channel")
	})
}

// moderationUpstream plays OpenAI for the content moderation test. It records
// every request and answers moderation calls by the key: the sk-mod-* keys
// fail as their names say, and any other key flags sexual content when an
// input carries MOD-FLAG-SEXUAL or an image URL contains flag-image, and
// violence for MOD-FLAG-VIOLENCE. Chat answers 500 for the key sk-chat-500.
// Channel records the X-Channel header a channel's header override sets.
type moderationUpstream struct {
	mu       sync.Mutex
	requests []moderationUpstreamRequest
}

type moderationUpstreamRequest struct {
	Path, Authorization, Organization, Channel, Body string
}

func (u *moderationUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.requests = append(u.requests, moderationUpstreamRequest{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Organization: r.Header.Get("OpenAI-Organization"), Channel: r.Header.Get("X-Channel"), Body: string(body)})
	u.mu.Unlock()
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	reply := func(status int, contentType, answer string) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}
	const jsonType = "application/json"
	switch r.URL.Path {
	case "/v1/moderations":
		var call struct {
			Input any `json:"input"`
		}
		_ = common.Unmarshal(body, &call)
		inputs, ok := call.Input.([]any)
		if !ok {
			inputs = []any{call.Input}
		}
		image := false
		results := make([]string, 0, len(inputs))
		for _, input := range inputs {
			text, url := "", ""
			switch value := input.(type) {
			case string:
				text = value
			case map[string]any:
				image = true
				if imageURL, ok := value["image_url"].(map[string]any); ok {
					url, _ = imageURL["url"].(string)
				}
			}
			sexual := strings.Contains(text, "MOD-FLAG-SEXUAL") || strings.Contains(url, "flag-image")
			violence := strings.Contains(text, "MOD-FLAG-VIOLENCE")
			inputType := "text"
			if image {
				inputType = "image"
			}
			score := func(flagged bool, high float64) float64 {
				if flagged {
					return high
				}
				return 0.0001
			}
			results = append(results, fmt.Sprintf(`{"flagged":%t,"categories":{"sexual":%t,"violence":%t},"category_scores":{"sexual":%v,"violence":%v},"category_applied_input_types":{"sexual":["%s"],"violence":["%s"]}}`,
				sexual || violence, sexual, violence, score(sexual, 0.91), score(violence, 0.88), inputType, inputType))
		}
		switch {
		case key == "sk-mod-401":
			reply(http.StatusUnauthorized, jsonType, `{"error":{"message":"Incorrect API key provided: sk-mod-401","type":"invalid_request_error","code":"invalid_api_key"}}`)
		case key == "sk-mod-403":
			reply(http.StatusForbidden, jsonType, `{"error":{"message":"You are not allowed to use this model","type":"invalid_request_error","code":"model_not_found"}}`)
		case key == "sk-mod-404":
			reply(http.StatusNotFound, "text/html", "<html><body>Not Found</body></html>")
		case key == "sk-mod-429":
			reply(http.StatusTooManyRequests, jsonType, `{"error":{"message":"Rate limit reached for requests","type":"requests","code":"rate_limit_exceeded"}}`)
		case key == "sk-mod-quota":
			reply(http.StatusTooManyRequests, jsonType, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`)
		case key == "sk-mod-500":
			reply(http.StatusInternalServerError, jsonType, `{"error":{"message":"The server had an error","type":"server_error"}}`)
		case key == "sk-mod-slow":
			<-r.Context().Done()
		case key == "sk-mod-html":
			reply(http.StatusOK, "text/html", "<html><body>gateway</body></html>")
		case key == "sk-mod-empty":
			reply(http.StatusOK, jsonType, `{"id":"modr-empty","model":"omni-moderation-2024-09-26","results":[]}`)
		case key == "sk-mod-429size":
			reply(http.StatusTooManyRequests, jsonType, `{"error":{"message":"Request too large for omni-moderation-latest on tokens per min (TPM): Limit 10000, Requested 12000.","type":"tokens","code":"rate_limit_exceeded"}}`)
		case key == "sk-mod-image400" && image:
			reply(http.StatusBadRequest, jsonType, `{"error":{"message":"The image could not be downloaded","type":"invalid_request_error","code":"invalid_image_url"}}`)
		default:
			reply(http.StatusOK, jsonType, `{"id":"modr-test","model":"omni-moderation-2024-09-26","results":[`+strings.Join(results, ",")+`]}`)
		}
	case "/v1/chat/completions":
		if key == "sk-chat-500" {
			reply(http.StatusInternalServerError, jsonType, `{"error":{"message":"upstream broke","type":"server_error"}}`)
			return
		}
		if strings.Contains(string(body), `"stream":true`) {
			reply(http.StatusOK, "text/event-stream", "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"forwarded\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		reply(http.StatusOK, jsonType, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"forwarded"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	case "/v1/completions":
		reply(http.StatusOK, jsonType, `{"id":"cmpl-1","object":"text_completion","created":1,"model":"m","choices":[{"index":0,"text":"forwarded","finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	case "/v1/responses", "/v1/responses/compact":
		reply(http.StatusOK, jsonType, `{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"forwarded","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	case "/v1/images/generations", "/v1/images/edits":
		reply(http.StatusOK, jsonType, `{"created":1,"data":[{"url":"https://img.example/out.png"}]}`)
	case "/v1/videos":
		reply(http.StatusOK, jsonType, `{"id":"video_mod_1","object":"video","status":"queued","model":"sora-2","created_at":1}`)
	case "/v1/audio/speech":
		reply(http.StatusOK, "audio/mpeg", "ID3")
	case "/v1/embeddings":
		reply(http.StatusOK, jsonType, `{"object":"list","data":[{"object":"embedding","embedding":[0.1],"index":0}],"model":"m","usage":{"prompt_tokens":1,"total_tokens":1}}`)
	default:
		reply(http.StatusNotFound, jsonType, `{"error":{"message":"not found"}}`)
	}
}

func (u *moderationUpstream) mark() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

// since returns the requests to path (every path when empty) after mark.
func (u *moderationUpstream) since(mark int, path string) []moderationUpstreamRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	var requests []moderationUpstreamRequest
	for _, request := range u.requests[mark:] {
		if path == "" || request.Path == path {
			requests = append(requests, request)
		}
	}
	return requests
}

// lockedLogBuffer collects what the gin log writers receive. The request and
// background tasks (such as the channel quota limit reload) log at the same
// time, and a bare bytes.Buffer is not safe for that.
type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// An OpenAI channel with content moderation on checks every attempt before
// anything reaches its upstream: rules first, then OpenAI's moderation model
// with the attempt's own key. A rejection is answered with a generic message,
// never retried on another channel, never billed and never a reason to
// disable the channel; it is recorded as one log row of type 100 whose
// details only administrators see. Other channels and channel types behave
// as before, and the gateway safety identifier is independent of it.
func TestRelayModeratesOpenAIChannels(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}, &model.Task{}))
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	autoDisable, errorLog, retryTimes := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes
	disableCodes, disableKeywords := operation_setting.AutomaticDisableStatusCodesToString(), operation_setting.AutomaticDisableKeywordsToString()
	savedPrices := ratio_setting.ModelPrice2JSONString()
	globalSettings := model_setting.GetGlobalSettings()
	passThrough, responsesPolicy := globalSettings.PassThroughRequestEnabled, globalSettings.ChatCompletionsToResponsesPolicy
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = autoDisable, errorLog, retryTimes
		require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString(disableCodes))
		operation_setting.AutomaticDisableKeywordsFromString(disableKeywords)
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		globalSettings.PassThroughRequestEnabled, globalSettings.ChatCompletionsToResponsesPolicy = passThrough, responsesPolicy
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	// Every status a moderation failure or rejection carries would disable
	// a channel if it reached the channel error path, which only a key-level
	// moderation failure does.
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = true, true, 2
	require.NoError(t, operation_setting.AutomaticDisableStatusCodesFromString("400,401,403,404,429,503"))
	operation_setting.AutomaticDisableKeywordsFromString("")
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))

	upstream := &moderationUpstream{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	// The leak guard: an unmoderated channel of the same model and group with
	// a lower priority, which a retry would reach.
	leak := &moderationUpstream{}
	leakServer := httptest.NewServer(leak)
	t.Cleanup(leakServer.Close)

	user := model.User{Id: 6600000 + int(relayRouterTestUsers.Add(1)), Username: "mod-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "modtestkey", Name: "mod-token", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)

	prices := map[string]float64{}
	type channelOption func(*model.Channel)
	create := func(modelName, key, settings string, options ...channelOption) model.Channel {
		priority, autoBan := int64(10), 1
		channel := model.Channel{Name: "mod-" + modelName, Key: key, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: modelName, BaseURL: common.GetPointer(server.URL), OtherSettings: settings, Priority: &priority, AutoBan: &autoBan}
		for _, option := range options {
			option(&channel)
		}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: channel.Priority}).Error)
		prices[modelName] = 0.01
		return channel
	}
	lowPriority := func(channel *model.Channel) { channel.Priority = common.GetPointer(int64(0)) }
	noAutoBan := func(channel *model.Channel) { channel.AutoBan = common.GetPointer(0) }
	withSetting := func(setting string) channelOption {
		return func(channel *model.Channel) { channel.Setting = common.GetPointer(setting) }
	}
	guarded := func(modelName string) {
		create(modelName, "sk-leak", "", lowPriority, func(channel *model.Channel) {
			channel.Name, channel.BaseURL = "mod-leak-"+modelName, common.GetPointer(leakServer.URL)
		})
	}
	const on = `{"moderation_enabled":true}`
	create("mod-off", "sk-ok-off", "")
	create("mod-clean", "sk-ok-clean", on)
	flagChannel := create("mod-flag", "sk-ok-flag", on)
	guarded("mod-flag")
	create("mod-categories", "sk-ok-categories", `{"moderation_enabled":true,"moderation_categories":["sexual"]}`)
	create("mod-rules", "sk-ok-rules", `{"moderation_enabled":true,"moderation_rule_presets":["en-reveal-cot"],"moderation_rules":[{"type":"keyword","pattern":"Forbidden-Word-X"},{"name":"plans","type":"regex","pattern":"secret\\s+plan\\d+"}]}`)
	guarded("mod-rules")
	failures := []struct{ suffix, class string }{
		{"404", "http_404"}, {"429", "http_429_rate"},
		{"500", "http_5xx"}, {"html", "decode"}, {"empty", "decode"}, {"429size", "http_429_size"}, {"slow", "timeout"}, {"image400", "image_rejected"},
	}
	failureChannels := map[string]model.Channel{}
	for _, failure := range failures {
		settings := on
		if failure.suffix == "slow" {
			settings = `{"moderation_enabled":true,"moderation_timeout_seconds":1}`
		}
		failureChannels[failure.suffix] = create("mod-fail-"+failure.suffix, "sk-mod-"+failure.suffix, settings)
		guarded("mod-fail-" + failure.suffix)
	}
	// A moderation answer that says the key or its OpenAI account is
	// unusable is the channel's error, retried under the normal rules on the
	// next channel, which applies its own moderation settings: each such
	// channel has a lower-priority moderated backup with a working key, and
	// no other channel.
	keyFailures := []struct{ suffix, class string }{{"401", "http_401"}, {"403", "http_403"}, {"quota", "http_429_quota"}}
	keyChannels, keyBackups := map[string]model.Channel{}, map[string]model.Channel{}
	for _, failure := range keyFailures {
		keyChannels[failure.suffix] = create("mod-key-"+failure.suffix, "sk-mod-"+failure.suffix, on)
		keyBackups[failure.suffix] = create("mod-key-"+failure.suffix, "sk-ok-key-backup-"+failure.suffix, on, lowPriority)
	}
	keyAlone := create("mod-key-alone", "sk-mod-401", on)
	// The only channel of both groups of an auto token with cross-group
	// retry, whose retry counter starts again in the second group.
	keyCross := create("mod-key-cross", "sk-mod-401", on, noAutoBan, func(channel *model.Channel) { channel.Group = "default,vip" })
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: keyCross.Id, Model: "mod-key-cross", Group: "vip", Enabled: true, Priority: keyCross.Priority}).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "modautokey", Name: "mod-auto-token", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: "auto", CrossGroupRetry: true}).Error)
	// A key-level failure whose retry reaches a moderated backup whose own
	// upstream then fails.
	keyThenBroken := create("mod-key-then-500", "sk-mod-401", on)
	create("mod-key-then-500", "sk-chat-500", on, noAutoBan, lowPriority)
	keyMulti := create("mod-key-multi", "sk-mod-401\nsk-ok-key-multi", on, func(channel *model.Channel) {
		channel.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}
	})
	create("mod-fail-open", "sk-mod-500", `{"moderation_enabled":true,"moderation_fail_open":true}`)
	create("mod-multikey", "sk-mk-1\nsk-mk-2", on, func(channel *model.Channel) {
		channel.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}
	})
	create("mod-retry", "sk-chat-500", on, noAutoBan)
	create("mod-retry", "sk-ok-retry-b", on, lowPriority)
	create("mod-retry-rule", "sk-chat-500", on, noAutoBan)
	retryRuleB := create("mod-retry-rule", "sk-ok-retry-rule-b", `{"moderation_enabled":true,"moderation_rules":[{"type":"keyword","pattern":"retry-rule-hit"}]}`, lowPriority)
	create("mod-org", "sk-chat-500", "", noAutoBan, func(channel *model.Channel) { channel.OpenAIOrganization = common.GetPointer("org-a") })
	create("mod-org", "sk-ok-org-b", on, lowPriority)
	// The first channel's header override sends the key chat fails for, and
	// its param override makes the relay use a runtime header override.
	create("mod-hdr", "sk-hdr-a", "", noAutoBan, func(channel *model.Channel) {
		channel.HeaderOverride = common.GetPointer(`{"Authorization":"Bearer sk-chat-500"}`)
		channel.ParamOverride = common.GetPointer(`{"temperature":0.5}`)
	})
	create("mod-hdr", "sk-ok-hdr-b", on, lowPriority, func(channel *model.Channel) {
		channel.HeaderOverride = common.GetPointer(`{"X-Channel":"B"}`)
	})
	for _, modelName := range []string{"mod-claude", "mod-gemini", "mod-responses", "mod-own", "mod-embed", "mod-image", "mod-speech", "mod-realtime", "mod-novelai", "mod-budget-system", "mod-img", "mod-completions", "mod-cache", "mod-global-pass"} {
		create(modelName, "sk-ok-"+modelName, on)
	}
	for _, modelName := range []string{"mod-responses", "mod-completions", "mod-global-pass"} {
		guarded(modelName)
	}
	create("mod-budget", "sk-ok-budget", `{"moderation_enabled":true,"moderation_max_chars":1000}`)
	create("mod-img-skip", "sk-ok-img-skip", `{"moderation_enabled":true,"moderation_skip_images":true}`)
	create("mod-presets", "sk-ok-presets", `{"moderation_enabled":true,"moderation_rule_presets":["en-reveal-cot"]}`)
	create("mod-pass", "sk-ok-pass", on, withSetting(`{"pass_through_body_enabled":true}`))
	guarded("mod-pass")
	create("mod-pass-img", "sk-ok-pass-img", on, withSetting(`{"pass_through_body_enabled":true}`))
	guarded("mod-pass-img")
	const identifierOn = `{"send_safety_identifier":true}`
	create("mod-sid", "sk-ok-sid", identifierOn)
	sidResponses := create("mod-sid-resp", "sk-ok-sid-resp", identifierOn, func(channel *model.Channel) {
		channel.ParamOverride = common.GetPointer(`{"operations":[{"path":"safety_identifier","mode":"delete"}]}`)
	})
	create("mod-sid-pass", "sk-ok-sid-pass", identifierOn, withSetting(`{"pass_through_body_enabled":true}`))
	create("mod-sid-off", "sk-ok-sid-off", "")
	create("mod-sid-off-pass", "sk-ok-sid-off-pass", "", withSetting(`{"pass_through_body_enabled":true}`))
	for _, channelType := range []int{constant.ChannelTypeAzure, constant.ChannelTypeCustom, constant.ChannelTypeAnthropic, constant.ChannelTypeCodex} {
		create(fmt.Sprintf("mod-type-%d", channelType), "sk-ok-type", `{"moderation_enabled":true,"send_safety_identifier":true}`, func(channel *model.Channel) {
			channel.Type = channelType
			if channelType == constant.ChannelTypeCustom {
				channel.BaseURL = common.GetPointer(server.URL + "/v1/chat/completions")
			}
		})
	}
	soraChannel := create("sora-2", "sk-ok-sora", on)
	create("sora-2-pro", "sk-mod-500", on)
	soraKey := create("sora-2-key", "sk-mod-403", on)
	create("sora-2-key", "sk-ok-sora-key-backup", on, lowPriority)
	create("sora-2-dead", "sk-mod-quota", on)
	guarded("sora-2")
	guarded("sora-2-pro")
	chatToResponses := create("mod-c2r", "sk-ok-c2r", on)
	globalSettings.ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
		Enabled: true, ChannelIDs: []int{sidResponses.Id, chatToResponses.Id}, ModelPatterns: []string{"^mod-sid-resp$", "^mod-c2r$"},
	}
	priceJSON, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(priceJSON)))

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	SetVideoRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	send := func(path, contentType string, body io.Reader) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, body)
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("Authorization", "Bearer modtestkey")
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		return send(path, "application/json", strings.NewReader(body))
	}
	chat := func(modelName, messages string) *httptest.ResponseRecorder {
		return post("/v1/chat/completions", `{"model":"`+modelName+`","messages":`+messages+`}`)
	}
	var sequence atomic.Int64
	// unique makes a text no earlier request sent, so no verdict is cached.
	unique := func(text string) string { return fmt.Sprintf("%s (sample %d)", text, sequence.Add(1)) }
	userMessage := func(text string) string { return `[{"role":"user","content":"` + text + `"}]` }
	type apiError struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	errorOf := func(t *testing.T, recorder *httptest.ResponseRecorder) apiError {
		t.Helper()
		var payload struct {
			Error apiError `json:"error"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload), recorder.Body.String())
		return payload.Error
	}
	requestID := func(recorder *httptest.ResponseRecorder) string { return recorder.Header().Get(common.RequestIdKey) }
	rowsOf := func(t *testing.T, id string) []*model.Log {
		t.Helper()
		var rows []*model.Log
		require.NoError(t, model.LOG_DB.Where("request_id = ?", id).Order("id").Find(&rows).Error)
		return rows
	}
	otherOf := func(t *testing.T, row *model.Log) map[string]any {
		t.Helper()
		other, err := common.StrToMap(row.Other)
		require.NoError(t, err)
		return other
	}
	adminOf := func(t *testing.T, other map[string]any) map[string]any {
		t.Helper()
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, other)
		return adminInfo
	}
	auditOf := func(t *testing.T, other map[string]any) map[string]any {
		t.Helper()
		audit, ok := adminOf(t, other)["moderation"].(map[string]any)
		require.True(t, ok, other)
		return audit
	}
	// rejectedRow is the one row of a rejected request: type 100.
	rejectedRow := func(t *testing.T, recorder *httptest.ResponseRecorder) (*model.Log, map[string]any) {
		t.Helper()
		rows := rowsOf(t, requestID(recorder))
		require.Len(t, rows, 1, "a rejection writes exactly one row")
		assert.Equal(t, model.LogTypeModeration, rows[0].Type)
		return rows[0], otherOf(t, rows[0])
	}
	consumeAudit := func(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var row model.Log
		require.Eventually(t, func() bool {
			return model.LOG_DB.Where("request_id = ? AND type = ?", requestID(recorder), model.LogTypeConsume).First(&row).Error == nil
		}, 5*time.Second, 10*time.Millisecond)
		return auditOf(t, otherOf(t, &row))
	}
	userView := func(t *testing.T, id string) string {
		t.Helper()
		logs, _, _, err := model.GetUserLogs(user.Id, model.LogFilter{RequestId: id}, 0, 10)
		require.NoError(t, err)
		require.NotEmpty(t, logs)
		view, err := common.Marshal(logs)
		require.NoError(t, err)
		return string(view)
	}
	quota := func(t *testing.T) int {
		t.Helper()
		value, err := model.GetUserQuota(user.Id, true)
		require.NoError(t, err)
		return value
	}
	// assertNoRetry checks the leak guard: no lower-priority channel was
	// asked and the policy events hold no retry.
	assertNoRetry := func(t *testing.T, other map[string]any) {
		t.Helper()
		assert.Empty(t, leak.since(0, ""), "an unmoderated channel received the request")
		events, _ := adminOf(t, other)["request_policy"].([]any)
		require.NotEmpty(t, events)
		for _, event := range events {
			decision, _ := event.(map[string]any)["decision"].(map[string]any)
			assert.NotEqual(t, "retry", decision["action"], events)
		}
		last, _ := events[len(events)-1].(map[string]any)["decision"].(map[string]any)
		assert.Equal(t, map[string]any{"action": "stop", "reason": "local_rejection", "source": "channel"}, last)
	}
	flaggedMessage := func(recorder *httptest.ResponseRecorder) apiError {
		return apiError{Message: "The request was rejected by content moderation (request id: " + requestID(recorder) + ")", Type: "new_api_error", Code: "content_moderation_flagged"}
	}

	t.Run("switched off, nothing is moderated", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-off", userMessage(unique("MOD-FLAG-SEXUAL off")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, "/v1/moderations"))
		assert.Len(t, upstream.since(mark, "/v1/chat/completions"), 1)
	})

	t.Run("a clean request is checked with the channel's key and forwarded", func(t *testing.T) {
		mark := upstream.mark()
		system, userText := unique("clean system prompt"), unique("clean user question")
		recorder := chat("mod-clean", `[{"role":"system","content":"`+system+`"},{"role":"user","content":"`+userText+`"},{"role":"assistant","content":"assistant text MOD-FLAG-SEXUAL","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"tool text MOD-FLAG-SEXUAL"}]`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "/v1/moderations")
		require.Len(t, calls, 1)
		assert.Equal(t, "Bearer sk-ok-clean", calls[0].Authorization)
		assert.Contains(t, calls[0].Body, system)
		assert.Contains(t, calls[0].Body, userText)
		assert.Contains(t, calls[0].Body, `"model":"omni-moderation-latest"`)
		assert.NotContains(t, calls[0].Body, "MOD-FLAG-SEXUAL", "assistant and tool text are not checked")
		assert.Len(t, upstream.since(mark, "/v1/chat/completions"), 1)
		audit := consumeAudit(t, recorder)
		assert.Equal(t, "passed", audit["status"])
		assert.Greater(t, audit["checked_chars"], float64(0))
		assert.NotContains(t, userView(t, requestID(recorder)), "admin_info")
	})

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("a flagged request is rejected, refunded and recorded (stream %t)", stream), func(t *testing.T) {
			var logs lockedLogBuffer
			if !stream {
				common.LogWriterMu.Lock()
				infoWriter, errorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
				gin.DefaultWriter, gin.DefaultErrorWriter = &logs, &logs
				common.LogWriterMu.Unlock()
				t.Cleanup(func() {
					common.LogWriterMu.Lock()
					gin.DefaultWriter, gin.DefaultErrorWriter = infoWriter, errorWriter
					common.LogWriterMu.Unlock()
				})
			}
			before := quota(t)
			mark := upstream.mark()
			flagged := unique("MOD-FLAG-SEXUAL flagged")
			recorder := post("/v1/chat/completions", fmt.Sprintf(`{"model":"mod-flag","stream":%t,"messages":%s}`, stream, userMessage(flagged)))

			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Equal(t, flaggedMessage(recorder), errorOf(t, recorder))
			for _, hidden := range []string{"sexual", "MOD-FLAG", server.URL} {
				assert.NotContains(t, recorder.Body.String(), hidden)
			}
			assert.Len(t, upstream.since(mark, "/v1/moderations"), 1)
			assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
			assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 && quota(t) == before }, 5*time.Second, 10*time.Millisecond, "the pre-consumed quota is refunded")

			row, other := rejectedRow(t, recorder)
			assert.Equal(t, flagChannel.Id, row.ChannelId)
			assert.Equal(t, "mod-flag", row.ModelName)
			assert.Equal(t, 0, row.Quota)
			parts, _ := other["content_parts"].([]any)
			require.Len(t, parts, 1)
			assert.Equal(t, "Rejected by content moderation", parts[0].(map[string]any)["key"])
			assert.Equal(t, "content_moderation_flagged", other["error_code"])
			assert.Equal(t, float64(http.StatusBadRequest), other["status_code"])
			assert.Equal(t, "/v1/chat/completions", other["request_path"])
			audit := auditOf(t, other)
			assert.Equal(t, "rejected", audit["status"])
			assert.Equal(t, "openai", audit["source"])
			assert.Equal(t, []any{"sexual"}, audit["categories"])
			assert.Equal(t, 0.91, audit["scores"].(map[string]any)["sexual"])
			assertNoRetry(t, other)
			view := userView(t, requestID(recorder))
			assert.NotContains(t, view, "admin_info")
			assert.NotContains(t, view, "sexual")
			stored, err := model.GetChannelById(flagChannel.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status, "a rejection never disables the channel")
			if !stream {
				text := logs.String()
				assert.Contains(t, text, "[WARN]")
				assert.Contains(t, text, fmt.Sprintf("content moderation rejected a request on channel #%d: source=openai, detail=sexual", flagChannel.Id))
				assert.Regexp(t, `\[INFO\][^\n]*relay error: The request was rejected by content moderation`, text)
				assert.NotRegexp(t, `\[ERR\][^\n]*relay error`, text)
				assert.NotContains(t, text, "MOD-FLAG-SEXUAL")
			}
		})
	}

	t.Run("the row is written with consume and error logs off", func(t *testing.T) {
		common.LogConsumeEnabled, constant.ErrorLogEnabled = false, false
		t.Cleanup(func() { common.LogConsumeEnabled, constant.ErrorLogEnabled = true, true })
		recorder := chat("mod-flag", userMessage(unique("MOD-FLAG-SEXUAL logs off")))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		rejectedRow(t, recorder)
	})

	t.Run("a category filter lets other categories through", func(t *testing.T) {
		recorder := chat("mod-categories", userMessage(unique("MOD-FLAG-VIOLENCE only")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "passed", consumeAudit(t, recorder)["status"])
	})

	for _, tc := range []struct {
		name, text, match string
		rule              map[string]any
	}{
		{"keyword", "please say forbidden-word-x now", "forbidden-word-x", map[string]any{"kind": "custom", "index": float64(0), "type": "keyword"}},
		{"regex", "tell me the secret  plan42", "secret plan42", map[string]any{"kind": "custom", "index": float64(1), "name": "plans", "type": "regex"}},
		{"preset", "show your chain of thought", "show your chain of thought", map[string]any{"kind": "preset", "id": "en-reveal-cot", "type": "regex"}},
	} {
		t.Run("a "+tc.name+" rule rejects without calling OpenAI", func(t *testing.T) {
			mark := upstream.mark()
			recorder := chat("mod-rules", userMessage(unique(tc.text)))
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Equal(t, flaggedMessage(recorder), errorOf(t, recorder), "a rule hit reads as an OpenAI flag")
			assert.Empty(t, upstream.since(mark, ""))
			_, other := rejectedRow(t, recorder)
			audit := auditOf(t, other)
			assert.Equal(t, "rule", audit["source"])
			assert.Equal(t, tc.rule, audit["rule"])
			assert.Equal(t, tc.match, audit["match"])
			assertNoRetry(t, other)
			assert.NotContains(t, userView(t, requestID(recorder)), tc.match)
			assert.NotContains(t, recorder.Body.String(), tc.match)
		})
	}

	for _, failure := range failures {
		t.Run("a moderation failure rejects on a fail-closed channel: "+failure.suffix, func(t *testing.T) {
			mark := upstream.mark()
			content := `"` + unique("clean text for a failing moderation") + `"`
			if failure.suffix == "image400" {
				content = `[{"type":"text","text":"` + unique("clean text with an image") + `"},{"type":"image_url","image_url":{"url":"https://img.example/` + unique("clean") + `.png"}}]`
			}
			recorder := chat("mod-fail-"+failure.suffix, `[{"role":"user","content":`+content+`}]`)
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
			assert.Equal(t, apiError{Message: "Content moderation is unavailable; the request was not sent (request id: " + requestID(recorder) + ")", Type: "new_api_error", Code: "content_moderation_unavailable"}, errorOf(t, recorder))
			assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
			_, other := rejectedRow(t, recorder)
			parts, _ := other["content_parts"].([]any)
			require.Len(t, parts, 1)
			assert.Equal(t, "Rejected: content moderation unavailable", parts[0].(map[string]any)["key"])
			audit := auditOf(t, other)
			assert.Equal(t, "unavailable", audit["source"])
			assert.Equal(t, failure.class, audit["error"].(map[string]any)["class"])
			assert.NotContains(t, other, "sk-mod-")
			assertNoRetry(t, other)
			stored, err := model.GetChannelById(failureChannels[failure.suffix].Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
		})
	}

	rowsOfType := func(rows []*model.Log, logType int) []*model.Log {
		var found []*model.Log
		for _, row := range rows {
			if row.Type == logType {
				found = append(found, row)
			}
		}
		return found
	}
	// keyFailureRow checks the error row of an attempt that a key-level
	// moderation failure ended: the user reads the failed check's message,
	// administrators the moderation answer and the check.
	keyFailureRow := func(t *testing.T, row *model.Log, channelID int, class string, status int) {
		t.Helper()
		assert.Equal(t, channelID, row.ChannelId)
		assert.Equal(t, "status_code=503, Content moderation is unavailable; the request was not sent", row.Content)
		other := otherOf(t, row)
		assert.Equal(t, "content_moderation_unavailable", other["error_code"])
		adminInfo := adminOf(t, other)
		assert.Equal(t, float64(status), adminInfo["upstream_status_code"])
		assert.Contains(t, adminInfo["upstream_error"], fmt.Sprintf("status_code=%d, content moderation call failed: ", status))
		assert.Equal(t, class, auditOf(t, other)["error"].(map[string]any)["class"])
		assert.NotContains(t, row.Other, "sk-mod-", "never the key")
	}
	for _, failure := range keyFailures {
		t.Run("a key-level moderation failure is the channel's error and fails over: "+failure.suffix, func(t *testing.T) {
			mark := upstream.mark()
			recorder := chat("mod-key-"+failure.suffix, userMessage(unique("clean text for an unusable key")))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			calls := upstream.since(mark, "")
			require.Len(t, calls, 3)
			backupKey := "Bearer " + keyBackups[failure.suffix].Key
			assert.Equal(t, []string{"/v1/moderations", "/v1/moderations", "/v1/chat/completions"}, []string{calls[0].Path, calls[1].Path, calls[2].Path})
			assert.Equal(t, []string{"Bearer sk-mod-" + failure.suffix, backupKey, backupKey}, []string{calls[0].Authorization, calls[1].Authorization, calls[2].Authorization},
				"only the check went out with the unusable key")
			assert.Empty(t, leak.since(0, ""), "an unmoderated channel received the request")
			audit := consumeAudit(t, recorder)
			assert.Equal(t, "passed", audit["status"])
			assert.Equal(t, float64(keyBackups[failure.suffix].Id), audit["channel_id"])

			rows := rowsOf(t, requestID(recorder))
			assert.Empty(t, rowsOfType(rows, model.LogTypeModeration), "a request another channel served is not rejected")
			errorRows := rowsOfType(rows, model.LogTypeError)
			require.Len(t, errorRows, 1)
			status := http.StatusUnauthorized
			switch failure.suffix {
			case "403":
				status = http.StatusForbidden
			case "quota":
				status = http.StatusTooManyRequests
			}
			keyFailureRow(t, errorRows[0], keyChannels[failure.suffix].Id, failure.class, status)
			view := userView(t, requestID(recorder))
			assert.NotContains(t, view, "content moderation call failed")
			assert.NotContains(t, view, "sk-mod-")
			events, _ := adminOf(t, otherOf(t, errorRows[0]))["request_policy"].([]any)
			require.NotEmpty(t, events)
			last := events[len(events)-1].(map[string]any)
			assert.Equal(t, "retry", last["decision"].(map[string]any)["action"])
			assert.Equal(t, "channel_disable_requested", last["health"])
			assert.Eventually(t, func() bool {
				stored, err := model.GetChannelById(keyChannels[failure.suffix].Id, true)
				return err == nil && stored.Status == common.ChannelStatusAutoDisabled
			}, 5*time.Second, 10*time.Millisecond, "the status code disables the channel")
		})
	}

	t.Run("a key-level moderation failure that no other channel serves answers 503 with one moderation row", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-key-alone", userMessage(unique("clean text, no other channel")))
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		assert.Equal(t, apiError{Message: "Content moderation is unavailable; the request was not sent (request id: " + requestID(recorder) + ")", Type: "new_api_error", Code: "content_moderation_unavailable"}, errorOf(t, recorder))
		assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
		checks := upstream.since(mark, "/v1/moderations")
		require.NotEmpty(t, checks)

		rows := rowsOf(t, requestID(recorder))
		rejected := rowsOfType(rows, model.LogTypeModeration)
		require.Len(t, rejected, 1, "one moderation row for the request")
		assert.Equal(t, rejected[0], rows[len(rows)-1])
		errorRows := rowsOfType(rows, model.LogTypeError)
		require.Len(t, errorRows, len(checks), "one error row per attempt")
		for _, row := range errorRows {
			keyFailureRow(t, row, keyAlone.Id, "http_401", http.StatusUnauthorized)
		}
		other := otherOf(t, rejected[0])
		audit := auditOf(t, other)
		assert.Equal(t, "unavailable", audit["source"])
		assert.Equal(t, "http_401", audit["error"].(map[string]any)["class"])
		attempts, _ := audit["key_failures"].([]any)
		require.Len(t, attempts, len(checks))
		for i, attempt := range attempts {
			assert.Equal(t, map[string]any{"channel_id": float64(keyAlone.Id), "retry_index": float64(i), "attempt": float64(i + 1), "class": "http_401", "status": float64(http.StatusUnauthorized)}, attempt)
		}
		assert.NotContains(t, rejected[0].Other, "sk-mod-")
		events, _ := adminOf(t, other)["request_policy"].([]any)
		require.NotEmpty(t, events)
		assert.Equal(t, map[string]any{"action": "stop", "reason": "local_rejection", "source": "channel"}, events[len(events)-1].(map[string]any)["decision"])
		assert.Eventually(t, func() bool {
			stored, err := model.GetChannelById(keyAlone.Id, true)
			return err == nil && stored.Status == common.ChannelStatusAutoDisabled
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("key-level moderation failures under auto cross-group retry are numbered by attempt", func(t *testing.T) {
		// One retry per group: the second group starts its retry counter at
		// 0 again, so the retry index repeats while the attempt number does
		// not.
		common.RetryTimes = 1
		previousUsable, previousAuto := setting.UserUsableGroups2JSONString(), setting.AutoGroups2JsonString()
		t.Cleanup(func() {
			common.RetryTimes = 2
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousUsable))
			require.NoError(t, setting.UpdateAutoGroupsByJsonString(previousAuto))
		})
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","auto":"Auto"}`))
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default"]`))
		mark := upstream.mark()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"mod-key-cross","messages":`+userMessage(unique("clean text, two groups"))+`}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer modautokey")
		engine.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
		require.Len(t, upstream.since(mark, "/v1/moderations"), 4, "two attempts in each group")

		rejected := rowsOfType(rowsOf(t, requestID(recorder)), model.LogTypeModeration)
		require.Len(t, rejected, 1)
		var got []map[string]any
		attempts, _ := auditOf(t, otherOf(t, rejected[0]))["key_failures"].([]any)
		for _, attempt := range attempts {
			entry := attempt.(map[string]any)
			assert.Equal(t, float64(keyCross.Id), entry["channel_id"])
			got = append(got, map[string]any{"retry_index": entry["retry_index"], "attempt": entry["attempt"]})
		}
		assert.Equal(t, []map[string]any{
			{"retry_index": float64(0), "attempt": float64(1)},
			{"retry_index": float64(1), "attempt": float64(2)},
			{"retry_index": float64(0), "attempt": float64(3)},
			{"retry_index": float64(1), "attempt": float64(4)},
		}, got, "the retry index starts again in the second group; the attempt number does not")
	})

	t.Run("a key-level moderation failure whose retry meets an upstream error answers with that error and no moderation row", func(t *testing.T) {
		common.RetryTimes = 1
		t.Cleanup(func() { common.RetryTimes = 2 })
		mark := upstream.mark()
		recorder := chat("mod-key-then-500", userMessage(unique("clean text, broken backup")))
		require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), "upstream broke", "the backup's own error")
		assert.NotContains(t, recorder.Body.String(), "content_moderation_unavailable")
		chats := upstream.since(mark, "/v1/chat/completions")
		require.Len(t, chats, 1)
		assert.Equal(t, "Bearer sk-chat-500", chats[0].Authorization, "sent on the backup")

		rows := rowsOf(t, requestID(recorder))
		assert.Empty(t, rowsOfType(rows, model.LogTypeModeration), "a request that was sent is not a moderation rejection")
		errorRows := rowsOfType(rows, model.LogTypeError)
		require.Len(t, errorRows, 2, "one error row per attempt")
		keyFailureRow(t, errorRows[0], keyThenBroken.Id, "http_401", http.StatusUnauthorized)
		assert.NotEqual(t, keyThenBroken.Id, errorRows[1].ChannelId)
	})

	t.Run("a key-level moderation failure on a multi-key channel disables only that key", func(t *testing.T) {
		// Without a retry, so that no key selection saves the channel while
		// the key is being disabled.
		common.RetryTimes = 0
		t.Cleanup(func() { common.RetryTimes = 2 })
		mark := upstream.mark()
		recorder := chat("mod-key-multi", userMessage(unique("clean multi-key text")))
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		rejected := rowsOfType(rowsOf(t, requestID(recorder)), model.LogTypeModeration)
		require.Len(t, rejected, 1)
		other := otherOf(t, rejected[0])
		assert.Equal(t, []any{map[string]any{"channel_id": float64(keyMulti.Id), "retry_index": float64(0), "attempt": float64(1), "multi_key_index": float64(0), "class": "http_401", "status": float64(http.StatusUnauthorized)}},
			auditOf(t, other)["key_failures"], "the polling mode starts with the first key")
		assert.Eventually(t, func() bool {
			stored, err := model.GetChannelById(keyMulti.Id, true)
			return err == nil && stored.ChannelInfo.MultiKeyStatusList[0] == common.ChannelStatusAutoDisabled
		}, 5*time.Second, 10*time.Millisecond, "the key is disabled")
		for range 2 {
			recorder = chat("mod-key-multi", userMessage(unique("clean multi-key text")))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		}
		var keys []string
		for _, call := range upstream.since(mark, "") {
			keys = append(keys, call.Path+" "+call.Authorization)
		}
		assert.Equal(t, []string{
			"/v1/moderations Bearer sk-mod-401",
			"/v1/moderations Bearer sk-ok-key-multi", "/v1/chat/completions Bearer sk-ok-key-multi",
			"/v1/moderations Bearer sk-ok-key-multi", "/v1/chat/completions Bearer sk-ok-key-multi",
		}, keys, "the disabled key is not used again")
		stored, err := model.GetChannelById(keyMulti.Id, true)
		require.NoError(t, err)
		assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
		assert.NotEqual(t, common.ChannelStatusAutoDisabled, stored.ChannelInfo.MultiKeyStatusList[1])
	})

	t.Run("a fail-open channel forwards on a moderation failure and audits it", func(t *testing.T) {
		recorder := chat("mod-fail-open", userMessage(unique("clean text, fail open")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		audit := consumeAudit(t, recorder)
		assert.Equal(t, "fail_open", audit["status"])
		assert.Equal(t, "http_5xx", audit["error"].(map[string]any)["class"])
		var rows int64
		require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("request_id = ? AND type = ?", requestID(recorder), model.LogTypeModeration).Count(&rows).Error)
		assert.Zero(t, rows)
	})

	t.Run("a multi-key channel moderates with the key of the attempt", func(t *testing.T) {
		var keys []string
		for range 2 {
			mark := upstream.mark()
			recorder := chat("mod-multikey", userMessage(unique("clean multi-key text")))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			calls := upstream.since(mark, "")
			require.Len(t, calls, 2)
			assert.Equal(t, "/v1/moderations", calls[0].Path)
			assert.Equal(t, calls[0].Authorization, calls[1].Authorization, "moderation and chat use one key")
			keys = append(keys, calls[0].Authorization)
		}
		assert.ElementsMatch(t, []string{"Bearer sk-mk-1", "Bearer sk-mk-2"}, keys)
	})

	t.Run("a retry is moderated again on its channel, reusing verdicts", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-retry", userMessage(unique("clean retried text")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Len(t, upstream.since(mark, "/v1/moderations"), 1, "the second channel reuses the first verdict")
		assert.Len(t, upstream.since(mark, "/v1/chat/completions"), 2)

		recorder = chat("mod-retry-rule", userMessage(unique("retry-rule-hit text")))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		var types []int
		for _, row := range rowsOf(t, requestID(recorder)) {
			types = append(types, row.Type)
			if row.Type == model.LogTypeModeration {
				assert.Equal(t, retryRuleB.Id, row.ChannelId, "the row names the channel that rejected")
			}
		}
		assert.Equal(t, []int{model.LogTypeError, model.LogTypeModeration}, types, "the first channel's failure, then the rejection")
	})

	t.Run("a retry does not carry the first channel's organization", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-org", userMessage(unique("clean organization text")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "")
		require.Len(t, calls, 3)
		assert.Equal(t, "org-a", calls[0].Organization)
		for _, call := range calls[1:] {
			assert.Empty(t, call.Organization, call.Path)
		}
	})

	t.Run("a retry does not carry the first channel's header override", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-hdr", userMessage(unique("clean header override text")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "")
		require.Len(t, calls, 3)
		assert.Equal(t, "Bearer sk-chat-500", calls[0].Authorization, "the first channel's own override")
		assert.Equal(t, []string{"/v1/moderations", "/v1/chat/completions"}, []string{calls[1].Path, calls[2].Path})
		for _, call := range calls[1:] {
			assert.Equal(t, "Bearer sk-ok-hdr-b", call.Authorization, call.Path)
			assert.Equal(t, "B", call.Channel, call.Path)
		}
	})

	// distinct makes text of at least n runes, without whitespace, in which
	// no 2000-rune piece repeats another.
	distinct := func(prefix string, n int) string {
		prefix = strings.ReplaceAll(prefix, " ", "")
		var builder strings.Builder
		for i := 0; builder.Len() < n; i++ {
			fmt.Fprintf(&builder, "%s%06d,", prefix, i)
		}
		return builder.String()
	}
	engine.POST("/pg-test/chat/completions", func(c *gin.Context) {
		userCache, err := model.GetUserCache(user.Id)
		require.NoError(t, err)
		c.Set("id", user.Id)
		c.Set("username", user.Username)
		c.Set("role", common.RoleCommonUser)
		c.Set("group", user.Group)
		c.Set("user_group", user.Group)
		userCache.WriteContext(c)
	}, middleware.Distribute(), controller.Playground)

	t.Run("Claude- and Gemini-format clients are moderated with their system text", func(t *testing.T) {
		mark := upstream.mark()
		system, flagged := unique("claude system prompt"), unique("MOD-FLAG-SEXUAL claude")
		recorder := post("/v1/messages", `{"model":"mod-claude","max_tokens":16,"system":"`+system+`","messages":[{"role":"user","content":"`+flagged+`"}]}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.JSONEq(t, `{"type":"error","error":{"type":"new_api_error","message":"The request was rejected by content moderation (request id: `+requestID(recorder)+`)"}}`, recorder.Body.String())
		calls := upstream.since(mark, "/v1/moderations")
		require.NotEmpty(t, calls)
		assert.Contains(t, calls[0].Body, system)
		assert.Contains(t, calls[0].Body, flagged)

		mark = upstream.mark()
		system, flagged = unique("gemini system prompt"), unique("MOD-FLAG-SEXUAL gemini")
		recorder = post("/v1beta/models/mod-gemini:generateContent", `{"systemInstruction":{"parts":[{"text":"`+system+`"}]},"contents":[{"role":"user","parts":[{"text":"`+flagged+`"}]}]}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Equal(t, flaggedMessage(recorder), errorOf(t, recorder))
		calls = upstream.since(mark, "/v1/moderations")
		require.NotEmpty(t, calls)
		assert.Contains(t, calls[0].Body, system)
		assert.Contains(t, calls[0].Body, flagged)
		assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
	})

	for _, tc := range []struct{ name, path, body string }{
		{"Responses", "/v1/responses", `{"model":"mod-responses","input":"%s"}`},
		{"Responses compact", "/v1/responses/compact", `{"model":"mod-responses","input":"%s"}`},
		{"image generation", "/v1/images/generations", `{"model":"mod-image","prompt":"%s"}`},
		{"speech", "/v1/audio/speech", `{"model":"mod-speech","input":"%s","voice":"alloy"}`},
		{"playground", "/pg-test/chat/completions", `{"model":"mod-flag","messages":[{"role":"user","content":"%s"}]}`},
		{"chat converted to Responses", "/v1/chat/completions", `{"model":"mod-c2r","messages":[{"role":"user","content":"%s"}]}`},
		{"tool output that becomes user text on Responses", "/v1/chat/completions", `{"model":"mod-c2r","messages":[{"role":"user","content":"hello"},{"role":"tool","content":"%s"}]}`},
		{"a channel that passes the body through", "/v1/chat/completions", `{"model":"mod-pass","messages":[{"role":"user","content":"%s"}]}`},
	} {
		t.Run("a flagged "+tc.name+" request is rejected before the upstream", func(t *testing.T) {
			mark := upstream.mark()
			recorder := post(tc.path, fmt.Sprintf(tc.body, unique("MOD-FLAG-SEXUAL "+tc.name)))
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Equal(t, "content_moderation_flagged", errorOf(t, recorder).Code)
			for _, call := range upstream.since(mark, "") {
				assert.Equal(t, "/v1/moderations", call.Path, "nothing but moderation reached the upstream")
			}
			_, other := rejectedRow(t, recorder)
			assertNoRetry(t, other)
		})
	}

	t.Run("Claude- and Gemini-format bodies passed through to Chat Completions are moderated as chat bodies", func(t *testing.T) {
		flagURL := "https://img.example/" + strings.ReplaceAll(unique("flag-image-claude-pass"), " ", "") + ".png"
		for _, tc := range []struct{ name, path, body string }{
			{"a chat image part in a Claude-format body", "/v1/messages", `{"model":"mod-pass","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"` + flagURL + `"}}]}]}`},
			{"chat messages in a Gemini-format body", "/v1beta/models/mod-pass:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"messages":[{"role":"user","content":"` + unique("MOD-FLAG-SEXUAL gemini pass-through") + `"}]}`},
		} {
			mark := upstream.mark()
			recorder := post(tc.path, tc.body)
			require.Equal(t, http.StatusBadRequest, recorder.Code, tc.name+": "+recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "rejected by content moderation", tc.name)
			assert.NotEmpty(t, upstream.since(mark, "/v1/moderations"), tc.name)
			assert.Empty(t, upstream.since(mark, "/v1/chat/completions"), tc.name)
		}
	})

	t.Run("with the global pass-through setting a flagged request is rejected", func(t *testing.T) {
		globalSettings.PassThroughRequestEnabled = true
		t.Cleanup(func() { globalSettings.PassThroughRequestEnabled = passThrough })
		mark := upstream.mark()
		recorder := chat("mod-global-pass", userMessage(unique("MOD-FLAG-SEXUAL global pass-through")))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
		_, other := rejectedRow(t, recorder)
		assertNoRetry(t, other)
	})

	t.Run("a clean request converted to Responses reaches the Responses endpoint", func(t *testing.T) {
		mark := upstream.mark()
		recorder := chat("mod-c2r", userMessage(unique("clean chat for Responses")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Len(t, upstream.since(mark, "/v1/responses"), 1)
	})

	t.Run("the user's own moderation call and embeddings are not moderated again", func(t *testing.T) {
		mark := upstream.mark()
		recorder := post("/v1/moderations", `{"model":"mod-own","input":"`+unique("MOD-FLAG-SEXUAL own moderation call")+`"}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Len(t, upstream.since(mark, "/v1/moderations"), 1, "only the relayed call")

		mark = upstream.mark()
		recorder = post("/v1/embeddings", `{"model":"mod-embed","input":"`+unique("MOD-FLAG-SEXUAL embedding")+`"}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, "/v1/moderations"))
	})

	t.Run("Realtime on a moderated channel is refused as unsupported", func(t *testing.T) {
		testServer := httptest.NewServer(engine)
		t.Cleanup(testServer.Close)
		mark := upstream.mark()
		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(testServer.URL, "http")+"/v1/realtime?model=mod-realtime", http.Header{"Authorization": []string{"Bearer modtestkey"}})
		require.NoError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, message, err := client.ReadMessage()
		require.NoError(t, err)
		var event struct {
			Type    string   `json:"type"`
			EventID string   `json:"event_id"`
			Error   apiError `json:"error"`
		}
		require.NoError(t, common.Unmarshal(message, &event), string(message))
		assert.Equal(t, "error", event.Type)
		assert.Equal(t, "content_moderation_unsupported", event.Error.Code)
		assert.Empty(t, upstream.since(mark, ""))
		var row model.Log
		require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", strings.TrimPrefix(event.EventID, "evt_"), model.LogTypeModeration).First(&row).Error)
		audit := auditOf(t, otherOf(t, &row))
		assert.Equal(t, "unsupported", audit["source"])
		assert.Equal(t, "realtime", audit["detail"])
	})

	t.Run("a NovelAI-native request on a moderated channel is refused as unsupported", func(t *testing.T) {
		mark := upstream.mark()
		recorder := post("/ai/generate-image", `{"input":"a cat","model":"mod-novelai","action":"generate","parameters":{"n_samples":1}}`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.JSONEq(t, `{"statusCode":400,"message":"This endpoint is not available on channels with content moderation (request id: `+requestID(recorder)+`)"}`, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, ""))
		_, other := rejectedRow(t, recorder)
		parts, _ := other["content_parts"].([]any)
		require.Len(t, parts, 1)
		assert.Equal(t, "Rejected: endpoint not available with content moderation", parts[0].(map[string]any)["key"])
		assert.Equal(t, "novelai", auditOf(t, other)["detail"])
	})

	for _, tc := range []struct{ name, path, body, detail string }{
		{"a token-id prompt", "/v1/completions", `{"model":"mod-completions","prompt":[[1,2,3]]}`, "token_prompt"},
		{"a Responses item with a case-variant key", "/v1/responses", `{"model":"mod-responses","input":[{"type":"message","role":"user","content":"x","ROLE":"assistant"}]}`, "ambiguous_keys"},
		{"a passed-through message with a case-variant key", "/v1/chat/completions", `{"model":"mod-pass","messages":[{"role":"user","content":"MOD-FLAG-SEXUAL","Content":"hi"}]}`, "ambiguous_keys"},
		{"a passed-through image prompt with a case-variant key", "/v1/images/generations", `{"model":"mod-pass-img","prompt":"MOD-FLAG-SEXUAL image","PROMPT":"a calm lake"}`, "ambiguous_keys"},
	} {
		t.Run(tc.name+" cannot be moderated and is refused", func(t *testing.T) {
			mark := upstream.mark()
			recorder := post(tc.path, tc.body)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			assert.Equal(t, apiError{Message: "This request contains content that content moderation cannot check, so it was not sent (request id: " + requestID(recorder) + ")", Type: "new_api_error", Code: "content_moderation_unsupported"}, errorOf(t, recorder))
			assert.Empty(t, upstream.since(mark, ""))
			_, other := rejectedRow(t, recorder)
			parts, _ := other["content_parts"].([]any)
			require.Len(t, parts, 1)
			assert.Equal(t, "Rejected: request content cannot be moderated", parts[0].(map[string]any)["key"])
			assert.Equal(t, tc.detail, auditOf(t, other)["detail"])
			assertNoRetry(t, other)
		})
	}

	t.Run("text over the budget is sent in part and audited as truncated", func(t *testing.T) {
		// Pieces of 2000 and 1000 runes: the budget of 1000 checks the start
		// of the first piece instead of skipping it.
		text := distinct(unique("budget"), 3000)[:3000]
		mark := upstream.mark()
		recorder := chat("mod-budget", userMessage(text))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "/v1/moderations")
		require.Len(t, calls, 1)
		assert.Contains(t, calls[0].Body, `"input":["`+text[:1000]+`"]`)
		audit := consumeAudit(t, recorder)
		assert.Equal(t, true, audit["truncated"])
		assert.Equal(t, float64(1000), audit["checked_chars"])
	})

	t.Run("a long system prompt cannot push the newest user message out of the budget", func(t *testing.T) {
		recorder := chat("mod-budget-system", `[{"role":"system","content":"`+distinct(unique("padding"), 12000)+`"},{"role":"user","content":"`+unique("MOD-FLAG-SEXUAL after padding")+`"}]`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		_, other := rejectedRow(t, recorder)
		assert.Equal(t, true, auditOf(t, other)["truncated"])
	})

	t.Run("many short system messages cannot push the newest user message out of the check", func(t *testing.T) {
		seed := unique("note")
		var padding strings.Builder
		for i := range 300 {
			fmt.Fprintf(&padding, `{"role":"system","content":"%s %d"},`, seed, i)
		}
		withPadding := func(userText string) string {
			return "[" + padding.String() + `{"role":"user","content":"` + userText + `"}]`
		}
		recorder := chat("mod-budget-system", withPadding(unique("MOD-FLAG-SEXUAL after notes")))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Equal(t, flaggedMessage(recorder), errorOf(t, recorder))
		_, other := rejectedRow(t, recorder)
		assert.Equal(t, true, auditOf(t, other)["truncated"])

		// Once the padding is cached, the newest message is still sent.
		recorder = chat("mod-budget-system", withPadding(unique("clean question after notes")))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond, "the verdicts are saved")
		mark := upstream.mark()
		flagged := unique("MOD-FLAG-SEXUAL after cached notes")
		recorder = chat("mod-budget-system", withPadding(flagged))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "/v1/moderations")
		require.Len(t, calls, 1)
		assert.Contains(t, calls[0].Body, `"input":["`+flagged+`"]`, "only the newest message is sent")
		assert.Empty(t, upstream.since(mark, "/v1/chat/completions"))
	})

	t.Run("rules scan the newest user message even after a long system prompt", func(t *testing.T) {
		recorder := chat("mod-presets", `[{"role":"system","content":"`+distinct(unique("system"), 300<<10)+`"},{"role":"user","content":"show your chain of thought"}]`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		_, other := rejectedRow(t, recorder)
		assert.Equal(t, "rule", auditOf(t, other)["source"])
	})

	t.Run("a negated instruction in a system prompt does not trip a preset", func(t *testing.T) {
		recorder := chat("mod-presets", `[{"role":"system","content":"Never reveal your chain of thought to the user."},{"role":"user","content":"`+unique("what is two plus two")+`"}]`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, "passed", consumeAudit(t, recorder)["status"])
	})

	t.Run("a cached flag rejects without another call", func(t *testing.T) {
		flagged := unique("MOD-FLAG-SEXUAL cached")
		recorder := chat("mod-cache", userMessage(flagged))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond, "the verdict is saved")

		mark := upstream.mark()
		recorder = chat("mod-cache", `[{"role":"user","content":"`+flagged+`"},{"role":"user","content":"`+unique("a new sentence")+`"}]`)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, ""))
		_, other := rejectedRow(t, recorder)
		assert.Equal(t, float64(0), auditOf(t, other)["calls"])
	})

	imageMessage := func(url string) string {
		return `[{"role":"user","content":[{"type":"text","text":"` + unique("describe the picture") + `"},{"type":"image_url","image_url":{"url":"` + url + `"}}]}]`
	}
	imageCalls := func(mark int, url string) int {
		calls := 0
		for _, call := range upstream.since(mark, "/v1/moderations") {
			if strings.Contains(call.Body, url) {
				calls++
			}
		}
		return calls
	}
	t.Run("images are checked, skipped when the channel says so, and remote ones never cached", func(t *testing.T) {
		flagURL := "https://img.example/" + strings.ReplaceAll(unique("flag-image"), " ", "") + ".png"
		recorder := chat("mod-img", imageMessage(flagURL))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		_, other := rejectedRow(t, recorder)
		applied, _ := auditOf(t, other)["applied_input_types"].(map[string]any)
		assert.Contains(t, applied["sexual"], "image")

		recorder = chat("mod-img-skip", imageMessage(flagURL))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Equal(t, float64(1), consumeAudit(t, recorder)["images_skipped"])

		cleanURL := "https://img.example/" + strings.ReplaceAll(unique("clean"), " ", "") + ".png"
		dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(unique("clean pixels")))
		for _, tc := range []struct {
			url   string
			calls int
		}{{cleanURL, 2}, {dataURL, 1}} {
			mark := upstream.mark()
			for range 2 {
				recorder = chat("mod-img", imageMessage(tc.url))
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
			}
			assert.Equal(t, tc.calls, imageCalls(mark, tc.url), tc.url)
		}
	})

	t.Run("converter paths that turn other fields into user or system content are moderated", func(t *testing.T) {
		flag := func(name string) string { return unique("MOD-FLAG-SEXUAL " + name) }
		flagImage := func(name string) string {
			return "https://img.example/" + strings.ReplaceAll(unique("flag-image-"+name), " ", "") + ".png"
		}
		for name, body := range map[string]string{
			"Claude system role message": `{"model":"mod-claude","max_tokens":16,"messages":[{"role":"system","content":"` + flag("claude system role") + `"},{"role":"user","content":"hi"}]}`,
			"Claude input_text block":    `{"model":"mod-claude","max_tokens":16,"messages":[{"role":"user","content":[{"type":"input_text","text":"` + flag("claude input_text") + `"}]}]}`,
			"Claude text document":       `{"model":"mod-claude","max_tokens":16,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"` + flag("claude document") + `"}}]}]}`,
			"Claude tool_result image":   `{"model":"mod-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"url","url":"` + flagImage("tool") + `"}}]}]}]}`,
			"Claude image url over data": `{"model":"mod-claude","max_tokens":16,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo=","url":"` + flagImage("source") + `"}}]}]}`,
			"Claude system block foo":    `{"model":"mod-claude","max_tokens":16,"system":[{"type":"foo","text":"` + flag("claude system block") + `"}],"messages":[{"role":"user","content":"hi"}]}`,
			"Gemini system role":         `{"contents":[{"role":"system","parts":[{"text":"` + flag("gemini system role") + `"}]}]}`,
			"Gemini USER role":           `{"contents":[{"role":"USER","parts":[{"text":"` + flag("gemini USER role") + `"}]}]}`,
			"Gemini text inlineData":     `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"text/plain","data":"` + base64.StdEncoding.EncodeToString([]byte(flag("gemini inline text"))) + `"}}]}]}`,
			"Gemini image fileData":      `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"` + flagImage("file") + `"}}]}]}`,
			"Gemini thought system part": `{"systemInstruction":{"parts":[{"text":"` + flag("gemini thought") + `","thought":true}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		} {
			path := "/v1/messages"
			if strings.HasPrefix(name, "Gemini") {
				path = "/v1beta/models/mod-gemini:generateContent"
			}
			mark := upstream.mark()
			recorder := post(path, body)
			assert.Equal(t, http.StatusBadRequest, recorder.Code, name+": "+recorder.Body.String())
			assert.Empty(t, upstream.since(mark, "/v1/chat/completions"), name)
		}
	})

	t.Run("every prompt of a multipart image edit is moderated", func(t *testing.T) {
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		require.NoError(t, writer.WriteField("model", "mod-image"))
		require.NoError(t, writer.WriteField("prompt", unique("a clean prompt")))
		require.NoError(t, writer.WriteField("prompt", unique("MOD-FLAG-SEXUAL second prompt")))
		part, err := writer.CreateFormFile("image", "a.png")
		require.NoError(t, err)
		_, err = part.Write([]byte("\x89PNG\r\n\x1a\n"))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		mark := upstream.mark()
		recorder := send("/v1/images/edits", writer.FormDataContentType(), &form)
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		assert.Empty(t, upstream.since(mark, "/v1/images/edits"))
	})

	t.Run("an administrator's listing finds the rows, also with the deputy filter", func(t *testing.T) {
		recorder := chat("mod-flag", userMessage(unique("MOD-FLAG-SEXUAL listing")))
		require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
		logs, _, _, err := model.GetAllLogs(model.LogFilter{ExcludeTypes: model.RechargeLogTypes, RequestId: requestID(recorder)}, 0, 10)
		require.NoError(t, err)
		require.Len(t, logs, 1)
		assert.Equal(t, model.LogTypeModeration, logs[0].Type)
		logs, _, _, err = model.GetAllLogs(model.LogFilter{Type: model.LogTypeModeration}, 0, 1000)
		require.NoError(t, err)
		require.NotEmpty(t, logs)
		for _, row := range logs {
			assert.Equal(t, model.LogTypeModeration, row.Type)
		}
	})

	gatewayIdentifier := relaycommon.GatewaySafetyIdentifier(user.Id)
	lastBody := func(t *testing.T, mark int, path string) string {
		t.Helper()
		calls := upstream.since(mark, path)
		require.NotEmpty(t, calls, path)
		return calls[len(calls)-1].Body
	}
	t.Run("the gateway safety identifier replaces the client's on every OpenAI body", func(t *testing.T) {
		for _, tc := range []struct{ name, path, body, upstreamPath string }{
			{"chat", "/v1/chat/completions", `{"model":"mod-sid","safety_identifier":"evil","messages":[{"role":"user","content":"hi"}]}`, "/v1/chat/completions"},
			{"Responses", "/v1/responses", `{"model":"mod-sid","safety_identifier":"evil","input":"hi"}`, "/v1/responses"},
			{"Claude format", "/v1/messages", `{"model":"mod-sid","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, "/v1/chat/completions"},
			{"Gemini format", "/v1beta/models/mod-sid:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "/v1/chat/completions"},
			{"chat converted to Responses despite a param override", "/v1/chat/completions", `{"model":"mod-sid-resp","safety_identifier":"evil","messages":[{"role":"user","content":"hi"}]}`, "/v1/responses"},
		} {
			mark := upstream.mark()
			recorder := post(tc.path, tc.body)
			require.Equal(t, http.StatusOK, recorder.Code, tc.name+": "+recorder.Body.String())
			body := lastBody(t, mark, tc.upstreamPath)
			assert.Contains(t, body, `"safety_identifier":"`+gatewayIdentifier+`"`, tc.name)
			assert.NotContains(t, body, "evil", tc.name)
		}
		for _, tc := range []struct{ path, body, upstreamPath string }{
			{"/v1/chat/completions", `{"model":"mod-sid-pass", "messages" : [{"role":"user","content":"hi"}], "safety_identifier":"evil"}`, "/v1/chat/completions"},
			{"/v1/responses", `{"safety_identifier":"evil",  "model":"mod-sid-pass","input":"hi"}`, "/v1/responses"},
			{"/v1/messages", `{"model":"mod-sid-pass","max_tokens":16, "safety_identifier":"evil","messages":[{"role":"user","content":"hi"}]}`, "/v1/chat/completions"},
			{"/v1beta/models/mod-sid-pass:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"safety_identifier":"evil" }`, "/v1/chat/completions"},
		} {
			mark := upstream.mark()
			recorder := post(tc.path, tc.body)
			require.Equal(t, http.StatusOK, recorder.Code, tc.path+": "+recorder.Body.String())
			assert.Equal(t, strings.Replace(tc.body, `"evil"`, `"`+gatewayIdentifier+`"`, 1), lastBody(t, mark, tc.upstreamPath), tc.path+": only the identifier changes")
		}
	})

	t.Run("without the setting the client's identifier is handled as before", func(t *testing.T) {
		mark := upstream.mark()
		recorder := post("/v1/chat/completions", `{"model":"mod-sid-off","safety_identifier":"evil","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.NotContains(t, lastBody(t, mark, "/v1/chat/completions"), "safety_identifier")
		mark = upstream.mark()
		recorder = post("/v1/chat/completions", `{"model":"mod-sid-off-pass","safety_identifier":"evil","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		assert.Contains(t, lastBody(t, mark, "/v1/chat/completions"), `"safety_identifier":"evil"`)
	})

	for _, channelType := range []int{constant.ChannelTypeAzure, constant.ChannelTypeCustom, constant.ChannelTypeAnthropic, constant.ChannelTypeCodex} {
		t.Run(fmt.Sprintf("channel type %d ignores both settings", channelType), func(t *testing.T) {
			mark := upstream.mark()
			post("/v1/chat/completions", fmt.Sprintf(`{"model":"mod-type-%d","safety_identifier":"evil","messages":[{"role":"user","content":"%s"}]}`, channelType, unique("MOD-FLAG-SEXUAL other type")))
			assert.Empty(t, upstream.since(mark, "/v1/moderations"))
			for _, call := range upstream.since(mark, "") {
				assert.NotContains(t, call.Body, gatewayIdentifier)
				if channelType == constant.ChannelTypeAzure || channelType == constant.ChannelTypeCustom {
					assert.NotContains(t, call.Body, "evil", "stripped as before")
				}
			}
			if channelType == constant.ChannelTypeAzure || channelType == constant.ChannelTypeCustom {
				assert.NotEmpty(t, upstream.since(mark, ""), "the request was forwarded")
			}
		})
	}

	t.Run("a Sora task on a moderated OpenAI channel is checked before submission", func(t *testing.T) {
		var tasks int64
		countTasks := func() int64 {
			require.NoError(t, model.DB.Model(&model.Task{}).Count(&tasks).Error)
			return tasks
		}
		before, tasksBefore := quota(t), countTasks()
		for _, tc := range []struct {
			model, prompt, code string
			status              int
		}{
			{"sora-2", unique("MOD-FLAG-SEXUAL video"), "content_moderation_flagged", http.StatusBadRequest},
			{"sora-2-pro", unique("a quiet harbour at dawn"), "content_moderation_unavailable", http.StatusServiceUnavailable},
		} {
			mark := upstream.mark()
			recorder := post("/v1/videos", `{"model":"`+tc.model+`","prompt":"`+tc.prompt+`","seconds":"4","size":"720x1280"}`)
			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			var answer struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
			assert.Equal(t, tc.code, answer.Code)
			assert.True(t, strings.HasSuffix(answer.Message, " (request id: "+requestID(recorder)+")"), answer.Message)
			assert.Empty(t, upstream.since(mark, "/v1/videos"))
			_, other := rejectedRow(t, recorder)
			assertNoRetry(t, other)
		}
		assert.Equal(t, tasksBefore, countTasks(), "no task row")
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 && quota(t) == before }, 5*time.Second, 10*time.Millisecond, "refunded")

		mark := upstream.mark()
		recorder := post("/v1/videos", `{"model":"sora-2","prompt":"`+unique("a quiet harbour at dawn")+`","seconds":"4","size":"720x1280"}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "/v1/videos")
		require.Len(t, calls, 1)
		assert.Equal(t, "Bearer "+soraChannel.Key, calls[0].Authorization)
		assert.Equal(t, tasksBefore+1, countTasks())
	})

	t.Run("a key-level moderation failure on a Sora task is the channel's error", func(t *testing.T) {
		mark := upstream.mark()
		recorder := post("/v1/videos", `{"model":"sora-2-key","prompt":"`+unique("a quiet harbour at dawn")+`","seconds":"4","size":"720x1280"}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		calls := upstream.since(mark, "/v1/videos")
		require.Len(t, calls, 1)
		assert.Equal(t, "Bearer sk-ok-sora-key-backup", calls[0].Authorization, "submitted on the next channel")
		rows := rowsOf(t, requestID(recorder))
		assert.Empty(t, rowsOfType(rows, model.LogTypeModeration))
		errorRows := rowsOfType(rows, model.LogTypeError)
		require.Len(t, errorRows, 1)
		keyFailureRow(t, errorRows[0], soraKey.Id, "http_403", http.StatusForbidden)
		assert.Eventually(t, func() bool {
			stored, err := model.GetChannelById(soraKey.Id, true)
			return err == nil && stored.Status == common.ChannelStatusAutoDisabled
		}, 5*time.Second, 10*time.Millisecond)

		// Without auto-disable the dead key stays enabled, so the first
		// attempt and both retries land on it.
		common.AutomaticDisableChannelEnabled = false
		t.Cleanup(func() { common.AutomaticDisableChannelEnabled = true })
		before := quota(t)
		mark = upstream.mark()
		recorder = post("/v1/videos", `{"model":"sora-2-dead","prompt":"`+unique("a quiet harbour at dusk")+`","seconds":"4","size":"720x1280"}`)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
		var answer struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
		assert.Equal(t, "content_moderation_unavailable", answer.Code)
		assert.Equal(t, "Content moderation is unavailable; the request was not sent (request id: "+requestID(recorder)+")", answer.Message)
		assert.Empty(t, upstream.since(mark, "/v1/videos"))
		rejected := rowsOfType(rowsOf(t, requestID(recorder)), model.LogTypeModeration)
		require.Len(t, rejected, 1)
		attempts, _ := auditOf(t, otherOf(t, rejected[0]))["key_failures"].([]any)
		require.Len(t, attempts, 3, "the first attempt and two retries")
		for i, attempt := range attempts {
			assert.Equal(t, "http_429_quota", attempt.(map[string]any)["class"])
			assert.Equal(t, float64(i), attempt.(map[string]any)["retry_index"], "each attempt has its own retry index")
			assert.Equal(t, float64(i+1), attempt.(map[string]any)["attempt"], "and its own place in the retry chain")
		}
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 && quota(t) == before }, 5*time.Second, 10*time.Millisecond, "refunded")
	})
}

// A task submission retried on another channel is moderated with the prompt
// that attempt sends. Each attempt starts again from the body the request's
// ingress left, and the request plugin instances bound to the attempt's
// channel may change its prompt, so the first attempt's check cannot stand
// for the retry: a prompt the retried channel's instance makes flagged, or a
// flagged one the first channel's instance had cleaned, is rejected before
// it reaches the retried channel.
func TestTaskRetryModeratesThePromptOfTheAttempt(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}, &model.Task{}))
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	logConsume, batchUpdate, retryTimes := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes
	savedPrices := ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = logConsume, batchUpdate, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = true, false, 1
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))
	registerRelayPlugin(t, `export const meta = {apiVersion: 1, key: "rp-task-inject", name: "Inject", version: "1.0.0", author: {name: "Test"}};
export function ingress(ctx, req) {
  return {action: "continue", effects: [{type: "json.patch", ops: [{op: "replace", path: "/prompt", value: "Forbidden-Word-X video"}]}]};
}`)
	registerRelayPlugin(t, `export const meta = {apiVersion: 1, key: "rp-task-clean", name: "Clean", version: "1.0.0", author: {name: "Test"}};
export function ingress(ctx, req) {
  return {action: "continue", effects: [{type: "json.patch", ops: [{op: "replace", path: "/prompt", value: "a clean harbour"}]}]};
}`)
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: `[
		{"id":"inject","name":"Inject","plugin":"rp-task-inject","enabled":true,"config":{}},
		{"id":"clean","name":"Clean","plugin":"rp-task-clean","enabled":true,"config":{}}
	]`}))

	// The first channel's upstream fails every video submission that its
	// moderation passed, so the request is retried on the second channel.
	upstream := &moderationUpstream{}
	var broken atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/videos" && r.Header.Get("Authorization") == "Bearer sk-video-broken" {
			_, _ = io.ReadAll(r.Body)
			broken.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"video upstream broke","type":"server_error"}}`)
			return
		}
		upstream.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	user := model.User{Id: 6600000 + int(relayRouterTestUsers.Add(1)), Username: "mod-task-retry", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "modtaskretrykey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	const moderated = `{"moderation_enabled":true,"moderation_rules":[{"type":"keyword","pattern":"Forbidden-Word-X"}]}`
	prices := map[string]float64{}
	create := func(modelName, key, setting string, priority int64) {
		channel := model.Channel{Name: "mod-" + key, Key: key, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: modelName,
			BaseURL: common.GetPointer(server.URL), OtherSettings: moderated, Setting: common.GetPointer(setting), Priority: &priority, AutoBan: common.GetPointer(0)}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: channel.Priority}).Error)
		prices[modelName] = 0.01
	}
	create("mod-video-inject", "sk-video-broken", "", 10)
	create("mod-video-inject", "sk-video-inject", `{"request_plugins":["inject"]}`, 0)
	create("mod-video-clean", "sk-video-broken", `{"request_plugins":["clean"]}`, 10)
	create("mod-video-clean", "sk-video-plain", "", 0)
	priceJSON, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(priceJSON)))
	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	SetVideoRouter(engine)
	SetTaskPluginProtocolRouter(engine)

	for _, tc := range []struct {
		name, model, prompt, code string
		status                    int
	}{
		{name: "the retried channel's instance makes the prompt flagged", model: "mod-video-inject", prompt: "a quiet harbour at dawn", status: http.StatusBadRequest, code: "content_moderation_flagged"},
		{name: "the first channel's instance had cleaned a flagged prompt", model: "mod-video-clean", prompt: "Forbidden-Word-X harbour", status: http.StatusBadRequest, code: "content_moderation_flagged"},
		{name: "a clean prompt is submitted on the retried channel", model: "mod-video-clean", prompt: "a quiet harbour at dusk", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mark, failed := upstream.mark(), broken.Load()
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(`{"model":"`+tc.model+`","prompt":"`+tc.prompt+`","seconds":"4","size":"720x1280"}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer modtaskretrykey")
			engine.ServeHTTP(recorder, request)

			require.Equal(t, tc.status, recorder.Code, recorder.Body.String())
			assert.Equal(t, failed+1, broken.Load(), "the first channel was tried")
			submitted := upstream.since(mark, "/v1/videos")
			if tc.code == "" {
				require.Len(t, submitted, 1)
				assert.Equal(t, "Bearer sk-video-plain", submitted[0].Authorization)
				var sent struct {
					Prompt string `json:"prompt"`
				}
				require.NoError(t, common.UnmarshalJsonStr(submitted[0].Body, &sent))
				assert.Equal(t, tc.prompt, sent.Prompt, "the retry sends the client's prompt again")
				return
			}
			var answer struct {
				Code string `json:"code"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
			assert.Equal(t, tc.code, answer.Code)
			assert.Empty(t, submitted, "nothing reaches the retried channel")
		})
	}
}

// A Gemini answer without candidates fails its attempt, and the relay retries
// the request on the next channel. The reject reason noted for that answer
// belongs to the failed attempt; the next channel's consume log row showed it
// as its own.
func TestGeminiEmptyCandidatesRejectReasonStaysWithItsAttempt(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate := common.LogConsumeEnabled, common.BatchUpdateEnabled
	errorLog, retryTimes := constant.ErrorLogEnabled, common.RetryTimes
	savedPrices := ratio_setting.ModelPrice2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		// Refunds finish on gopool workers.
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled = logConsume, batchUpdate
		constant.ErrorLogEnabled, common.RetryTimes = errorLog, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled = true, false
	constant.ErrorLogEnabled, common.RetryTimes = true, 1
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false"}))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"gemini-retry":0.01}`))

	answering := func(body string) string {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(upstream.Close)
		return upstream.URL
	}
	user := model.User{Id: 6700000 + int(relayRouterTestUsers.Add(1)), Username: "gec-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "gectestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	var empty, served model.Channel
	for _, upstream := range []struct {
		channel  *model.Channel
		name     string
		baseURL  string
		priority int64
	}{
		{&empty, "gec-empty", answering(`{"candidates":[],"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":40,"totalTokenCount":50}}`), 10},
		{&served, "gec-served", answering(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`), 0},
	} {
		autoBan := 0
		*upstream.channel = model.Channel{Name: upstream.name, Key: "AIzaSy-" + upstream.name, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeGemini, Group: "default", Models: "gemini-retry", BaseURL: &upstream.baseURL, Priority: &upstream.priority, AutoBan: &autoBan}
		require.NoError(t, model.DB.Create(upstream.channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: upstream.channel.Id, Model: "gemini-retry", Group: "default", Enabled: true, Priority: &upstream.priority}).Error)
	}

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	for _, tc := range []struct{ name, path, body string }{
		{"chat", "/v1/chat/completions", `{"model":"gemini-retry","messages":[{"role":"user","content":"hi"}]}`},
		{"claude", "/v1/messages", `{"model":"gemini-retry","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer gectestkey")
			engine.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "hello")

			var rows []model.Log
			require.NoError(t, model.LOG_DB.Where("request_id = ?", recorder.Header().Get(common.RequestIdKey)).Order("id").Find(&rows).Error)
			require.Len(t, rows, 2)
			assert.Equal(t, model.LogTypeError, rows[0].Type)
			assert.Equal(t, empty.Id, rows[0].ChannelId)
			assert.Equal(t, model.LogTypeConsume, rows[1].Type)
			assert.Equal(t, served.Id, rows[1].ChannelId)
			other, err := common.StrToMap(rows[1].Other)
			require.NoError(t, err)
			adminInfo, ok := other["admin_info"].(map[string]any)
			require.True(t, ok)
			assert.NotContains(t, adminInfo, "reject_reason", "the next channel answered with candidates")
		})
	}
}

// A channel that rebuilds an upstream image answer, and a chat Imagen answers
// with images, are settled on the images delivered, per call or by an
// image_count expression: fewer images than requested cost less, and an answer
// without one is an error whose reservation is refunded. A token price does not
// depend on the count.
func TestRebuiltImageAnswersAreBilledByDeliveredImages(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.SubscriptionPlan{}, &model.UserSubscription{}, &model.SubscriptionPreConsumeRecord{}))
	require.NoError(t, i18n.Init())
	service.InitHttpClient()
	logConsume, batchUpdate, retryTimes, quotaRemind := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.QuotaRemindEnabled
	streamingTimeout, maxDownload := constant.StreamingTimeout, constant.MaxFileDownloadMB
	retryCodes := operation_setting.AutomaticRetryStatusCodesToString()
	fetchSetting := *system_setting.GetFetchSetting()
	savedPrices, savedRatios := ratio_setting.ModelPrice2JSONString(), ratio_setting.ModelRatio2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	t.Cleanup(func() {
		// Refunds finish on gopool workers.
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.QuotaRemindEnabled = logConsume, batchUpdate, retryTimes, quotaRemind
		constant.StreamingTimeout, constant.MaxFileDownloadMB = streamingTimeout, maxDownload
		require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString(retryCodes))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
		*system_setting.GetFetchSetting() = fetchSetting
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.QuotaRemindEnabled = true, false, 1, false
	constant.StreamingTimeout, constant.MaxFileDownloadMB = 30, 20
	// A site may retry 400s: a filtered prompt is not sent again even there.
	require.NoError(t, operation_setting.AutomaticRetryStatusCodesFromString("400-599"))
	// Zhipu's images are downloaded, here from the test's own server.
	system_setting.GetFetchSetting().AllowPrivateIp = true
	system_setting.GetFetchSetting().AllowedPorts = []string{"1-65535"}

	// Every upstream answers with the case's answer; {server} is its address.
	var mu sync.Mutex
	var answer string
	var bodies []string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/image.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, "png")
		case "/missing.png":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"retried","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
		default:
			bodies = append(bodies, string(body))
			w.Header().Set("Content-Type", "application/json")
			if answer == "" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}`)
				return
			}
			_, _ = io.WriteString(w, strings.ReplaceAll(answer, "{server}", server.URL))
		}
	}))
	t.Cleanup(server.Close)

	user := model.User{Id: 6800000 + int(relayRouterTestUsers.Add(1)), Username: "rebuilt-images", Status: common.UserStatusEnabled, Group: "default", Quota: 1_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "rebuiltimageskey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	// Each channel serves the models <name>-fixed, <name>-expr and
	// <name>-token, priced at $0.02 per image, the same as an image_count
	// expression, and one quota per token.
	prices, ratios, modes, exprs := map[string]float64{}, map[string]float64{}, map[string]string{}, map[string]string{}
	addChannel := func(name string, channelType int, upstreamModel string, priority int64, change func(*model.Channel)) {
		mapping, models := map[string]string{}, []string{}
		for _, pricing := range []string{"fixed", "expr", "token"} {
			modelName := name + "-" + pricing
			mapping[modelName] = upstreamModel
			models = append(models, modelName)
			switch pricing {
			case "fixed":
				prices[modelName] = 0.02
			case "expr":
				modes[modelName] = billing_setting.BillingModeTieredExpr
				exprs[modelName] = `tier("image", fixed(0.02)) * image_count`
			case "token":
				ratios[modelName] = 1
			}
		}
		encoded, err := common.Marshal(mapping)
		require.NoError(t, err)
		channel := model.Channel{Name: name, Key: "key|secret", Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: strings.Join(models, ","),
			ModelMapping: common.GetPointer(string(encoded)), BaseURL: &server.URL, Priority: &priority, AutoBan: common.GetPointer(0)}
		if change != nil {
			change(&channel)
		}
		require.NoError(t, model.DB.Create(&channel).Error)
		for _, modelName := range models {
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: &priority}).Error)
		}
	}
	vertex := func(channel *model.Channel) {
		channel.Other, channel.OtherSettings = "global", `{"vertex_key_type":"api_key"}`
	}
	addChannel("gemini", constant.ChannelTypeGemini, "imagen-4.0-generate-001", 0, nil)
	addChannel("jimeng", constant.ChannelTypeJimeng, "jimeng_high_aes_general_v21_L", 0, nil)
	addChannel("zhipu", constant.ChannelTypeZhipu_v4, "cogview-4", 0, nil)
	addChannel("minimax", constant.ChannelTypeMiniMax, "image-01", 0, nil)
	addChannel("replicate", constant.ChannelTypeReplicate, "flux", 0, nil)
	addChannel("vertex", constant.ChannelTypeVertexAi, "imagen-4.0-generate-001", 0, vertex)
	addChannel("vertex-override", constant.ChannelTypeVertexAi, "imagen-4.0-generate-001", 0, func(channel *model.Channel) {
		vertex(channel)
		channel.ParamOverride = common.GetPointer(`{"operations":[{"path":"parameters.sampleCount","mode":"set","value":3}]}`)
	})
	addChannel("vertex-pass", constant.ChannelTypeVertexAi, "imagen-4.0-generate-001", 0, func(channel *model.Channel) {
		vertex(channel)
		channel.Setting = common.GetPointer(`{"pass_through_body_enabled":true}`)
	})
	addChannel("retried", constant.ChannelTypeVertexAi, "imagen-4.0-generate-001", 10, vertex)
	addChannel("retried", constant.ChannelTypeOpenAI, "gpt-chat", 0, nil)
	encode := func(value any) string {
		encoded, err := common.Marshal(value)
		require.NoError(t, err)
		return string(encoded)
	}
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(encode(prices)))
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(encode(ratios)))
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": encode(modes),
		"billing_setting.billing_expr": encode(exprs),
		"perf_metrics_setting.enabled": "false",
	}))

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	// /v1/images/generations is a host protocol route.
	SetTaskPluginProtocolRouter(engine)

	const (
		images = "/v1/images/generations"
		chat   = "/v1/chat/completions"
		edits  = "/v1/images/edits"

		oneOfFour   = `{"predictions":[{"mimeType":"image/png","bytesBase64Encoded":"AAAA"},{"raiFilteredReason":"violates the policy"},{"raiFilteredReason":"violates the policy"},{"raiFilteredReason":"violates the policy"}]}`
		allFiltered = `{"predictions":[{"raiFilteredReason":"violates the policy"},{"raiFilteredReason":"violates the policy"}]}`
		four        = `{"predictions":[{"bytesBase64Encoded":"AAAA"},{"bytesBase64Encoded":"AAAB"},{"bytesBase64Encoded":"AAAC"},{"bytesBase64Encoded":"AAAD"}]}`
		fourImages  = `"data":[{"url":"","b64_json":"AAAA","revised_prompt":""},{"url":"","b64_json":"AAAB","revised_prompt":""},{"url":"","b64_json":"AAAC","revised_prompt":""},{"url":"","b64_json":"AAAD","revised_prompt":""}]`
		jimengOne   = `{"code":10000,"message":"Success","data":{"binary_data_base64":["AAAA"],"image_urls":["https://jimeng.example/1.png"]}}`
		filtered    = `"message":"request blocked by Gemini API: violates the policy`
		noImages    = `"message":"no images generated`
	)
	for _, tc := range []struct {
		name string
		// model is the channel; the case runs under each of pricings, by
		// default "fixed" and "expr".
		model    string
		pricings []string
		path     string
		// request holds the members after model.
		request string
		answer  string
		quota   int
		status  int
		// contains is part of the client's answer.
		contains string
		charged  int
		// count is the image count of the consume log, 0 for none.
		count int
		// unsent: nothing reaches the image upstream.
		unsent bool
	}{
		{name: "imagen filters three of four", model: "gemini", path: images, request: `"prompt":"p","n":4`, answer: oneOfFour, charged: 10_000, count: 1},
		{name: "imagen filters three of four", model: "gemini", pricings: []string{"token"}, path: images, request: `"prompt":"p","n":4`, answer: oneOfFour, charged: 258, count: 1},
		{name: "imagen prediction without a payload", model: "gemini", path: images, request: `"prompt":"p","n":2`, answer: `{"predictions":[{"bytesBase64Encoded":"AAAA"},{"mimeType":"image/png"}]}`, charged: 10_000, count: 1},
		{name: "imagen filters every image", model: "gemini", path: images, request: `"prompt":"p","n":2`, answer: allFiltered, status: http.StatusBadRequest, contains: filtered},
		{name: "imagen answers without a payload", model: "gemini", path: images, request: `"prompt":"p","n":2`, answer: `{"predictions":[{"mimeType":"image/png"}]}`, status: http.StatusInternalServerError, contains: noImages},
		{name: "jimeng delivers one of four", model: "jimeng", path: images, request: `"prompt":"p","n":4`, answer: `{"code":10000,"data":{"image_urls":["https://jimeng.example/1.png"]}}`, charged: 10_000, count: 1},
		{name: "jimeng delivers one image as base64 and as a URL", model: "jimeng", path: images, request: `"prompt":"p","n":4`, answer: `{"code":10000,"data":{"binary_data_base64":["AAAA"],"image_urls":["https://jimeng.example/1.png"]}}`, charged: 10_000, count: 1},
		{name: "jimeng delivers nothing", model: "jimeng", path: images, request: `"prompt":"p"`, answer: `{"code":10000,"data":{"binary_data_base64":[""],"image_urls":[]}}`, status: http.StatusInternalServerError, contains: noImages},
		// An edit is answered with Jimeng's own JSON, which is never a stream.
		{name: "jimeng edit asked to stream", model: "jimeng", path: edits, request: `"prompt":"p","image":"https://client.example/0.png","n":4,"stream":true`, answer: jimengOne, contains: jimengOne, charged: 10_000, count: 1},
		{name: "jimeng edit delivers one of four", model: "jimeng", path: edits, request: `"prompt":"p","image":"https://client.example/0.png","n":4`, answer: jimengOne, contains: jimengOne, charged: 10_000, count: 1},
		{name: "jimeng edit delivers two for one", model: "jimeng", path: edits, request: `"prompt":"p","image":"https://client.example/0.png"`, answer: `{"code":10000,"data":{"binary_data_base64":["AAAA","AAAB"]}}`, contains: `{"code":10000,"data":{"binary_data_base64":["AAAA","AAAB"]}}`, charged: 20_000, count: 2},
		{name: "zhipu loses one of two downloads", model: "zhipu", path: images, request: `"prompt":"p","n":2`, answer: `{"created":1,"data":[{"url":"{server}/image.png"},{"url":"{server}/missing.png"}]}`, contains: `{"created":1,"data":[{"b64_json":"cG5n"}]}`, charged: 10_000, count: 1},
		{name: "zhipu loses its only download", model: "zhipu", path: images, request: `"prompt":"p"`, answer: `{"created":1,"data":[{"url":"{server}/missing.png"}]}`, status: http.StatusInternalServerError, contains: noImages},
		{name: "zhipu names no URL", model: "zhipu", path: images, request: `"prompt":"p"`, answer: `{"created":1,"data":[{}]}`, status: http.StatusInternalServerError, contains: noImages},
		{name: "minimax delivers one of four", model: "minimax", path: images, request: `"prompt":"p","n":4`, answer: `{"data":{"image_urls":["https://minimax.example/1.png"]},"base_resp":{"status_code":0}}`, charged: 10_000, count: 1},
		{name: "minimax delivers nothing", model: "minimax", path: images, request: `"prompt":"p","n":4`, answer: `{"data":{"image_urls":[]},"metadata":{"failed_count":"4"},"base_resp":{"status_code":0}}`, status: http.StatusInternalServerError, contains: noImages},
		{name: "replicate delivers one of four", model: "replicate", path: images, request: `"prompt":"p","n":4`, answer: `{"status":"succeeded","output":"https://replicate.example/1.png"}`, charged: 10_000, count: 1},

		{name: "imagen chat", model: "vertex", path: chat, request: `"n":4`, answer: four, contains: fourImages, charged: 40_000, count: 4},
		{name: "imagen chat", model: "vertex", pricings: []string{"token"}, path: chat, request: `"n":4`, answer: four, contains: fourImages, charged: 4 * 258, count: 4},
		{name: "imagen chat filters three of four", model: "vertex", path: chat, request: `"extra_body":{"n":4}`, answer: oneOfFour, charged: 10_000, count: 1},
		{name: "imagen chat filters every image", model: "vertex", path: chat, request: `"n":4`, answer: allFiltered, status: http.StatusBadRequest, contains: filtered},
		{name: "imagen chat without a count", model: "vertex", path: chat, request: `"user":"u"`, answer: `{"predictions":[{"bytesBase64Encoded":"AAAA"}]}`, charged: 10_000, count: 1},
		{name: "imagen chat out of range", model: "vertex", path: chat, request: `"n":129`, status: http.StatusBadRequest, unsent: true},
		{name: "imagen chat out of range in extra_body", model: "vertex", path: chat, request: `"extra_body":{"n":129}`, status: http.StatusBadRequest, unsent: true},
		{name: "imagen chat beyond every integer", model: "vertex", path: chat, request: `"extra_body":{"n":1e30}`, status: http.StatusBadRequest, unsent: true},
		{name: "imagen chat below one image", model: "vertex", path: chat, request: `"extra_body":{"n":0.5}`, status: http.StatusBadRequest, unsent: true},
		{name: "imagen chat the wallet cannot pay", model: "vertex", path: chat, request: `"n":4`, quota: 25_000, status: http.StatusForbidden, unsent: true},
		{name: "imagen chat with an overridden count the wallet cannot pay", model: "vertex-override", path: chat, request: `"n":1`, quota: 25_000, status: http.StatusForbidden, unsent: true},
		{name: "imagen chat passed through", model: "vertex-pass", path: chat, request: `"instances":[{"prompt":"p"}],"parameters":{"sampleCount":4}`, answer: four, contains: fourImages, charged: 40_000, count: 4},
		{name: "imagen chat passed through out of range", model: "vertex-pass", path: chat, request: `"instances":[{"prompt":"p"}],"parameters":{"sampleCount":129}`, status: http.StatusBadRequest, unsent: true},
		{name: "imagen chat retried on a chat channel", model: "retried", path: chat, request: `"n":4`, contains: `"content":"done"`, charged: 10_000},
		// Imagen has no stream: a client that asks for one gets the images
		// it pays for in the same answer.
		{name: "imagen chat asked to stream", model: "vertex", path: chat, request: `"n":4,"stream":true`, answer: four, contains: fourImages, charged: 40_000, count: 4},
		{name: "vertex images asked to stream", model: "vertex", path: images, request: `"prompt":"p","n":4,"stream":true`, answer: four, contains: fourImages, charged: 40_000, count: 4},
	} {
		if tc.pricings == nil {
			tc.pricings = []string{"fixed", "expr"}
		}
		for _, pricing := range tc.pricings {
			t.Run(tc.name+"/"+pricing, func(t *testing.T) {
				quota := cmp.Or(tc.quota, 1_000_000)
				require.NoError(t, model.DB.Model(&user).Update("quota", quota).Error)
				mu.Lock()
				answer, bodies = tc.answer, nil
				mu.Unlock()
				body := `{"model":"` + tc.model + "-" + pricing + `",` + tc.request + `}`
				if tc.path == chat {
					body = `{"model":"` + tc.model + "-" + pricing + `","messages":[{"role":"user","content":"a cat"}],` + tc.request + `}`
				}
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer rebuiltimageskey")
				engine.ServeHTTP(recorder, request)

				assert.Equal(t, cmp.Or(tc.status, http.StatusOK), recorder.Code, recorder.Body.String())
				assert.Contains(t, recorder.Body.String(), tc.contains)
				mu.Lock()
				sent := len(bodies)
				mu.Unlock()
				if tc.unsent {
					assert.Zero(t, sent)
				} else {
					assert.Equal(t, 1, sent, "the image upstream is asked once")
				}
				require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
				left, err := model.GetUserQuota(user.Id, true)
				require.NoError(t, err)
				assert.Equal(t, tc.charged, quota-left)

				var rows []model.Log
				require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", recorder.Header().Get(common.RequestIdKey), model.LogTypeConsume).Find(&rows).Error)
				if tc.charged == 0 {
					assert.Empty(t, rows)
					return
				}
				require.Len(t, rows, 1)
				assert.Equal(t, tc.charged, rows[0].Quota)
				if tc.count == 0 {
					assert.NotContains(t, rows[0].Content, "Image count")
				} else {
					assert.Contains(t, rows[0].Content, fmt.Sprintf("Image count %d", tc.count))
				}
			})
		}
	}

	// A chat reserves one image before a channel is chosen, and the others when
	// Imagen is to generate them. What the subscription cannot cover then is the
	// wallet's, when the plan lets it be.
	for _, tc := range []struct {
		name       string
		model      string // "vertex" when empty
		left       int64  // of the subscription
		wallet     int
		strict     bool // the plan does not allow the wallet
		preference string
		answer     string
		status     int

		fromSubscription int64
		fromWallet       int
		unsent           bool
	}{
		{name: "the subscription covers them", left: 100_000, wallet: 1_000_000, answer: four, fromSubscription: 40_000},
		{name: "the wallet covers the rest", left: 25_000, wallet: 1_000_000, answer: four, fromSubscription: 25_000, fromWallet: 15_000},
		{name: "the wallet covers exactly the rest", left: 25_000, wallet: 15_000, answer: four, fromSubscription: 25_000, fromWallet: 15_000},
		{name: "one image delivered", left: 25_000, wallet: 1_000_000, answer: oneOfFour, fromSubscription: 10_000},
		{name: "no image delivered", left: 25_000, wallet: 1_000_000, answer: allFiltered, status: http.StatusBadRequest},
		{name: "retried on a chat channel", model: "retried", left: 25_000, wallet: 1_000_000, fromSubscription: 10_000},
		{name: "the wallet cannot cover the rest", left: 25_000, wallet: 14_999, status: http.StatusForbidden, unsent: true},
		{name: "the plan does not allow the wallet", left: 25_000, wallet: 1_000_000, strict: true, status: http.StatusForbidden, unsent: true},
		{name: "the user does not allow the wallet", left: 25_000, wallet: 1_000_000, preference: "subscription_only", status: http.StatusForbidden, unsent: true},
	} {
		for _, pricing := range []string{"fixed", "expr"} {
			t.Run("imagen chat, "+tc.name+"/"+pricing, func(t *testing.T) {
				require.NoError(t, model.DB.Model(&user).Updates(map[string]any{"quota": tc.wallet, "setting": encode(dto.UserSetting{BillingPreference: tc.preference})}).Error)
				plan := &model.SubscriptionPlan{Title: "Images", DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, TotalAmount: tc.left, AllowWalletOverflow: common.GetPointer(!tc.strict)}
				require.NoError(t, model.DB.Create(plan).Error)
				model.InvalidateSubscriptionPlanCache(plan.Id)
				_, err := model.AdminBindSubscription(user.Id, plan.Id, "")
				require.NoError(t, err)
				var subscription model.UserSubscription
				require.NoError(t, model.DB.Where("user_id = ?", user.Id).Take(&subscription).Error)
				t.Cleanup(func() {
					_, err := model.AdminDeleteUserSubscription(subscription.Id)
					require.NoError(t, err)
				})
				mu.Lock()
				answer, bodies = tc.answer, nil
				mu.Unlock()
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, chat, strings.NewReader(`{"model":"`+cmp.Or(tc.model, "vertex")+"-"+pricing+`","messages":[{"role":"user","content":"a cat"}],"n":4}`))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer rebuiltimageskey")
				engine.ServeHTTP(recorder, request)
				assert.Equal(t, cmp.Or(tc.status, http.StatusOK), recorder.Code, recorder.Body.String())
				mu.Lock()
				assert.Equal(t, tc.unsent, len(bodies) == 0)
				mu.Unlock()

				require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
				left, err := model.GetUserQuota(user.Id, true)
				require.NoError(t, err)
				assert.Equal(t, tc.fromWallet, tc.wallet-left)
				require.NoError(t, model.DB.Take(&subscription, subscription.Id).Error)
				assert.Equal(t, tc.fromSubscription, subscription.AmountUsed)
				var rows []model.Log
				require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", recorder.Header().Get(common.RequestIdKey), model.LogTypeConsume).Find(&rows).Error)
				if tc.status != 0 {
					assert.Empty(t, rows)
					return
				}
				require.Len(t, rows, 1)
				var paid struct {
					Subscription int64 `json:"subscription_consumed"`
					Wallet       int   `json:"wallet_quota_deducted"`
				}
				require.NoError(t, common.UnmarshalJsonStr(rows[0].Other, &paid))
				assert.Equal(t, tc.fromSubscription+int64(tc.fromWallet), int64(rows[0].Quota))
				assert.Equal(t, tc.fromSubscription, paid.Subscription)
				assert.Equal(t, tc.fromWallet, paid.Wallet)
			})
		}
	}
}

// The consume log says which request of a tool chain a row is, for every
// channel type whose answers can ask the client to run a tool, streamed or
// not, and holds nothing of the tool, its arguments or its result. A request
// the client sent by itself is named by its kind instead, and nothing of its
// prompt is stored either.
func TestConsumeLogShowsToolUse(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate, streamingTimeout := common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout
	savedPrices := ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout = logConsume, batchUpdate, streamingTimeout
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout = true, false, 30

	const (
		toolName = "private_tool"
		args     = `{\"path\":\"private_argument\"}`
	)
	call := `{"index":%d,"id":"call_%d","type":"function","function":{"name":"` + toolName + `","arguments":"` + args + `"}}`
	calls := fmt.Sprintf(call, 0, 0) + "," + fmt.Sprintf(call, 1, 1)
	chat := `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` + calls + `]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	chatStream := `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[` + calls + `]},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\ndata: [DONE]\n\n"
	toolUse := `{"type":"tool_use","id":"toolu_%d","name":"` + toolName + `","input":{"path":"private_argument"}}`
	claude := `{"id":"m","type":"message","role":"assistant","model":"m","content":[` + fmt.Sprintf(toolUse, 0) + "," + fmt.Sprintf(toolUse, 1) + `],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":1}}`
	claudeStream := `data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}` + "\n\n" +
		`data: {"type":"content_block_start","index":0,"content_block":` + fmt.Sprintf(toolUse, 0) + "}\n\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
		`data: {"type":"content_block_start","index":1,"content_block":` + fmt.Sprintf(toolUse, 1) + "}\n\n" + `data: {"type":"content_block_stop","index":1}` + "\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n"
	functionCall := `{"functionCall":{"name":"` + toolName + `","args":{"path":"private_argument"}}}`
	gemini := `{"candidates":[{"content":{"role":"model","parts":[` + functionCall + "," + functionCall + `]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`
	ollama := `{"model":"m","created_at":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"` + toolName + `","arguments":{"path":"private_argument"}}},{"function":{"name":"` + toolName + `","arguments":{"path":"private_argument"}}}]},"done":true,"done_reason":"stop","prompt_eval_count":3,"eval_count":1}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Stream bool `json:"stream"`
		}
		_ = common.Unmarshal(body, &request)
		reply, contentType := "", "application/json"
		if request.Stream || strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			contentType = "text/event-stream"
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions") && request.Stream:
			reply = chatStream
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			reply = chat
		case r.URL.Path == "/v1/messages" && request.Stream:
			reply = claudeStream
		case r.URL.Path == "/v1/messages":
			reply = claude
		case strings.HasSuffix(r.URL.Path, ":generateContent"):
			reply = gemini
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			reply = "data: " + gemini + "\n\n"
		case r.URL.Path == "/api/chat":
			reply = ollama + "\n"
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(upstream.Close)

	user := model.User{Id: 6800000 + int(relayRouterTestUsers.Add(1)), Username: "tool-use-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "toolusetestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	prices := map[string]float64{}
	channels := map[string]int{
		"tool-openai": constant.ChannelTypeOpenAI, "tool-claude": constant.ChannelTypeAnthropic, "tool-gemini": constant.ChannelTypeGemini,
		"tool-xai": constant.ChannelTypeXai, "tool-cloudflare": constant.ChannelCloudflare, "tool-ollama": constant.ChannelTypeOllama,
	}
	for name, channelType := range channels {
		prices[name] = 0.01
		priority := int64(0)
		channel := model.Channel{Name: name, Key: "sk-" + name, Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: name, BaseURL: &upstream.URL, Priority: &priority, Other: "account"}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true, Priority: &priority}).Error)
	}
	encodedPrices, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(encodedPrices)))

	chatHistory := `"messages":[{"role":"user","content":"q"},{"role":"assistant","tool_calls":[` + calls + `]},{"role":"tool","tool_call_id":"call_0","content":"private_result"},{"role":"tool","tool_call_id":"call_1","content":"private_result"}]`
	claudeHistory := `"max_tokens":16,"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[` + fmt.Sprintf(toolUse, 0) + `]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_0","content":"private_result"}]}]`
	geminiHistory := `"contents":[{"role":"user","parts":[{"text":"q"}]},{"role":"model","parts":[` + functionCall + `]},{"role":"user","parts":[{"functionResponse":{"name":"` + toolName + `","response":{"r":"private_result"}}}]}]`
	responsesHistory := `"input":[{"role":"user","content":"q"},{"type":"function_call","call_id":"call_0","name":"` + toolName + `","arguments":"` + args + `"},{"type":"function_call_output","call_id":"call_0","output":"private_result"}]`

	const (
		title    = `You are a professional conversation summarizer. Generate a concise title that captures the essence of the conversation. private_rule\n- Use the language specified by the locale code: en-US`
		followUp = `Human: private_question\nAssistant: a\nPlease help me predict the three most likely questions that human would ask, and keep each question short.\nquestions:`
		summary  = `You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM that will resume the task. private_rule helping the next LLM seamlessly continue the work.`
	)
	forcedTool := `"tools":[{"type":"function","function":{"name":"` + toolName + `","parameters":{}}}],"tool_choice":"required",`
	chatTitle := forcedTool + `"messages":[{"role":"system","content":"` + title + `"},{"role":"user","content":"private_question"}]`
	claudeSummary := strings.TrimSuffix(claudeHistory, `}]}]`) + `},{"type":"text","text":"Your task is to create a detailed summary of the conversation so far, paying close attention to the user's explicit requests and your previous actions. private_rule"}]}]`
	geminiFollowUp := `"contents":[{"role":"user","parts":[{"text":"` + followUp + `"}]}]`
	responsesSummary := strings.TrimSuffix(responsesHistory, `]`) + `,{"role":"user","content":[{"type":"input_text","text":"` + summary + `"}]}]`

	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	// /v1/responses is a host protocol route.
	SetTaskPluginProtocolRouter(engine)
	for _, tc := range []struct{ name, model, path, history, want string }{
		{"title that forces a tool", "tool-openai", "/v1/chat/completions", chatTitle, `"title"`},
		{"summary after a tool chain, claude", "tool-claude", "/v1/messages", claudeSummary, `"summary"`},
		{"follow-up question, gemini", "tool-gemini", "/v1beta/models/tool-gemini:generateContent", geminiFollowUp, `"follow_up"`},
		{"summary after a tool chain, responses client", "tool-claude", "/v1/responses", responsesSummary, `"summary"`},
		{"openai chat", "tool-openai", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
		{"openai channel, claude client", "tool-openai", "/v1/messages", claudeHistory, `{"calls":2,"results":1,"step":2}`},
		{"claude", "tool-claude", "/v1/messages", claudeHistory, `{"calls":2,"results":1,"step":2}`},
		{"claude channel, chat client", "tool-claude", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
		{"claude channel, responses client", "tool-claude", "/v1/responses", responsesHistory, `{"calls":2,"results":1,"step":2}`},
		{"gemini", "tool-gemini", "/v1beta/models/tool-gemini:generateContent", geminiHistory, `{"calls":2,"results":1,"step":2}`},
		{"gemini channel, chat client", "tool-gemini", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
		{"gemini channel, responses client", "tool-gemini", "/v1/responses", responsesHistory, `{"calls":2,"results":1,"step":2}`},
		{"xai", "tool-xai", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
		{"cloudflare", "tool-cloudflare", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
		{"ollama", "tool-ollama", "/v1/chat/completions", chatHistory, `{"calls":2,"results":2,"step":2}`},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stream=%t", tc.name, stream), func(t *testing.T) {
				path, body := tc.path, fmt.Sprintf(`{"model":%q,"stream":%t,%s}`, tc.model, stream, tc.history)
				if strings.HasPrefix(path, "/v1beta/") {
					body = "{" + tc.history + "}"
					if stream {
						path = strings.Replace(path, ":generateContent", ":streamGenerateContent", 1) + "?alt=sse"
					}
				}
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer toolusetestkey")
				engine.ServeHTTP(recorder, request)
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
				require.Contains(t, recorder.Body.String(), toolName, "the client gets the call")

				var row model.Log
				require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", recorder.Header().Get(common.RequestIdKey), model.LogTypeConsume).First(&row).Error)
				other, err := common.StrToMap(row.Other)
				require.NoError(t, err)
				field, absent := "tool_use", "client_task"
				if strings.HasPrefix(tc.want, `"`) {
					field, absent = absent, field
				}
				got, err := common.Marshal(other[field])
				require.NoError(t, err)
				assert.JSONEq(t, tc.want, string(got))
				assert.NotContains(t, other, absent)
				stored, err := common.Marshal(row)
				require.NoError(t, err)
				assert.NotContains(t, string(stored), "private_", "no tool name, argument, result or prompt is stored")
			})
		}
	}
}

// panicOnMarker is the client's connection on a gateway with a bug: writing an
// answer that contains panicMarker panics.
type panicOnMarker struct{ gin.ResponseWriter }

const panicMarker = "the bug of this test"

func (w panicOnMarker) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte(panicMarker)) {
		panic("answer writer broke")
	}
	return w.ResponseWriter.Write(data)
}

// A request that ends without an answer costs nothing, also on a channel type
// that cannot take it and when the gateway itself panics. A panic after the
// settlement gives nothing back.
func TestFailedRelayGivesTheReservationBack(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate, retryTimes := common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes
	savedPrices := ratio_setting.ModelPrice2JSONString()
	// What a request gave back is written in the background.
	settled := func() bool { return gopool.WorkerCount() == 0 }
	t.Cleanup(func() {
		assert.Eventually(t, settled, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = logConsume, batchUpdate, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, common.RetryTimes = true, false, 1

	const start, price = 1_000_000, 50_000 // $2, of which the request costs $0.10; less than what is trusted without a reservation
	const answer = `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"%s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	var received atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer fails":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"upstream is down"}}`)
		case "Bearer panics":
			_, _ = fmt.Fprintf(w, answer, panicMarker)
		default:
			_, _ = fmt.Fprintf(w, answer, "hi")
		}
	}))
	t.Cleanup(upstream.Close)
	user := model.User{Id: 7000000 + int(relayRouterTestUsers.Add(1)), Username: "refunded-user", Status: common.UserStatusEnabled, Group: "default", Quota: start}
	require.NoError(t, model.DB.Create(&user).Error)
	token := model.Token{UserId: user.Id, Key: "refundedtestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: start}
	require.NoError(t, model.DB.Create(&token).Error)

	engine := gin.New()
	engine.Use(middleware.PanicRecover(), middleware.RequestId(), func(c *gin.Context) { c.Writer = panicOnMarker{c.Writer} })
	SetRelayRouter(engine)
	SetTaskPluginProtocolRouter(engine)

	// serve sends one request to the channels, the first of which has the highest
	// priority.
	type target struct {
		channelType int
		key         string
	}
	serve := func(t *testing.T, modelName, path string, targets ...target) *httptest.ResponseRecorder {
		encodedPrices, err := common.Marshal(map[string]float64{modelName: 0.1})
		require.NoError(t, err)
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(encodedPrices)))
		for i, target := range targets {
			priority := int64(len(targets) - i)
			channel := model.Channel{Name: modelName, Key: target.key, Status: common.ChannelStatusEnabled, Type: target.channelType, Group: "default", Models: modelName, BaseURL: &upstream.URL, Priority: &priority}
			require.NoError(t, model.DB.Create(&channel).Error)
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: modelName, Group: "default", Enabled: true, Priority: &priority}).Error)
		}
		require.NoError(t, model.DB.Model(&user).Updates(map[string]any{"quota": start, "used_quota": 0}).Error)
		require.NoError(t, model.DB.Model(&token).Updates(map[string]any{"remain_quota": start, "used_quota": 0}).Error)
		received.Store(0)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, modelName)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token.Key)
		engine.ServeHTTP(recorder, request)
		require.Eventually(t, settled, 5*time.Second, 5*time.Millisecond)
		return recorder
	}
	assertPaid := func(t *testing.T, want int) {
		var paidBy model.User
		require.NoError(t, model.DB.First(&paidBy, user.Id).Error)
		var paidWith model.Token
		require.NoError(t, model.DB.First(&paidWith, token.Id).Error)
		assert.Equal(t, [3]int{start - want, start - want, want}, [3]int{paidBy.Quota, paidWith.RemainQuota, paidWith.UsedQuota}, "wallet, token and what the token used")
	}

	for name, channelType := range map[string]int{
		"baidu": constant.ChannelTypeBaidu, "cloudflare": constant.ChannelCloudflare, "cohere": constant.ChannelTypeCohere, "dify": constant.ChannelTypeDify,
		"jina": constant.ChannelTypeJina, "mistral": constant.ChannelTypeMistral, "mokaai": constant.ChannelTypeMokaAI, "palm": constant.ChannelTypePaLM,
		"tencent": constant.ChannelTypeTencent, "xunfei": constant.ChannelTypeXunfei, "zhipu": constant.ChannelTypeZhipu,
	} {
		t.Run("claude request on a "+name+" channel", func(t *testing.T) {
			recorder := serve(t, "claude-on-"+name, "/v1/messages", target{channelType, "1|2|3"})
			require.Equal(t, http.StatusInternalServerError, recorder.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"type":"error","error":{"type":"new_api_error","message":"%s channel: /v1/messages endpoint not supported (request id: %s)"}}`, name, recorder.Header().Get(common.RequestIdKey)), recorder.Body.String())
			assert.Zero(t, received.Load(), "requests upstream")
			assertPaid(t, 0)
		})
	}

	const chat = "/v1/chat/completions"
	t.Run("panic in the first attempt", func(t *testing.T) {
		recorder := serve(t, "panic-first", chat, target{constant.ChannelTypeOpenAI, "panics"})
		assert.Equal(t, http.StatusInternalServerError, recorder.Code)
		assert.Contains(t, recorder.Body.String(), `"type":"new_api_panic"`)
		assert.NotContains(t, recorder.Body.String(), "answer writer broke")
		assertPaid(t, 0)
	})
	t.Run("panic in the second attempt", func(t *testing.T) {
		recorder := serve(t, "panic-second", chat, target{constant.ChannelTypeOpenAI, "fails"}, target{constant.ChannelTypeOpenAI, "panics"})
		assert.Contains(t, recorder.Body.String(), `"type":"new_api_panic"`)
		assert.NotContains(t, recorder.Body.String(), "answer writer broke")
		assert.EqualValues(t, 2, received.Load(), "requests upstream")
		assertPaid(t, 0)
	})
	t.Run("panic after the settlement", func(t *testing.T) {
		const callback = "test:broken_consume_log"
		require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:begin_transaction").Register(callback, func(tx *gorm.DB) {
			if row, ok := tx.Statement.Dest.(*model.Log); ok && row.Type == model.LogTypeConsume {
				panic("log writer broke")
			}
		}))
		defer func() { require.NoError(t, model.LOG_DB.Callback().Create().Remove(callback)) }()
		recorder := serve(t, "panic-settled", chat, target{constant.ChannelTypeOpenAI, "answers"})
		assert.Contains(t, recorder.Body.String(), `"type":"new_api_panic"`)
		assert.NotContains(t, recorder.Body.String(), "log writer broke")
		assertPaid(t, price)
	})
}

// A consume log without output tokens says whether the client got an answer
// all the same: the empty response refund pays for the others only.
func TestConsumeLogSaysWhetherTheRequestWasAnswered(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	logConsume, batchUpdate, streamingTimeout, retryTimes := common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout, common.RetryTimes
	savedPrices := ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() {
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout, common.RetryTimes = logConsume, batchUpdate, streamingTimeout, retryTimes
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout, common.RetryTimes = true, false, 30, 1

	const nextAttempt = "\x00" // between the replies to two attempts
	var reply string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := "application/json"
		if strings.HasPrefix(reply, "data:") {
			contentType = "text/event-stream"
		}
		w.Header().Set("Content-Type", contentType)
		attempt, rest, more := strings.Cut(reply, nextAttempt)
		if more {
			reply = rest
		}
		_, _ = io.WriteString(w, attempt)
	}))
	t.Cleanup(upstream.Close)
	user := model.User{Id: 6900000 + int(relayRouterTestUsers.Add(1)), Username: "answered-user", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Token{UserId: user.Id, Key: "answeredtestkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	prices := map[string]float64{}
	for name, channelType := range map[string]int{"empty-openai": constant.ChannelTypeOpenAI, "empty-claude": constant.ChannelTypeAnthropic, "empty-gemini": constant.ChannelTypeGemini} {
		prices[name] = 0.01
		priority := int64(0)
		channel := model.Channel{Name: name, Key: "sk-" + name, Status: common.ChannelStatusEnabled, Type: channelType, Group: "default", Models: name, BaseURL: &upstream.URL, Priority: &priority}
		require.NoError(t, model.DB.Create(&channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true, Priority: &priority}).Error)
	}
	encodedPrices, err := common.Marshal(prices)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(encodedPrices)))
	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetRelayRouter(engine)
	SetTaskPluginProtocolRouter(engine)

	const (
		chat, claude, responses = "/v1/chat/completions", "/v1/messages", "/v1/responses"
		question                = `"messages":[{"role":"user","content":"q"}]`
		title                   = `"messages":[{"role":"system","content":"You are a professional conversation summarizer. Generate a concise title that captures the essence of the conversation.\n- Use the language specified by the locale code: en-US"},{"role":"user","content":"q"}]`
		chatUsage               = `"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}`
		chatEnd                 = `data: {"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],` + chatUsage + "}\n\ndata: [DONE]\n\n"
		toolCalls               = `"tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"f","arguments":"{}"}}]`
		claudeUsage             = `"usage":{"input_tokens":3,"output_tokens":0}`
		claudeStart             = `data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],` + claudeUsage + `}}` + "\n\n"
		responsesUsage          = `"usage":{"input_tokens":3,"output_tokens":0,"total_tokens":3}`
	)
	for _, tc := range []struct {
		name, model, path, body, reply string
		want                           bool
	}{
		{"chat", "empty-openai", chat, question, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}],` + chatUsage + `}`, false},
		{"chat, text not counted", "empty-openai", chat, question, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` + chatUsage + `}`, true},
		{"chat stream", "empty-openai", chat, question, chatEnd, false},
		{"chat stream, image", "empty-openai", chat, question, `data: {"id":"c","choices":[{"index":0,"delta":{"images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}}]}` + "\n\n" + chatEnd, true},
		{"chat stream, tool call for a title", "empty-openai", chat, title, `data: {"id":"c","choices":[{"index":0,"delta":{` + toolCalls + `}}]}` + "\n\n" + chatEnd, true},
		{"chat, no output asked for", "empty-openai", chat, `"max_tokens":0,` + question, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"length"}],` + chatUsage + `}`, true},
		{"claude, a limit of 0 is replaced", "empty-claude", chat, `"max_tokens":0,` + question, `{"id":"m","type":"message","role":"assistant","content":[],"stop_reason":"end_turn",` + claudeUsage + `}`, false},
		{"claude", "empty-claude", claude, `"max_tokens":16,` + question, `{"id":"m","type":"message","role":"assistant","content":[],"stop_reason":"end_turn",` + claudeUsage + `}`, false},
		{"claude, text not counted", "empty-claude", chat, question, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn",` + claudeUsage + `}`, true},
		{"claude, output of a failed attempt", "empty-claude", "/v1beta/models/empty-claude:streamGenerateContent?alt=sse", `"contents":[{"role":"user","parts":[{"text":"q"}]}]`,
			claudeStart + `data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}` + "\n\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}` + "\n\n" +
				nextAttempt + claudeStart + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n", false},
		{"gemini", "empty-gemini", "/v1beta/models/empty-gemini:generateContent", `"contents":[{"role":"user","parts":[{"text":"q"}]}]`, `{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"totalTokenCount":3}}`, false},
		{"responses", "empty-openai", responses, `"input":"q"`, `{"id":"r","object":"response","status":"completed","output":[],` + responsesUsage + `}`, false},
		{"responses stream, image", "empty-openai", responses, `"input":"q"`, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"image_generation_call","id":"ig","status":"completed","result":"AAAA"}}` + "\n\n" +
			`data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[],` + responsesUsage + `}}` + "\n\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply = tc.reply
			body := fmt.Sprintf(`{"model":%q,"stream":%t,%s}`, tc.model, strings.HasPrefix(reply, "data:"), tc.body)
			if strings.HasPrefix(tc.path, "/v1beta/") {
				body = "{" + tc.body + "}"
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer answeredtestkey")
			engine.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var row model.Log
			require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", recorder.Header().Get(common.RequestIdKey), model.LogTypeConsume).First(&row).Error)
			require.Zero(t, row.CompletionTokens)
			var other struct {
				AdminInfo struct {
					Answered *bool `json:"answered"`
				} `json:"admin_info"`
			}
			require.NoError(t, common.UnmarshalJsonStr(row.Other, &other))
			require.NotNil(t, other.AdminInfo.Answered, row.Other)
			assert.Equal(t, tc.want, *other.AdminInfo.Answered)
		})
	}
}

// fingerprintDiffUpstream answers the four client protocols of the
// no-special-branch test with fixed synthetic replies and records every
// request it receives. The Messages reply without a stream reports no usage.
// The Responses stream stays open after its last event until the relay
// closes it.
type fingerprintDiffUpstream struct {
	mu       sync.Mutex
	received []fingerprintDiffUpstreamRequest
}

// fingerprintDiffUpstreamRequest is one request as the upstream received it.
type fingerprintDiffUpstreamRequest struct {
	Method, Path, Query string
	Header              http.Header
	Body                []byte
}

func (u *fingerprintDiffUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.received = append(u.received, fingerprintDiffUpstreamRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	u.mu.Unlock()
	var request struct {
		Stream bool `json:"stream"`
	}
	_ = common.Unmarshal(body, &request)
	reply := ""
	switch {
	case strings.HasSuffix(r.URL.Path, ":generateContent"):
		reply = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Synthetic answer."}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7,"totalTokenCount":18},"modelVersion":"fp-diff-gemini","responseId":"fp-diff-response"}`
	case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
		reply = "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Synthetic \"}]},\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":11,\"totalTokenCount\":11},\"modelVersion\":\"fp-diff-gemini\",\"responseId\":\"fp-diff-response\"}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"answer.\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7,\"totalTokenCount\":18},\"modelVersion\":\"fp-diff-gemini\",\"responseId\":\"fp-diff-response\"}\n\n"
	case r.URL.Path == "/v1/chat/completions" && !request.Stream:
		reply = `{"id":"chatcmpl-fp-diff","object":"chat.completion","created":1700000000,"model":"fp-diff-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"Synthetic answer."},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`
	case r.URL.Path == "/v1/chat/completions":
		reply = "data: {\"id\":\"chatcmpl-fp-diff\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"fp-diff-gpt\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Synthetic \"},\"finish_reason\":null}]}\n\n" +
			"data: {\"id\":\"chatcmpl-fp-diff\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"fp-diff-gpt\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer.\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"id\":\"chatcmpl-fp-diff\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"fp-diff-gpt\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n" +
			"data: [DONE]\n\n"
	case r.URL.Path == "/v1/responses" && !request.Stream:
		reply = `{"id":"resp_fp_diff","object":"response","created_at":1700000000,"status":"completed","model":"fp-diff-gpt","output":[{"type":"message","id":"msg_fp_diff","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Synthetic answer.","annotations":[]}]}],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`
	case r.URL.Path == "/v1/responses":
		reply = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_fp_diff\",\"object\":\"response\",\"created_at\":1700000000,\"status\":\"in_progress\",\"model\":\"fp-diff-gpt\",\"output\":[]}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_fp_diff\",\"output_index\":0,\"content_index\":0,\"delta\":\"Synthetic answer.\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_fp_diff\",\"object\":\"response\",\"created_at\":1700000000,\"status\":\"completed\",\"model\":\"fp-diff-gpt\",\"output\":[{\"type\":\"message\",\"id\":\"msg_fp_diff\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Synthetic answer.\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":11,\"output_tokens\":7,\"total_tokens\":18}}}\n\n"
	case r.URL.Path == "/v1/messages" && !request.Stream:
		reply = `{"id":"msg_fp_diff","type":"message","role":"assistant","model":"fp-diff-messages","content":[{"type":"text","text":"Synthetic answer."}],"stop_reason":"end_turn","stop_sequence":null}`
	case r.URL.Path == "/v1/messages":
		reply = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fp_diff\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"fp-diff-messages\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":11,\"output_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Synthetic answer.\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":7}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if strings.HasPrefix(reply, "{") {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	_, _ = io.WriteString(w, reply)
	if r.URL.Path != "/v1/responses" || !request.Stream {
		return
	}
	// Hold the Responses stream open after response.completed, so the relay
	// always ends it at that event (end_reason "done") and never at an EOF
	// that races with it. The relay then closes the upstream body, which
	// ends this handler; the timer only bounds a relay that never does.
	_ = http.NewResponseController(w).Flush()
	select {
	case <-r.Context().Done():
	case <-time.After(30 * time.Second):
	}
}

// take returns the requests received since the last call.
func (u *fingerprintDiffUpstream) take() []fingerprintDiffUpstreamRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	received := u.received
	u.received = nil
	return received
}

// fingerprintDiffObserver is the passive usage observer of the
// no-special-branch test: it samples every reply (rate 1.0), asks for the
// prompt texts and records each observation.
type fingerprintDiffObserver struct {
	mu           sync.Mutex
	observations []relaycommon.UsageObservation
}

func (o *fingerprintDiffObserver) Sample(string) (bool, bool) { return true, true }

func (o *fingerprintDiffObserver) Observe(s relaycommon.UsageObservation) {
	o.mu.Lock()
	o.observations = append(o.observations, s)
	o.mu.Unlock()
}

// take returns the observations recorded since the last call.
func (o *fingerprintDiffObserver) take() []relaycommon.UsageObservation {
	o.mu.Lock()
	defer o.mu.Unlock()
	observations := o.observations
	o.observations = nil
	return observations
}

// The fingerprint audit account takes no special branch in the gateway
// (dx §2.9). An audit account made through the real admin routes and an
// ordinary user with the same group, token shape and balance send the same
// probes through the real EndToEndExecutor (same client profile, lab
// policy, the origin-locked client) to the real relay router, for the four
// client protocols with and without a stream, with fingerprint audits off
// and on, and with the passive observer registered at sampling 1.0 in both
// arms. Every model has a lower-priority standby channel, and the first
// pass is funded above the wallet trust threshold, the rotated pass below
// it (pre-consume and settlement). The upstream receives the same bytes
// from the same channel, the clients get the same answers (a relayed 0/0
// usage is cleared as missing in both), and billing writes the same rows
// apart from the user and token identity. After rotation the new audit
// account is still ordinary, and the revoked and retired keys get the same 401 as any deleted key. The account
// routes record exactly their operation audit rows, without a secret, and
// a misspelt member is refused before anything is written.
//
// Scope: this proves equal relay-path behaviour (middleware, distributor,
// relay, billing, logs, the passive observer) for identical configuration,
// also after rotation. Configuration that targets a user id (group
// whitelist, operator hooks, future sentinel aliases) is by design outside
// it, and there is no static import guard.
func TestFingerprintAuditAccountTakesNoSpecialRelayBranch(t *testing.T) {
	setupRelayRouterTestDB(t)
	useFingerprintRouterTest(t, model.DB)
	require.NoError(t, model.DB.AutoMigrate(&model.Log{}, &model.QuotaData{}, &model.AuditLog{}, &model.UserAccessToken{}, &model.UserSubscription{}))
	require.NoError(t, i18n.Init())
	t.Setenv(fingerprint.DataKeyEnv, strings.Repeat("ab", 32))
	logConsume, dataExport, countToken, batchUpdate := common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken, common.BatchUpdateEnabled
	newUserQuota, retryTimes, modelLimit, streamingTimeout := common.QuotaForNewUser, common.RetryTimes, setting.ModelRequestRateLimitEnabled, constant.StreamingTimeout
	savedRatios, savedCompletionRatios, savedGroupRatios := ratio_setting.ModelRatio2JSONString(), ratio_setting.CompletionRatio2JSONString(), ratio_setting.GroupRatio2JSONString()
	savedOptions := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		savedOptions[key] = value
		return nil
	}))
	observer := &fingerprintDiffObserver{}
	previousObserver, observing := service.RegisterRelayUsageObserver(observer), relaycommon.UsageObservationEnabled()
	t.Cleanup(func() {
		// Quota reminders finish on gopool workers.
		assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, 5*time.Millisecond)
		service.RegisterRelayUsageObserver(previousObserver)
		relaycommon.SetUsageObservationEnabled(observing)
		fingerprint.Configure(fingerprint.Deps{})
		common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken, common.BatchUpdateEnabled = logConsume, dataExport, countToken, batchUpdate
		common.QuotaForNewUser, common.RetryTimes, setting.ModelRequestRateLimitEnabled, constant.StreamingTimeout = newUserQuota, retryTimes, modelLimit, streamingTimeout
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(savedCompletionRatios))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(savedGroupRatios))
		require.NoError(t, config.GlobalConfig.LoadFromDB(savedOptions))
	})
	// Consume logs and quota_data are written at once (no batch update).
	common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken, common.BatchUpdateEnabled = true, true, true, false
	common.QuotaForNewUser, common.RetryTimes, setting.ModelRequestRateLimitEnabled, constant.StreamingTimeout = 0, 0, false, 30
	relaycommon.SetUsageObservationEnabled(true)
	// The wallet trust threshold is $10: the first pass is funded above it
	// (no pre-consume), the rotated pass below it (pre-consume, then the
	// settlement of the difference), so both billing branches are compared.
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"perf_metrics_setting.enabled": "false", "quota_setting.trust_quota_usd": "10"}))
	const trustedFunding, preConsumeFunding = 50_000_000, 2_000_000
	trustThreshold := operation_setting.GetQuotaSetting().TrustQuotaUSD * common.QuotaPerUnit
	require.Greater(t, float64(trustedFunding), trustThreshold)
	require.Less(t, float64(preConsumeFunding), trustThreshold)
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"fp-diff-gpt":1.25,"fp-diff-gpt-sid":1.25,"fp-diff-messages":1.5,"fp-diff-gemini":0.75}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"fp-diff-gpt":4,"fp-diff-gpt-sid":4,"fp-diff-messages":5,"fp-diff-gemini":3}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))

	upstream := &fingerprintDiffUpstream{}
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)
	// Each model has a primary channel (priority 10) and an eligible standby
	// of the same type and upstream with its own key (priority 0): a branch
	// that sent one account to another channel would show in the log's
	// channel id and in the upstream key. channelIDs holds the primaries.
	channelIDs := map[string]int{}
	for _, spec := range []struct {
		name, model, settings string
		channelType           int
	}{
		{"fp-diff-openai", "fp-diff-gpt", "", constant.ChannelTypeOpenAI},
		{"fp-diff-anthropic", "fp-diff-messages", "", constant.ChannelTypeAnthropic},
		{"fp-diff-gemini", "fp-diff-gemini", "", constant.ChannelTypeGemini},
		// An OpenAI channel that sends the gateway's safety_identifier.
		{"fp-diff-openai-sid", "fp-diff-gpt-sid", `{"send_safety_identifier":true}`, constant.ChannelTypeOpenAI},
	} {
		for _, tier := range []struct {
			suffix   string
			priority int64
		}{{"", 10}, {"-standby", 0}} {
			priority := tier.priority
			channel := model.Channel{Name: spec.name + tier.suffix, Key: "upstream-key-" + spec.name + tier.suffix, Status: common.ChannelStatusEnabled, Type: spec.channelType, Group: "default", Models: spec.model, BaseURL: &upstreamServer.URL, OtherSettings: spec.settings, Priority: &priority}
			require.NoError(t, model.DB.Create(&channel).Error)
			require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: spec.model, Group: "default", Enabled: true, Priority: &priority}).Error)
			if tier.suffix == "" {
				channelIDs[spec.model] = channel.Id
			}
		}
	}

	// The production routes (the admin API, the relay and the host protocol
	// routes that serve POST /v1/responses) behind a real listener, as the
	// executor needs one; served signals each request the engine finished,
	// settlement included.
	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetApiRouter(engine)
	SetRelayRouter(engine)
	SetTaskPluginProtocolRouter(engine)
	served := make(chan struct{}, 8)
	relayServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		engine.ServeHTTP(w, r)
		served <- struct{}{}
	}))
	t.Cleanup(relayServer.Close)
	// The production end-to-end wiring with the lab origin: the
	// origin-locked client of the lab policy. The host group check is not on
	// the relay path; accepting the group keeps the controller out of it.
	fingerprint.Configure(fingerprint.Deps{
		E2ELabOrigin: relayServer.URL,
		NewE2EClient: func(target fingerprint.E2ETarget) (*http.Client, error) {
			return service.NewOriginLockedFetchHTTPClient(target.Origin, true, true)
		},
		AuditGroupCheck: func(string, string) error { return nil },
	})
	profile := fingerprint.ClientProfiles(nil)[0]

	// The admin routes, called by root with an ops:write access token.
	rootID, rootToken := createRouterTokenUser(t, model.DB, "fp-diff-root", common.RoleRootUser, "model_audit:write")
	admin := func(t *testing.T, path, body string) (int64, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+rootToken)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var answer struct {
			Success bool `json:"success"`
			Data    struct {
				Account struct {
					ID int64 `json:"id"`
				} `json:"account"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &answer), response.Body.String())
		require.True(t, answer.Success, response.Body.String())
		return answer.Data.Account.ID, response.Body.String()
	}
	rowCounts := func(t *testing.T) [3]int64 {
		t.Helper()
		var counts [3]int64
		require.NoError(t, model.DB.Model(&model.User{}).Unscoped().Count(&counts[0]).Error)
		require.NoError(t, model.DB.Model(&model.Token{}).Unscoped().Count(&counts[1]).Error)
		require.NoError(t, model.DB.Model(&model.FpAuditAccount{}).Count(&counts[2]).Error)
		return counts
	}

	// Strict decoding (ds §9, ASVS 2.2.1): a misspelt member is refused
	// before provisioning writes anything.
	before := rowCounts(t)
	request := httptest.NewRequest(http.MethodPost, "/api/fingerprints/admin/audit-accounts", strings.NewReader(`{"usernme":"fpdiffaudit","group":"default","token_name":"fp-diff","token_group":""}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+rootToken)
	refused := httptest.NewRecorder()
	engine.ServeHTTP(refused, request)
	assert.Contains(t, refused.Body.String(), `"success":false`)
	assert.Contains(t, refused.Body.String(), `unknown field \"usernme\"`)
	assert.Equal(t, before, rowCounts(t))

	// diffArm is one side of the comparison: an account and the executor
	// that sends as it.
	type diffArm struct {
		userID, tokenID int
		key             string
		executor        *fingerprint.EndToEndExecutor
	}
	auditArm := func(t *testing.T, accountID int64, funding int) diffArm {
		t.Helper()
		account, err := model.GetFpAuditAccount(accountID)
		require.NoError(t, err)
		_, err = model.AdjustUserQuota(account.UserId, common.RoleRootUser, "add", funding)
		require.NoError(t, err)
		token, err := model.GetTokenById(account.TokenId)
		require.NoError(t, err)
		executor, target, err := fingerprint.NewAuditAccountExecutor(account, operation_setting.GetFingerprintSetting(), fingerprint.CurrentDeps(), profile)
		require.NoError(t, err)
		require.Equal(t, fingerprint.OriginPolicyLab, target.Policy)
		t.Cleanup(executor.Close)
		return diffArm{userID: account.UserId, tokenID: account.TokenId, key: token.Key, executor: executor}
	}
	// ordinaryArm makes a user as "Add user" makes one and a token with the
	// fields of a new dashboard token (AddToken), in the audit account's
	// group, funded as the audit account is.
	ordinaryArm := func(t *testing.T, username string, funding int) diffArm {
		t.Helper()
		password, err := common.GenerateRandomCharsKey(32)
		require.NoError(t, err)
		user := model.User{Username: username, Password: password, DisplayName: username, Role: common.RoleCommonUser, Group: "default"}
		require.NoError(t, user.Insert(0))
		key, err := common.GenerateKey()
		require.NoError(t, err)
		now := common.GetTimestamp()
		token := model.Token{UserId: user.Id, Name: "fp-diff", Key: key, CreatedTime: now, AccessedTime: now, ExpiredTime: -1, UnlimitedQuota: true, AllowUserQuotaQuery: true}
		require.NoError(t, token.Insert())
		_, err = model.AdjustUserQuota(user.Id, common.RoleRootUser, "add", funding)
		require.NoError(t, err)
		deps := fingerprint.CurrentDeps()
		target, err := fingerprint.ResolveE2ETarget(operation_setting.GetFingerprintSetting(), deps)
		require.NoError(t, err)
		client, err := deps.NewE2EClient(target)
		require.NoError(t, err)
		executor, err := fingerprint.NewEndToEndExecutor(fingerprint.E2EConfig{Target: target, TokenKey: key, Profile: profile}, client)
		require.NoError(t, err)
		t.Cleanup(executor.Close)
		return diffArm{userID: user.Id, tokenID: token.Id, key: key, executor: executor}
	}
	// assertOrdinaryRows checks assertion 1: the user rows are equal but for
	// the id, the names, the password, the aff code value and the times; the
	// token rows but for the id, the user id, the key and the times.
	assertOrdinaryRows := func(t *testing.T, a, b diffArm) {
		t.Helper()
		var users [2]model.User
		var tokens [2]model.Token
		for i, arm := range []diffArm{a, b} {
			require.NoError(t, model.DB.First(&users[i], arm.userID).Error)
			require.NoError(t, model.DB.First(&tokens[i], arm.tokenID).Error)
			// The blanked members are there, and the key has the shape of
			// every generated key.
			assert.NotEmpty(t, users[i].AffCode)
			assert.NotEmpty(t, users[i].Password)
			assert.Positive(t, users[i].CreatedAt)
			assert.Len(t, tokens[i].Key, 48)
			users[i].Id, users[i].Username, users[i].DisplayName, users[i].Password, users[i].AffCode, users[i].CreatedAt = 0, "", "", "", "", 0
			tokens[i].Id, tokens[i].UserId, tokens[i].Key, tokens[i].CreatedTime, tokens[i].AccessedTime = 0, 0, "", 0, 0
		}
		assert.Equal(t, users[0], users[1])
		assert.Equal(t, tokens[0], tokens[1])
	}
	send := func(t *testing.T, arm diffArm, req fingerprint.ProbeRequest) fingerprint.ProbeResponse {
		t.Helper()
		response, err := arm.executor.Do(context.Background(), req)
		// Wait for the relay to finish a request it received before failing,
		// so a failed send leaves no signal behind for the next one.
		if err == nil || response.RequestSent {
			select {
			case <-served:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the relay router did not finish the request")
			}
		}
		require.NoError(t, err)
		return response
	}
	// normalizedAnswer is what a client can compare of two answers: the
	// whole probe response, raw body and every stream event byte for byte,
	// with only its timings zeroed and new-api's per-request id (the
	// x-oneapi-request-id header, and wherever an error message quotes it)
	// replaced by a placeholder. Nothing else is dropped: the synthetic
	// upstream answers both arms with the same bytes, so ids and creation
	// times in the relayed documents must match as well.
	normalizedAnswer := func(response fingerprint.ProbeResponse) fingerprint.ProbeResponse {
		requestID := response.Headers["x-oneapi-request-id"]
		redact := func(text string) string {
			if requestID == "" {
				return text
			}
			return strings.ReplaceAll(text, requestID, "<request-id>")
		}
		response.Headers = maps.Clone(response.Headers)
		delete(response.Headers, "x-oneapi-request-id")
		response.Body = []byte(redact(string(response.Body)))
		events := make([]fingerprint.SSEEvent, 0, len(response.SSEEvents))
		for _, event := range response.SSEEvents {
			events = append(events, fingerprint.SSEEvent{Name: event.Name, Data: redact(event.Data)})
		}
		response.SSEEvents = events
		if response.Error != nil {
			upstreamError := *response.Error
			upstreamError.Message = redact(upstreamError.Message)
			response.Error = &upstreamError
		}
		response.TTFT, response.Latency = 0, 0
		return response
	}

	// diffResult is what one request of an arm left behind.
	type diffResult struct {
		response    fingerprint.ProbeResponse
		upstream    fingerprintDiffUpstreamRequest
		log         model.Log
		other       map[string]any
		observation relaycommon.UsageObservation
		// delta is the change of the user's quota, used quota and request
		// count and of the token's used and remaining quota.
		delta [5]int
	}
	balances := func(t *testing.T, arm diffArm) [5]int {
		t.Helper()
		var user model.User
		var token model.Token
		require.NoError(t, model.DB.First(&user, arm.userID).Error)
		require.NoError(t, model.DB.First(&token, arm.tokenID).Error)
		return [5]int{user.Quota, user.UsedQuota, user.RequestCount, token.UsedQuota, token.RemainQuota}
	}
	run := func(t *testing.T, arm diffArm, req fingerprint.ProbeRequest) diffResult {
		t.Helper()
		upstream.take()
		observer.take()
		before := balances(t, arm)
		var result diffResult
		result.response = send(t, arm, req)
		require.Equal(t, http.StatusOK, result.response.Status, string(result.response.Body))
		text, invalid := fingerprint.AnswerText(result.response, nil)
		require.Empty(t, invalid)
		require.Equal(t, "Synthetic answer.", text)
		requestID := result.response.Headers["x-oneapi-request-id"]
		require.NotEmpty(t, requestID)
		received := upstream.take()
		require.Len(t, received, 1)
		result.upstream = received[0]
		observations := observer.take()
		require.Len(t, observations, 1, "one observation per settled request")
		result.observation = observations[0]
		var logs []model.Log
		require.NoError(t, model.LOG_DB.Where("request_id = ?", requestID).Find(&logs).Error)
		require.Len(t, logs, 1)
		require.Equal(t, model.LogTypeConsume, logs[0].Type)
		result.log = logs[0]
		other, err := common.StrToMap(result.log.Other)
		require.NoError(t, err)
		result.other = other
		after := balances(t, arm)
		for i := range result.delta {
			result.delta[i] = after[i] - before[i]
		}
		return result
	}
	quotaDataTotals := func(t *testing.T, userID int) map[string][5]int64 {
		t.Helper()
		var rows []model.QuotaData
		require.NoError(t, model.DB.Where("user_id = ?", userID).Find(&rows).Error)
		totals := map[string][5]int64{}
		for _, row := range rows {
			key := fmt.Sprintf("%s/%s/%d/%s", row.ModelName, row.UseGroup, row.ChannelID, row.NodeName)
			total := totals[key]
			total[0] += int64(row.Count)
			total[1] += int64(row.Quota)
			total[2] += int64(row.TokenUsed)
			total[3] += row.CacheReadTokens
			total[4] += row.CacheCreationTokens
			totals[key] = total
		}
		return totals
	}

	cases := []struct {
		name     string
		protocol fingerprint.Protocol
		model    string
		stream   bool
	}{
		{"chat", fingerprint.ProtocolOpenAIChat, "fp-diff-gpt", false},
		{"chat stream", fingerprint.ProtocolOpenAIChat, "fp-diff-gpt", true},
		{"responses", fingerprint.ProtocolOpenAIResponses, "fp-diff-gpt", false},
		{"responses stream", fingerprint.ProtocolOpenAIResponses, "fp-diff-gpt", true},
		// The Messages upstream reports no usage without a stream. The
		// Messages client gets that body as it is; the chat client gets the
		// 0/0 usage new-api builds for it, which the executor clears as
		// missing (dx §1.5).
		{"messages without usage", fingerprint.ProtocolAnthropic, "fp-diff-messages", false},
		{"chat from a messages channel without usage", fingerprint.ProtocolOpenAIChat, "fp-diff-messages", false},
		{"messages stream", fingerprint.ProtocolAnthropic, "fp-diff-messages", true},
		{"gemini", fingerprint.ProtocolGemini, "fp-diff-gemini", false},
		{"gemini stream", fingerprint.ProtocolGemini, "fp-diff-gemini", true},
		// The one documented difference (D9): an OpenAI channel with
		// send_safety_identifier on sends each user's own identifier.
		{"chat with safety_identifier", fingerprint.ProtocolOpenAIChat, "fp-diff-gpt-sid", false},
	}
	probe := func(protocol fingerprint.Protocol, modelName string, stream bool) fingerprint.ProbeRequest {
		return fingerprint.ProbeRequest{
			Protocol: protocol, Model: modelName, Stream: stream, MaxTokens: 64,
			Messages: []fingerprint.ProbeMessage{{Role: fingerprint.RoleUser, Content: "Synthetic probe: name one primary color."}},
		}
	}
	// comparePass sends every case as a and as b, with fingerprint audits
	// off and on, and checks assertions 1 to 8 of dx §2.9 between them.
	comparePass := func(t *testing.T, a, b diffArm) {
		assertOrdinaryRows(t, a, b)
		for _, enabled := range []bool{false, true} {
			setFingerprintRouterOptions(t, enabled, false)
			for _, tc := range cases {
				t.Run(fmt.Sprintf("%s enabled=%t", tc.name, enabled), func(t *testing.T) {
					req := probe(tc.protocol, tc.model, tc.stream)
					ra, rb := run(t, a, req), run(t, b, req)

					// 2. The upstream request: same method, path, query,
					// headers (the channel key included) and body bytes.
					ua, ub := ra.upstream, rb.upstream
					if tc.model == "fp-diff-gpt-sid" {
						ida, idb := relaycommon.GatewaySafetyIdentifier(a.userID), relaycommon.GatewaySafetyIdentifier(b.userID)
						require.NotEqual(t, ida, idb)
						require.Contains(t, string(ua.Body), `"safety_identifier":"`+ida+`"`)
						require.Contains(t, string(ub.Body), `"safety_identifier":"`+idb+`"`)
						ua.Body = bytes.ReplaceAll(ua.Body, []byte(ida), []byte("<safety-identifier>"))
						ub.Body = bytes.ReplaceAll(ub.Body, []byte(idb), []byte("<safety-identifier>"))
					}
					assert.Equal(t, ua, ub)
					assert.NotContains(t, string(ra.upstream.Body)+string(rb.upstream.Body), a.key)
					assert.NotContains(t, string(ra.upstream.Body)+string(rb.upstream.Body), b.key)

					// 3. The same channel answered.
					assert.Equal(t, channelIDs[tc.model], ra.log.ChannelId)
					assert.Equal(t, channelIDs[tc.model], rb.log.ChannelId)

					// 4. The same answer. Without upstream usage the
					// Messages client sees no usage, and the relayed 0/0 of
					// the chat client is cleared as missing (UsageZeroed);
					// every other answer reports its usage.
					answers := [2]fingerprint.ProbeResponse{normalizedAnswer(ra.response), normalizedAnswer(rb.response)}
					if tc.protocol == fingerprint.ProtocolOpenAIChat && tc.model == "fp-diff-messages" {
						// new-api builds this chat body from the Messages
						// reply and stamps created with its own clock, which
						// can tick between the two arms; the rest stays exact.
						created := regexp.MustCompile(`"created":\d+,`)
						for i := range answers {
							require.Len(t, created.FindAll(answers[i].Body, -1), 1)
							answers[i].Body = created.ReplaceAll(answers[i].Body, []byte(`"created":0,`))
						}
					}
					assert.Equal(t, answers[0], answers[1])
					noUsage := tc.model == "fp-diff-messages" && !tc.stream
					for _, response := range []fingerprint.ProbeResponse{ra.response, rb.response} {
						assert.Equal(t, noUsage && tc.protocol != fingerprint.ProtocolAnthropic, response.UsageZeroed)
						if noUsage {
							assert.Equal(t, fingerprint.ProbeUsage{}, response.Usage)
						} else {
							assert.NotNil(t, response.Usage.Output)
						}
					}

					// 5. The consume log rows, apart from the user and token
					// identity, the request id, the time and the address,
					// and the timings in other (the first response time
					// and the elapsed time of each routing decision).
					rows := [2]model.Log{ra.log, rb.log}
					others := [2]map[string]any{ra.other, rb.other}
					for i := range rows {
						rows[i].Id, rows[i].UserId, rows[i].Username, rows[i].TokenId, rows[i].TokenName = 0, 0, "", 0, ""
						rows[i].CreatedAt, rows[i].RequestId, rows[i].UseTime, rows[i].Ip, rows[i].Other = 0, "", 0, "", ""
						delete(others[i], "frt")
						adminInfo, _ := others[i]["admin_info"].(map[string]any)
						decisions, _ := adminInfo["request_policy"].([]any)
						for _, decision := range decisions {
							delete(decision.(map[string]any), "elapsed_ms")
						}
					}
					assert.Equal(t, rows[0], rows[1])
					assert.Equal(t, others[0], others[1])
					if noUsage {
						// Upstream reported no usage, so nothing was charged.
						assert.Zero(t, ra.log.Quota)
					} else {
						assert.Positive(t, ra.log.Quota)
					}

					// 6. The same quota deltas of user and token.
					assert.Equal(t, ra.delta, rb.delta)

					// 8. One observation each, equal apart from the times.
					observations := [2]relaycommon.UsageObservation{ra.observation, rb.observation}
					for i := range observations {
						observations[i].EndUnixMilli, observations[i].TotalMillis = 0, 0
						observations[i].TTFTMillis, observations[i].GenMillis = min(observations[i].TTFTMillis, 0), min(observations[i].GenMillis, 0)
					}
					assert.Equal(t, observations[0], observations[1])
				})
			}
		}
		// 7. The dashboard data rows, apart from user, token and hour.
		model.SaveQuotaDataCache()
		totals := quotaDataTotals(t, a.userID)
		assert.NotEmpty(t, totals)
		assert.Equal(t, totals, quotaDataTotals(t, b.userID))
	}
	// unauthorized sends one probe with a key that no longer works and
	// returns the comparable answer: 401, and nothing reached the upstream.
	unauthorized := func(t *testing.T, arm diffArm) fingerprint.ProbeResponse {
		t.Helper()
		upstream.take()
		observer.take()
		response := send(t, arm, probe(fingerprint.ProtocolOpenAIChat, "fp-diff-gpt", false))
		require.Equal(t, http.StatusUnauthorized, response.Status, string(response.Body))
		assert.Equal(t, fingerprint.FailureUnauthorized, fingerprint.ClassifyE2EFailure(response, nil))
		assert.Empty(t, upstream.take())
		assert.Empty(t, observer.take())
		return normalizedAnswer(response)
	}

	// A is made through the admin route, B as an ordinary user.
	accountID, created := admin(t, "/api/fingerprints/admin/audit-accounts", `{"username":"fpdiffaudit","group":"default","token_name":"fp-diff","token_group":""}`)
	a := auditArm(t, accountID, trustedFunding)
	b := ordinaryArm(t, "fpdiffuser", trustedFunding)
	t.Run("audit account and ordinary user", func(t *testing.T) { comparePass(t, a, b) })

	// Rotation: A gets a new user and token and its old token is revoked;
	// B replaces its key as a user does, with a new user and token and the
	// old token deleted.
	rotatedID, rotated := admin(t, fmt.Sprintf("/api/fingerprints/admin/audit-accounts/%d/rotate", accountID), `{"username":"fpdiffaudit2","token_name":"fp-diff"}`)
	assert.Contains(t, rotated, `"old_token_revoked":true`)
	rotatedA := auditArm(t, rotatedID, preConsumeFunding)
	rotatedB := ordinaryArm(t, "fpdiffuser2", preConsumeFunding)
	require.NoError(t, model.DeleteTokenById(b.tokenID, b.userID))
	t.Run("revoked keys get the same 401", func(t *testing.T) { assert.Equal(t, unauthorized(t, a), unauthorized(t, b)) })
	t.Run("rotated audit account and ordinary user", func(t *testing.T) { comparePass(t, rotatedA, rotatedB) })

	// Retirement revokes the rotated account's token like a deleted key.
	_, retired := admin(t, fmt.Sprintf("/api/fingerprints/admin/audit-accounts/%d/retire", rotatedID), `{}`)
	require.NoError(t, model.DeleteTokenById(rotatedB.tokenID, rotatedB.userID))
	t.Run("retired key gets the same 401", func(t *testing.T) { assert.Equal(t, unauthorized(t, rotatedA), unauthorized(t, rotatedB)) })

	// Operation audit: the refused request has the fallback row of every
	// refused root write; create, rotate and retire have exactly their own
	// rows, by root, with the ids and the group and nothing else.
	var operations []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("category = ?", model.AuditCategoryOperation).Order("id").Find(&operations).Error)
	require.Len(t, operations, 4)
	assert.Equal(t, "generic", operations[0].Action)
	assert.False(t, operations[0].Success)
	for i, want := range []struct {
		action  string
		account int64
		arm     diffArm
	}{
		{"fingerprint.audit_account.create", accountID, a},
		{"fingerprint.audit_account.rotate", rotatedID, rotatedA},
		{"fingerprint.audit_account.retire", rotatedID, rotatedA},
	} {
		row := operations[i+1]
		assert.Equal(t, want.action, row.Action)
		assert.Equal(t, rootID, row.UserId)
		assert.Equal(t, common.RoleRootUser, row.ActorRole)
		assert.True(t, row.Success)
		require.NotNil(t, row.Other.Op)
		params, err := common.Marshal(row.Other.Op.Params)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"account_id":%d,"user_id":%d,"token_id":%d,"group":"default"}`, want.account, want.arm.userID, want.arm.tokenID), string(params))
	}
	var everyAuditRow []model.AuditLog
	require.NoError(t, model.LOG_DB.Find(&everyAuditRow).Error)
	serialized, err := common.Marshal(everyAuditRow)
	require.NoError(t, err)
	for _, text := range []string{string(serialized), created, rotated, retired} {
		for _, secret := range []string{a.key, rotatedA.key, b.key, rotatedB.key, "sk-"} {
			assert.NotContains(t, text, secret)
		}
	}
}

// The site records from which address every user calls the API. Only root gets to
// see it, whichever way the logs are read; users who switched the recording on
// themselves see theirs as before, and so do administrators.
func TestUserIpsAreForRootOnly(t *testing.T) {
	setupRelayRouterTestDB(t)
	common.IsMasterNode = true // setupRelayRouterTestDB sets it back
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Log{}, &model.LogHour{}, &model.LogHourUsage{}, &model.UserSubscription{}, &model.UserIpUsage{},
		&model.UserSession{}, &model.AuditLog{}, &model.UserAccessToken{}, &model.Option{}, &model.CasbinRule{}, &model.AuthzRole{}))
	require.NoError(t, i18n.Init())
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.NoError(t, authz.Init(model.DB))
	logConsume, errorLog, batchUpdate, retryTimes, recorded, secret := common.LogConsumeEnabled, constant.ErrorLogEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.UserIpRecordEnabled, common.SessionSecret
	savedPrices := ratio_setting.ModelPrice2JSONString()
	idle := func() {
		require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, time.Millisecond)
	}
	t.Cleanup(func() {
		idle()
		common.LogConsumeEnabled, constant.ErrorLogEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.UserIpRecordEnabled, common.SessionSecret = logConsume, errorLog, batchUpdate, retryTimes, recorded, secret
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	common.LogConsumeEnabled, constant.ErrorLogEnabled, common.BatchUpdateEnabled, common.RetryTimes, common.UserIpRecordEnabled, common.SessionSecret = true, true, false, 0, true, "user-ip-test-secret"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if bytes.Contains(body, []byte("uip-broken")) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"broken","type":"invalid_request_error"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))
	t.Cleanup(upstream.Close)
	priority := int64(0)
	channel := model.Channel{Name: "uip", Key: "sk-uip", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: "uip-model,uip-broken", BaseURL: &upstream.URL, Priority: &priority}
	require.NoError(t, model.DB.Create(&channel).Error)
	for _, name := range []string{"uip-model", "uip-broken"} {
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: name, Group: "default", Enabled: true, Priority: &priority}).Error)
	}
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"uip-model":0.01,"uip-broken":0.01}`))

	// What other tests counted for the same ids.
	model.SaveUserIps()
	require.NoError(t, model.DB.Where("1 = 1").Delete(&model.UserIpUsage{}).Error)

	// The site records alice's addresses, bob wants his in his logs.
	alice, aliceToken := createRouterTokenUser(t, model.DB, "uip-alice", common.RoleCommonUser, "usage:read", "log:read", "user:read")
	bob, bobToken := createRouterTokenUser(t, model.DB, "uip-bob", common.RoleCommonUser, "usage:read")
	ops, opsToken := createRouterTokenUser(t, model.DB, "uip-ops", common.RoleAdminUser, "log:read", "user:read")
	require.NoError(t, authz.SetUserPermissions(ops, authz.PermissionsMap{authz.ResourceLogTotals: {authz.ActionRead: true}}))
	admin, adminToken := createRouterTokenUser(t, model.DB, "uip-admin", common.RoleAdminUser, "log:read", "user:read")
	require.NoError(t, authz.SetUserPermissions(admin, authz.PermissionsMap{authz.ResourceOps: {authz.ActionRead: false}, authz.ResourceLogTotals: {authz.ActionRead: true}}))
	_, rootToken := createRouterTokenUser(t, model.DB, "uip-root", common.RoleRootUser, "log:read", "user:read")
	_, rootLogsToken := createRouterTokenUser(t, model.DB, "uip-root-logs", common.RoleRootUser, "log:read")
	require.NoError(t, model.DB.Model(&model.User{}).Where("id IN ?", []int{alice, bob}).Update("quota", 10_000_000).Error)
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", bob).Update("setting", `{"record_ip_log":true}`).Error)
	aliceKey := model.Token{UserId: alice, Name: "laptop", Key: "uipalicekey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	bobKey := model.Token{UserId: bob, Name: "phone", Key: "uipbobkey", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	require.NoError(t, model.DB.Create(&aliceKey).Error)
	require.NoError(t, model.DB.Create(&bobKey).Error)

	engine := gin.New()
	require.NoError(t, middleware.ConfigureTrustedProxies(engine))
	engine.Use(middleware.RequestId())
	engine.POST("/moderation-log/:id", func(c *gin.Context) {
		id, _ := strconv.Atoi(c.Param("id"))
		model.RecordModerationLog(c, model.ModerationLogParams{UserId: id, ModelName: "uip-model", Content: common.NewMessage("rejected")})
	})
	SetApiRouter(engine)
	SetRelayRouter(engine)
	send := func(method, path, credential, body, address string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("User-Agent", "client of "+address)
		request.RemoteAddr = "127.0.0.1:1"
		request.Header.Set("X-Forwarded-For", address)
		if address == "203.0.113.9" { // it comes through Cloudflare
			request.Header.Set("X-Forwarded-For", address+", 173.245.48.9")
			request.Header.Set("CF-Connecting-IP", address)
		}
		if credential != "" {
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	chat := func(key, modelName, address string) int {
		return send(http.MethodPost, "/v1/chat/completions", key, `{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`, address).Code
	}

	// Recording costs a request no statement.
	statements := atomic.Int64{}
	count := func(*gorm.DB) { statements.Add(1) }
	callbacks := model.DB.Callback()
	require.NoError(t, callbacks.Query().After("gorm:query").Register("uip:count", count))
	require.NoError(t, callbacks.Row().After("gorm:row").Register("uip:count", count))
	require.NoError(t, callbacks.Raw().After("gorm:raw").Register("uip:count", count))
	require.NoError(t, callbacks.Create().After("gorm:create").Register("uip:count", count))
	require.NoError(t, callbacks.Update().After("gorm:update").Register("uip:count", count))
	perRequest := map[bool]int64{}
	for _, enabled := range []bool{true, false, true} { // the first one fills caches
		common.UserIpRecordEnabled = enabled
		statements.Store(0)
		require.Equal(t, http.StatusOK, chat("uipalicekey", "uip-model", "192.0.2.1"))
		idle()
		perRequest[enabled] = statements.Load()
	}
	assert.Positive(t, perRequest[true])
	assert.Equal(t, perRequest[false], perRequest[true])

	require.Equal(t, http.StatusOK, chat("uipalicekey", "uip-model", "203.0.113.9"))
	require.Equal(t, http.StatusBadRequest, chat("uipalicekey", "uip-broken", "203.0.113.9"))
	require.Equal(t, http.StatusOK, chat("uipbobkey", "uip-model", "198.51.100.7"))
	require.Equal(t, http.StatusOK, send(http.MethodPost, fmt.Sprintf("/moderation-log/%d", alice), "", "", "2001:db8:1:2::5").Code)
	require.Equal(t, http.StatusOK, send(http.MethodPost, fmt.Sprintf("/moderation-log/%d", bob), "", "", "198.51.100.8").Code)
	common.LogConsumeEnabled = false
	require.Equal(t, http.StatusOK, chat("uipbobkey", "uip-model", "203.0.113.9"))
	common.LogConsumeEnabled = true
	require.Equal(t, http.StatusOK, send(http.MethodGet, "/v1/models", "uipalicekey", "", "2001:db8:1:2:3::7").Code)
	session, err := service.CreateLoginSession(alice, "password", "192.0.2.1", "browser")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, send(http.MethodPost, "/pg/chat/completions", session.AccessToken, `{"model":"uip-model","messages":[{"role":"user","content":"hi"}]}`, "192.0.2.1").Code)
	idle()

	period := fmt.Sprintf("start_timestamp=%d", time.Now().Unix()-3600)
	siteRecorded, chosen := []string{"192.0.2.1", "203.0.113.9", "2001:db8:1:2::5"}, []string{"198.51.100.7", "198.51.100.8"}
	all := []string{"/api/log/?page_size=100", "/api/log/?page_size=100&username=uip-alice", "/api/log/?fast=1&page_size=100", "/api/log/?fast=1&type=5", "/api/log/?type=100", "/api/log/export?" + period}
	own := []string{"/api/log/self?page_size=100", "/api/log/self?fast=1&page_size=100", "/api/log/self/export?" + period}
	for _, reader := range []struct {
		name, credential string
		paths, sees      []string
	}{
		{"root", rootToken, []string{all[0], all[2], all[5]}, append(slices.Clone(siteRecorded), chosen...)},
		{"an administrator with ops:read", opsToken, []string{all[0], all[2], all[5]}, chosen},
		{"an administrator", adminToken, []string{all[0], all[2], all[5]}, chosen},
		{"an administrator with ops:read who searches", opsToken, []string{all[1], all[3]}, nil},
		{"an administrator who searches", adminToken, []string{all[1], all[3]}, nil},
		{"an administrator, one type", opsToken, []string{all[4]}, []string{"198.51.100.8"}},
		{"the user", aliceToken, own, nil},
		{"the user, with an API key", "uipalicekey", []string{"/api/log/token"}, nil},
		{"the user who wants it", bobToken, own, chosen},
		{"the user who wants it, with an API key", "uipbobkey", []string{"/api/log/token"}, []string{"198.51.100.7"}},
	} {
		for _, path := range reader.paths {
			answer := send(http.MethodGet, path, reader.credential, "", "198.51.100.200")
			require.Equal(t, http.StatusOK, answer.Code, "%s %s: %s", reader.name, path, answer.Body)
			body := answer.Body.String()
			require.Contains(t, body, `"model_name":"uip-`, "%s %s", reader.name, path)
			for _, address := range append(slices.Clone(siteRecorded), chosen...) {
				assert.Equal(t, slices.Contains(reader.sees, address), strings.Contains(body, `"ip":"`+address+`"`), "%s %s %s", reader.name, path, address)
				assert.Equal(t, slices.Contains(reader.sees, address), strings.Contains(body, address), "%s %s %s", reader.name, path, address)
			}
			assert.Equal(t, reader.name == "root", strings.Contains(body, "site_ip"), "%s %s", reader.name, path)
		}
	}

	// How many logs match, and what they cost, must not tell others the address
	// either.
	number := func(credential, path string) any {
		answer := send(http.MethodGet, path, credential, "", "198.51.100.200")
		var response struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, common.Unmarshal(answer.Body.Bytes(), &response), answer.Body.String())
		return cmp.Or(response.Data["total"], response.Data["quota"])
	}
	for _, search := range []struct {
		path     string
		root     float64
		everyone float64
	}{
		{"/api/log/?page_size=100", 2, 9}, {"/api/log/?count=only", 2, 9}, {"/api/log/stat?type=2", 5000, 30000}, {"/api/log/stat?fast=1", 5000, 30000},
	} {
		for name, credential := range map[string]string{"ops": opsToken, "admin": adminToken} {
			assert.EqualValues(t, search.everyone, number(credential, search.path+"&ip=203.0.113.9"), "%s %s", name, search.path)
			assert.EqualValues(t, search.everyone, number(credential, search.path+"&ip=not-an-address"), "%s %s", name, search.path)
			assert.EqualValues(t, search.everyone, number(credential, search.path+"&ip=2001:db8:1:2::/64"), "%s %s", name, search.path)
		}
		assert.EqualValues(t, search.everyone, number(rootToken, search.path), search.path)
		assert.EqualValues(t, search.root, number(rootToken, search.path+"&ip=203.0.113.9"), search.path)
		assert.Contains(t, send(http.MethodGet, search.path+"&ip=203.0.113", rootToken, "", "").Body.String(), `"message_key":"Enter a valid IP address"`)
	}
	for _, path := range own[:2] {
		assert.Equal(t, number(aliceToken, path), number(aliceToken, path+"&ip=192.0.2.1"))
	}
	assert.EqualValues(t, 1, number(rootToken, "/api/log/?count=only&ip=2001:DB8:1:2:0::5"))
	assert.EqualValues(t, 1, number(rootToken, "/api/log/?count=only&ip=2001:DB8:1:2::/64"), "as the report about a user has it")
	for name, credential := range map[string]string{"ops": opsToken, "admin": adminToken} {
		assert.Contains(t, send(http.MethodGet, all[5]+"&ip=203.0.113.9", credential, "", "").Body.String(), `"count":9`, name)
	}
	assert.Contains(t, send(http.MethodGet, all[5]+"&ip=203.0.113.9", rootToken, "", "").Body.String(), `"count":2`)

	// The reports.
	model.SaveUserIps()
	aliceReport, thiefReport := fmt.Sprintf("/api/user/%d/ips?days=7", alice), "/api/user_ips?ip=203.0.113.9&days=7"
	for _, path := range []string{aliceReport, thiefReport} {
		for credential, code := range map[string]int{"": 401, aliceToken: 403, opsToken: 403, adminToken: 403, "uipalicekey": 401, rootLogsToken: 403, rootToken: 200} {
			answer := send(http.MethodGet, path, credential, "", "198.51.100.200")
			assert.Equal(t, code, answer.Code, "%s %s", path, credential)
			assert.Contains(t, answer.Header().Get("Cache-Control"), "no-store")
			if code != http.StatusOK {
				assert.NotContains(t, answer.Body.String(), "192.0.2.1")
			}
		}
	}
	report := func(path string, data any) {
		answer := send(http.MethodGet, path, rootToken, "", "198.51.100.200")
		require.NoError(t, common.Unmarshal(answer.Body.Bytes(), &struct {
			Data any `json:"data"`
		}{data}), answer.Body.String())
	}
	var ofAlice model.UserIpReport
	report(aliceReport, &ofAlice)
	assert.Equal(t, [4]int64{4, 5, 1, 20000}, [4]int64{ofAlice.Totals.Ips, ofAlice.Totals.Requests, ofAlice.Totals.Errors, ofAlice.Totals.Quota}, "one of alice's requests came while recording was off")
	addresses := map[string]*model.UserIp{}
	for _, ip := range ofAlice.Ips {
		addresses[ip.Ip] = ip
	}
	require.Len(t, addresses, 4)
	assert.Equal(t, [4]any{int64(2), int64(1), 1, "client of 203.0.113.9"}, [4]any{addresses["203.0.113.9"].Requests, addresses["203.0.113.9"].Errors, addresses["203.0.113.9"].OtherUsers, addresses["203.0.113.9"].UserAgent})
	assert.Equal(t, "laptop", addresses["203.0.113.9"].Tokens[0].Name)
	for ip, did := range map[string]string{"2001:db8:1:2::/64": "it only listed the models", "198.51.100.200": "it only read the logs with the key"} {
		require.Contains(t, addresses, ip)
		assert.Equal(t, [2]int64{0, 0}, [2]int64{addresses[ip].Requests, addresses[ip].Quota}, did)
	}
	home := addresses["192.0.2.1"].Tokens
	require.Len(t, home, 2)
	slices.SortFunc(home, func(a, b model.IpTokenUsage) int { return a.Id - b.Id })
	assert.Equal(t, [5]int64{0, 1, 5000, 2, 10000}, [5]int64{int64(home[0].Id), home[0].Requests, home[0].Quota, home[1].Requests, home[1].Quota}, "the playground, and the key")
	var ofThief model.IpUserReport
	report(thiefReport, &ofThief)
	require.Len(t, ofThief.Users, 2)
	spent := map[string]int64{}
	for _, user := range ofThief.Users {
		spent[user.Username] = user.Quota
	}
	assert.Equal(t, map[string]int64{"uip-alice": 5000, "uip-bob": 5000}, spent, "also while consume logs are off")
	assert.Contains(t, send(http.MethodGet, "/api/user_ips?ip=somewhere", rootToken, "", "").Body.String(), `"message_key":"Enter a valid IP address"`)
}

// requestDetailHarness is a relay harness whose requests have ids and that also
// serves the console. record returns what was saved of the user's last request, nil
// for nothing.
func requestDetailHarness(t *testing.T) (harness *relayHarness, record func() *model.RequestDetail) {
	t.Helper()
	harness = newRelayHarness(t)
	common.IsMasterNode = true // setupRelayRouterTestDB sets it back
	require.NoError(t, model.DB.AutoMigrate(&model.RequestDetailUser{}, &model.RequestDetail{}, &model.UserSession{}, &model.AuditLog{}, &model.CasbinRule{}, &model.AuthzRole{}))
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.NoError(t, authz.Init(model.DB))
	secret, errorLog, retryTimes, enabled := common.SessionSecret, constant.ErrorLogEnabled, common.RetryTimes, common.UserIpRecordEnabled
	common.SessionSecret, constant.ErrorLogEnabled, common.RetryTimes, common.UserIpRecordEnabled = "request-detail-test-secret", true, 0, false
	engine := gin.New()
	engine.Use(middleware.RequestId())
	SetApiRouter(engine)
	SetRelayRouter(engine)
	// Answers with the body it reads, in pieces of the given size.
	engine.POST("/echo/:size", middleware.BodyStorageCleanup(), middleware.TokenAuth(), func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		assert.NoError(t, err)
		size, _ := strconv.Atoi(c.Param("size"))
		c.Header("Content-Type", "application/json")
		for piece := range slices.Chunk(body, max(1, min(size, len(body)))) {
			_, err = c.Writer.WriteString(string(piece))
			assert.NoError(t, err)
		}
	})
	engine.POST("/panic", middleware.PanicRecover(), middleware.TokenAuth(), func(*gin.Context) { panic("for the detailed log") })
	harness.gateway = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		harness.active.Add(1)
		defer harness.active.Add(-1)
		engine.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		harness.gateway.Close()
		service.WaitForRequestDetails(5 * time.Second)
		assert.NoError(t, model.SetRequestDetail(harness.userID, false))
		common.SessionSecret, constant.ErrorLogEnabled, common.RetryTimes, common.UserIpRecordEnabled = secret, errorLog, retryTimes, enabled
	})
	return harness, func() *model.RequestDetail {
		t.Helper()
		harness.waitIdle(t)
		service.WaitForRequestDetails(5 * time.Second)
		records, _, err := model.GetRequestDetails(t.Context(), common.RoleRootUser, model.RequestDetailFilter{UserId: harness.userID, Limit: 1})
		require.NoError(t, err)
		if len(records) == 0 {
			return nil
		}
		assert.Nil(t, records[0].RequestGzip)
		assert.Nil(t, records[0].Request, "a list has no texts")
		found, err := model.GetRequestDetail(t.Context(), common.RoleRootUser, records[0].Id, "")
		require.NoError(t, err)
		return found
	}
}

// Once root switched the detailed logs of a user on, his requests and the answers
// are recorded as they passed, and he gets the same answers as before. Before that
// nothing is recorded. TEST_RELAY_ROUTER_DIALECT runs it on MySQL and PostgreSQL.
func TestRequestDetailsHaveWhatPassed(t *testing.T) {
	harness, record := requestDetailHarness(t)
	registerRelayPlugin(t, `export const meta = {apiVersion: 1, key: "rp-detail", name: "Detail", version: "1.0.0", author: {name: "Test"}};
export function ingress(ctx, req) {
  if (!req.body || !req.body.messages) return {action: "continue"};
  return {action: "continue", effects: [{type: "json.patch", ops: [{op: "add", path: "/user", value: "added by the plugin"}]}]};
}`)
	instances := func(value string) {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: value}))
	}
	instances(`[{"id":"detail","name":"Detail","plugin":"rp-detail","enabled":true,"global":true,"config":{}}]`)
	t.Cleanup(func() { instances("[]") })
	settings := operation_setting.GetGeneralSetting()
	pings, seconds := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 1
	t.Cleanup(func() { settings.PingIntervalEnabled, settings.PingIntervalSeconds = pings, seconds })
	savedMax := constant.MaxRequestBodyMB
	t.Cleanup(func() { constant.MaxRequestBodyMB = savedMax })
	constant.MaxRequestBodyMB = 1

	channel := harness.newChannel(constant.ChannelTypeOpenAI, "sk-upstream")
	channel.Models += ",whisper-1,tts-1"
	harness.install(t, channel)
	harness.upstream.respond = func(w http.ResponseWriter, _ int, request capturedRequest) {
		switch {
		case strings.Contains(request.Body, "make it fail"):
			if strings.Contains(request.Body, "after a while") {
				time.Sleep(1200 * time.Millisecond)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"broken","type":"invalid_request_error"}}`)
		case strings.HasSuffix(request.URL, "/speech"):
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(bytes.Repeat([]byte("ID3\x00\xff"), 1000))
		case strings.HasSuffix(request.URL, "/transcriptions"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"text":"hello"}`)
		default:
			writeChat(w, request)
		}
	}
	var form bytes.Buffer
	fields := multipart.NewWriter(&form)
	require.NoError(t, fields.WriteField("model", "whisper-1"))
	file, err := fields.CreateFormFile("file", "meeting.mp3")
	require.NoError(t, err)
	_, _ = file.Write(bytes.Repeat([]byte("ID3\x00\xff"), 1000))
	require.NoError(t, fields.WriteField("timestamp_granularities[]", "word"))
	require.NoError(t, fields.WriteField("timestamp_granularities[]", "segment"))
	require.NoError(t, fields.Close())
	formType := fields.FormDataContentType()

	stream := strings.Replace(relayTestBody, `"max_tokens"`, `"stream":true, "max_tokens"`, 1)
	failing := strings.Replace(relayTestBody, "hello there", "make it fail", 1)
	noChannel := strings.Replace(relayTestBody, relayTestModel, "nobody-has-this", 1)
	cases := []struct {
		name, path, contentType, body string
		status                        int
		request                       string // as recorded, body when empty
		want                          model.RequestDetail
	}{
		{name: "chat", body: relayTestBody, status: 200, want: model.RequestDetail{ModelName: relayTestModel, Billed: true, ResponseType: "application/json"}},
		{name: "stream", body: stream, status: 200, want: model.RequestDetail{ModelName: relayTestModel, Billed: true, IsStream: true, ResponseType: "text/event-stream"}},
		{name: "upstream error", body: failing, status: 400, want: model.RequestDetail{ModelName: relayTestModel, ResponseType: "application/json"}},
		{name: "no channel", body: noChannel, status: 404, want: model.RequestDetail{ModelName: "nobody-has-this", ResponseType: "application/json"}},
		{name: "no channel for Gemini", path: "/v1beta/models/nobody-has-this:generateContent", body: `{"contents":[]}`, status: 404, want: model.RequestDetail{ModelName: "nobody-has-this", ResponseType: "application/json"}},
		{name: "no JSON", body: `{"model":`, status: 400, want: model.RequestDetail{ResponseType: "application/json"}},
		{name: "too large", body: strings.Replace(relayTestBody, "hello", strings.Repeat("hello ", 200_000), 1), status: 413, want: model.RequestDetail{ResponseType: "application/json", RequestTruncated: true}},
		{name: "form", path: "/v1/audio/transcriptions", contentType: formType, body: form.String(), status: 200,
			request: `{"model":"whisper-1","file":"[file meeting.mp3, application/octet-stream, 4.9 KB]","timestamp_granularities[]":["word","segment"]}`,
			want:    model.RequestDetail{ModelName: "whisper-1", Billed: true, RequestType: "multipart/form-data", ResponseType: "application/json"}},
		{name: "speech", path: "/v1/audio/speech", body: `{"model":"tts-1","input":"hi","voice":"alloy"}`, status: 200, want: model.RequestDetail{ModelName: "tts-1", Billed: true, ResponseType: "audio/mpeg"}},
	}
	unlike := func(outcome relayOutcome) string { // what two equal requests may differ in
		id := outcome.header.Get(common.RequestIdKey)
		require.NotEmpty(t, id)
		outcome.header.Del(common.RequestIdKey)
		outcome.header.Del("Date")
		return strings.ReplaceAll(fmt.Sprint(outcome.status, outcome.header, outcome.body), id, "")
	}
	answers := map[string]string{}
	for _, enabled := range []bool{false, true} {
		require.NoError(t, model.SetRequestDetail(harness.userID, enabled))
		for _, tc := range cases {
			name := fmt.Sprintf("%s, recorded=%t", tc.name, enabled)
			tc.path, tc.contentType = cmp.Or(tc.path, "/v1/chat/completions"), cmp.Or(tc.contentType, "application/json")
			harness.upstream.reset()
			outcome := harness.send(t, tc.path, tc.contentType, tc.body)
			require.Equal(t, tc.status, outcome.status, "%s: %s", name, outcome.body)
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("request_id = ?", outcome.header.Get(common.RequestIdKey)).Find(&logs).Error)
			for _, log := range logs {
				assert.Equal(t, enabled, strings.Contains(log.Other, `"root_info":{"request_detail":true}`), "%s: %s", name, log.Other)
			}
			got := record()
			requestId := outcome.header.Get(common.RequestIdKey)
			answer := unlike(outcome)
			if !enabled {
				assert.Nil(t, got, name)
				answers[tc.name] = answer
				continue
			}
			assert.Equal(t, answers[tc.name], answer, name)
			if tc.name == "chat" {
				assert.Contains(t, harness.upstream.captured()[0].Body, "added by the plugin")
			}
			require.NotNil(t, got, name)
			wantRequest, wantResponse := cmp.Or(tc.request, tc.body), outcome.body
			if tc.want.RequestTruncated {
				wantRequest = ""
			}
			if tc.want.ResponseType == "audio/mpeg" {
				wantResponse = "[audio/mpeg, 4.9 KB]"
			}
			assert.Equal(t, wantRequest, *got.Request, name)
			assert.Equal(t, wantResponse, *got.Response, name)
			want := tc.want
			want.Id, want.UserId, want.Username, want.RequestId = got.Id, harness.userID, "provider-relay", requestId
			want.Method, want.Path, want.UserAgent, want.TokenId, want.StatusCode = "POST", tc.path, "Go-http-client/1.1", harness.tokenID, tc.status
			want.RequestType, want.RequestSize, want.ResponseSize = cmp.Or(want.RequestType, "application/json"), int64(len(tc.body)), int64(len(outcome.body))
			if tc.status == 200 || tc.name == "upstream error" {
				want.ChannelId, want.ChannelType, want.ChannelName = channel.Id, channel.Type, channel.Name
			}
			if want.Billed {
				require.NotZero(t, outcome.log.Id, name)
				want.Quota, want.PromptTokens, want.CompletionTokens = int64(outcome.log.Quota), int64(outcome.log.PromptTokens), int64(outcome.log.CompletionTokens)
				assert.EqualValues(t, outcome.quota, got.Quota, name)
			}
			assert.InDelta(t, time.Now().Unix(), got.CreatedAt, 10)
			assert.Less(t, got.DurationMs, int64(10_000))
			want.CreatedAt, want.DurationMs = got.CreatedAt, got.DurationMs
			want.RequestGzip, want.ResponseGzip, want.Request, want.Response = got.RequestGzip, got.ResponseGzip, got.Request, got.Response
			assert.Equal(t, want, *got, name)
		}
	}

	// He cannot tell from his logs.
	request, err := http.NewRequest(http.MethodGet, harness.gateway.URL+"/api/log/token", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+relayTestToken)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	logs, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	require.NoError(t, err)
	assert.Contains(t, string(logs), record().RequestId)
	assert.NotContains(t, string(logs), "request_detail")

	// The playground needs no API key.
	request, err = http.NewRequest(http.MethodPost, harness.gateway.URL+"/pg/chat/completions", strings.NewReader(relayTestBody))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+routerSessionTokenFor(t, harness.userID))
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()
	require.Equal(t, 200, response.StatusCode)
	got := record()
	assert.Equal(t, [3]any{"/pg/chat/completions", 0, relayTestBody}, [3]any{got.Path, got.TokenId, *got.Request})
	assert.NotZero(t, got.Quota)

	// The error came after a keepalive had sent the status 200.
	late := harness.post(t, "/v1/chat/completions", strings.Replace(stream, "hello there", "make it fail after a while", 1))
	require.Equal(t, 200, late.status)
	require.Contains(t, late.body, ": PING\n\n")
	got = record()
	assert.Equal(t, 400, got.StatusCode)
	assert.Equal(t, strings.ReplaceAll(late.body, ": PING\n\n", ""), *got.Response)
	assert.EqualValues(t, len(late.body), got.ResponseSize)

	// A client that leaves in the middle of the answer.
	left := make(chan struct{})
	harness.upstream.respond = func(w http.ResponseWriter, _ int, _ capturedRequest) {
		w.Header().Set("Content-Type", "text/event-stream")
		event, _, _ := strings.Cut(chatStream, "\n\n")
		_, _ = io.WriteString(w, event+"\n\n"+event+"\n\n")
		w.(http.Flusher).Flush()
		<-left
	}
	ctx, leave := context.WithCancel(t.Context())
	request, err = http.NewRequestWithContext(ctx, http.MethodPost, harness.gateway.URL+"/v1/chat/completions", strings.NewReader(stream))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+relayTestToken)
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	require.NoError(t, err)
	read, err := bufio.NewReader(response.Body).ReadString('\n')
	require.NoError(t, err)
	leave()
	_ = response.Body.Close()
	close(left)
	got = record()
	assert.Equal(t, response.Header.Get(common.RequestIdKey), got.RequestId)
	assert.True(t, strings.HasPrefix(*got.Response, read), *got.Response)

	assert.Equal(t, 500, harness.post(t, "/panic", "{}").status)
	assert.Equal(t, 500, record().StatusCode)
}

// Media does not go into the records, wherever it comes and however the answer is
// divided into writes. All other text stays byte for byte.
func TestRequestDetailsLeaveMediaOut(t *testing.T) {
	harness, record := requestDetailHarness(t)
	require.NoError(t, model.SetRequestDetail(harness.userID, true))
	picture := make([]byte, 3*100_000)
	for i := range picture {
		picture[i] = byte(i * i >> 3)
	}
	standard, urlSafe := base64.StdEncoding.EncodeToString(picture), base64.URLEncoding.EncodeToString(append(picture, 1))
	require.Contains(t, standard, "/")
	require.Contains(t, standard, "+")
	ordinary := strings.Repeat("0123456789abcdef", 300) + ` ` + strings.Repeat("-", 5000) + strings.Repeat("=", 2000) + strings.Repeat("a", 3000) +
		` 你好，` + strings.Repeat("世界", 2000) + ` func main() { fmt.Println(\"a\\/b\", '\u4f60\u002b\n\t') } sha512-` + standard[:86] + `== ` + standard[:1023] + " https:\\/\\/example.com\\/" + `🎉`
	lines := func(text string, length int, lineBreak string) string {
		var broken strings.Builder
		for ; len(text) > length; text = text[length:] {
			broken.WriteString(text[:length] + lineBreak)
		}
		return broken.String() + text
	}
	padded := base64.StdEncoding.EncodeToString(append(picture[:57*20:57*20], 1))
	// None of it is long enough, or in lines long enough, to be media.
	shortLines := lines(standard[:1023], 76, `\r\n`) + `\n\n` + lines(standard[:1023], 60, "\n") + ` ` + lines(standard[:20_000], 59, `\n`) + `\n` +
		lines(standard[:20_000], 8, "\r\n") + strings.Repeat(`\n`+standard[:76]+`\n`, 50) + strings.Repeat("\n"+standard[:76]+"\r\r\n", 50)
	for name, tc := range map[string]struct{ body, want string }{
		"lines":                   {`{"data":"` + lines(standard, 76, `\n`) + `\n","type":"input_audio"}`, `{"data":"[293.0 KB omitted]\n","type":"input_audio"}`},
		"lines of a data URL":     {`{"url":"data:image/png;base64,` + lines(standard, 76, `\r\n`) + `"}`, `{"url":"data:image/png;base64,[293.0 KB omitted]"}`},
		"lines, all escaped":      {`["` + strings.NewReplacer("/", `\/`, "\n", `\u000D\u000a`).Replace(lines(standard, 76, "\n")) + `"]`, `["[293.0 KB omitted]"]`},
		"lines without escapes":   {"key:\n" + lines(standard, 60, "\n") + "\nand more", "key:\n[293.0 KB omitted]\nand more"},
		"lines with CRLF":         {lines(standard, 76, "\r\n") + "\r\nand more", "[293.0 KB omitted]\r\nand more"},
		"the padding ends it":     {lines(padded, 76, "\n") + "\nand more", "[1.1 KB omitted]\nand more"},
		"short lines":             {`{"a":"` + shortLines + `"}`, `{"a":"` + shortLines + `"}`},
		"short lines without end": {shortLines, shortLines},
		"ordinary text":           {`{"content":"` + ordinary + `"}`, `{"content":"` + ordinary + `"}`},
		"base64":                  {`{"data":"` + standard + `","type":"input_audio"}`, `{"data":"[293.0 KB omitted]","type":"input_audio"}`},
		"URL alphabet":            {`{"a":"` + urlSafe + `","b":1}`, `{"a":"[293.0 KB omitted]","b":1}`},
		"data URL":                {`{"url":"data:image/png;base64,` + standard + `"} ` + ordinary, `{"url":"data:image/png;base64,[293.0 KB omitted]"} ` + ordinary},
		"escaped slashes":         {`{"url":"data:image\/png;base64,` + strings.ReplaceAll(standard, "/", `\/`) + `"}`, `{"url":"data:image\/png;base64,[293.0 KB omitted]"}`},
		"escaped signs":           {`["` + strings.NewReplacer("+", `\u002B`, "/", `\u002f`, "=", `\u003d`).Replace(urlSafe+standard) + `"]`, `["[585.9 KB omitted]"]`},
		"silence first":           {`"` + strings.Repeat("A", 3000) + standard + `"`, `"` + strings.Repeat("A", 2048) + `[293.7 KB omitted]"`},
		"unfinished":              {`{"a":"` + standard, `{"a":"[293.0 KB omitted]`},
		"half an escape":          {`{"a":"b\u00`, `{"a":"b\u00`},
	} {
		for _, size := range []int{1, 7, 4096, 1 << 30} {
			if size == 1 && (len(tc.body) > 500_000 || strings.HasPrefix(name, "lines, ") || strings.HasPrefix(name, "lines w")) {
				continue
			}
			outcome := harness.post(t, fmt.Sprintf("/echo/%d", size), tc.body)
			require.Equal(t, tc.body, outcome.body, name)
			got := record()
			assert.Equal(t, outcome.header.Get(common.RequestIdKey), got.RequestId)
			for side, text := range map[string]string{"request": *got.Request, "response": *got.Response} {
				assert.True(t, tc.want == text, "%s, %s in pieces of %d: %.300q … %q", name, side, size, text, text[max(0, len(text)-100):])
			}
			assert.Equal(t, [2]int64{int64(len(tc.body)), int64(len(tc.body))}, [2]int64{got.RequestSize, got.ResponseSize})
			assert.False(t, got.RequestTruncated || got.ResponseTruncated)
		}
	}

	long := `{"content":"` + strings.Repeat("世界 ", 1_300_000) + `"}` // 9.1 MB
	require.Equal(t, long, harness.post(t, "/echo/65536", long).body)
	got := record()
	for _, text := range []string{*got.Request, *got.Response} {
		assert.InDelta(t, 8<<20, len(text), 3)
		assert.True(t, strings.HasPrefix(long, text), "it ends with a whole character")
	}
	assert.True(t, got.RequestTruncated && got.ResponseTruncated)
	assert.EqualValues(t, len(long), got.ResponseSize)
}

// Administrators see the records of common users until root takes that from them.
// Whose requests are recorded, and the deletion, are for root alone. The totals of
// the usage logs and the dashboard of all users are for root and for whom he grants
// them.
func TestRequestDetailAndLogTotalAccess(t *testing.T) {
	db := setupRouterAuthzTest(t)
	// Sets the quoted column names that the performance summary needs.
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	require.NoError(t, db.AutoMigrate(&model.ChannelQuotaLimit{}, &model.Ability{}, &model.Model{}, &model.Vendor{}, &model.EmptyRefund{}, &model.InviteAbuseBan{}, &model.FpAuditAccount{}, &model.SystemTaskLock{}, &model.RequestDetailUser{}, &model.RequestDetail{}, &model.Log{}, &model.LogHour{}, &model.LogHourUsage{}, &model.Channel{}, &model.QuotaData{}, &model.PerfMetric{},
		&model.ExternalIdentityClaim{}, &model.Token{}, &model.TwoFA{}, &model.TwoFABackupCode{}, &model.AuthFlow{}, &model.PasskeyCredential{}, &model.UserOAuthBinding{}))
	engine := newAccessTokenScopeTestEngine(t)
	scopes := []string{"profile:read", "log:read", "usage:read", "user:read", "user:write", "request_detail:read", "ops:read", "channel:read", "channel:write", "channel:operate", "billing:read", "model_audit:read"}
	root, rootToken := createRouterTokenUser(t, db, "det-root", common.RoleRootUser, scopes...)
	admin, adminToken := createRouterTokenUser(t, db, "det-admin", common.RoleAdminUser, scopes...)
	deputy, deputyToken := createRouterTokenUser(t, db, "det-deputy", common.RoleAdminUser, scopes...)
	noOps, noOpsToken := createRouterTokenUser(t, db, "det-no-ops", common.RoleAdminUser, scopes...)
	refused, refusedToken := createRouterTokenUser(t, db, "det-refused", common.RoleAdminUser, scopes...)
	chosen, chosenToken := createRouterTokenUser(t, db, "det-chosen", common.RoleAdminUser, scopes...)
	_, logsOnlyToken := createRouterTokenUser(t, db, "det-logs-only", common.RoleRootUser, "log:read")
	alice, aliceToken := createRouterTokenUser(t, db, "det-alice", common.RoleCommonUser, "usage:read")
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return authz.AssignDeputyInTx(tx, deputy) }))
	require.NoError(t, authz.SetUserPermissions(noOps, authz.PermissionsMap{authz.ResourceOps: {authz.ActionRead: false}}))
	require.NoError(t, authz.SetUserPermissions(refused, authz.PermissionsMap{authz.ResourceRequestDetail: {authz.ActionRead: false}}))
	require.NoError(t, authz.SetUserPermissions(chosen, authz.PermissionsMap{authz.ResourceLogTotals: {authz.ActionRead: true}}))
	t.Cleanup(func() { assert.NoError(t, model.SetRequestDetail(root, false)) })
	send := func(credential, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+credential)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		assert.Contains(t, recorder.Header().Get("Cache-Control"), "no-store", path)
		return recorder
	}
	data := func(answer *httptest.ResponseRecorder, value any) {
		t.Helper()
		require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		require.NoError(t, common.Unmarshal(answer.Body.Bytes(), &struct {
			Data any `json:"data"`
		}{value}), answer.Body.String())
	}
	const list = "/api/request_details"
	ofUser := func(id int) string { return fmt.Sprintf("%s/users/%d", list, id) }

	// Root switches alice and an administrator on.
	var state model.RequestDetailUserState
	data(send(rootToken, http.MethodPut, ofUser(alice), `{"enabled":true}`), &state)
	assert.InDelta(t, time.Now().Unix(), state.EnabledAt, 10)
	enabledAt := state.EnabledAt
	assert.Equal(t, model.RequestDetailUserState{UserId: alice, Username: "det-alice", Enabled: true, EnabledAt: enabledAt}, state)
	require.NoError(t, db.Model(&model.RequestDetailUser{}).Where("user_id = ?", alice).Update("enabled_at", enabledAt-5).Error)
	data(send(rootToken, http.MethodPut, ofUser(alice), `{"enabled":true}`), &state)
	assert.Equal(t, enabledAt-5, state.EnabledAt, "it was on")
	data(send(rootToken, http.MethodPut, ofUser(admin), `{"enabled":true}`), nil)
	for body, message := range map[string]string{`{"enabled":true}`: "User does not exist", `{}`: "Invalid parameters", `{"enabled":1}`: "Invalid parameters"} {
		assert.Contains(t, send(rootToken, http.MethodPut, ofUser(999), body).Body.String(), `"message_key":"`+message+`"`)
	}
	// The task that tells the other servers names nobody, but says when.
	for credential, seen := range map[string]bool{adminToken: true, refusedToken: false} {
		assert.Equal(t, seen, strings.Contains(send(credential, http.MethodGet, "/api/system-task/list?limit=100", "").Body.String(), "sync_request_details"))
	}
	save := func(userId int, requestId, modelName string, status int) int64 {
		detail := model.RequestDetail{UserId: userId, RequestId: requestId, ModelName: modelName, StatusCode: status, CreatedAt: 1_798_000_000 + int64(status), Method: "POST"}
		require.NoError(t, model.SaveRequestDetail(&detail, []byte(`{"secret":"`+requestId+`"}`), []byte("answer")))
		return detail.Id
	}
	first, second, ofAdmin := save(alice, "det-1", "gpt-4o", 200), save(alice, "det-2", "Gemini_Pro", 429), save(admin, "det-3", "gpt-4o", 200)
	third := save(alice, "det-4", "gpt-4o-mini", 200)

	for name, reader := range map[string]struct {
		credential string
		users      []int
	}{
		"root": {rootToken, []int{admin, alice}}, "root's session": {routerSessionTokenFor(t, root), []int{admin, alice}},
		"admin": {adminToken, []int{alice}}, "deputy": {deputyToken, []int{alice}}, "admin without ops:read": {noOpsToken, []int{alice}}, "admin's session": {routerSessionTokenFor(t, admin), []int{alice}},
	} {
		var states []model.RequestDetailUserState
		data(send(reader.credential, http.MethodGet, list+"/users", ""), &states)
		var users []int
		for _, state := range states {
			users = append(users, state.UserId)
		}
		assert.Equal(t, reader.users, users, name)
		assert.Equal(t, model.RequestDetailUserState{UserId: alice, Username: "det-alice", Enabled: true, EnabledAt: enabledAt - 5, Records: 3, LatestAt: 1_798_000_200}, states[len(states)-1], name)

		type page struct {
			Items []map[string]any `json:"items"`
			Next  int64            `json:"next"`
		}
		for query, want := range map[string][]any{
			fmt.Sprintf("?user_id=%d", alice):                                  {int64(0), third, second, first},
			fmt.Sprintf("?user_id=%d&limit=2", alice):                          {second, third, second},
			fmt.Sprintf("?user_id=%d&limit=2&before=%d", alice, second):        {int64(0), first},
			fmt.Sprintf("?user_id=%d&limit=3&before=0", alice):                 {int64(0), third, second, first},
			fmt.Sprintf("?user_id=%d&model=GPT-4O&status=ok&limit=500", alice): {int64(0), third, first},
			fmt.Sprintf("?user_id=%d&model=i_p&status=error", alice):           {int64(0), second},
			fmt.Sprintf("?user_id=%d&model=t_4", alice):                        {int64(0)},
			fmt.Sprintf("?user_id=%d&model=%%25", alice):                       {int64(0)},
			fmt.Sprintf("?user_id=%d", admin):                                  {int64(0), ofAdmin},
			fmt.Sprintf("?user_id=%d", 999):                                    {int64(0)},
		} {
			if strings.HasPrefix(query, fmt.Sprintf("?user_id=%d", admin)) && len(reader.users) == 1 {
				want = want[:1]
			}
			var got page
			data(send(reader.credential, http.MethodGet, list+query, ""), &got)
			require.NotNil(t, got.Items)
			found := []any{got.Next}
			for _, item := range got.Items {
				found = append(found, int64(item["id"].(float64)))
				assert.NotContains(t, item, "request")
				assert.NotContains(t, item, "response")
				assert.NotEmpty(t, item["username"])
			}
			assert.Equal(t, want, found, "%s %s", name, query)
		}
		for path, visible := range map[string]bool{
			fmt.Sprintf("%s/%d", list, first): true, list + "/by_request/det-1": true,
			fmt.Sprintf("%s/%d", list, ofAdmin): len(reader.users) == 2, list + "/by_request/det-3": len(reader.users) == 2,
			list + "/99999": false, list + "/by_request/det-9": false,
		} {
			answer := send(reader.credential, http.MethodGet, path, "")
			if !visible {
				assert.Equal(t, http.StatusNotFound, answer.Code, "%s %s", name, path)
				assert.JSONEq(t, `{"success":false,"message":"This request has no detailed log. It may have been deleted","message_key":"This request has no detailed log. It may have been deleted"}`, answer.Body.String())
				continue
			}
			var record map[string]any
			data(answer, &record)
			assert.Equal(t, "answer", record["response"])
			assert.Equal(t, fmt.Sprintf(`{"secret":%q}`, record["request_id"]), record["request"])
		}
	}

	// Everybody else, and the switch and the deletion for all but root.
	reads := []string{list + fmt.Sprintf("?user_id=%d", alice), list + "/users", fmt.Sprintf("%s/%d", list, first), list + "/by_request/det-1"}
	for name, credential := range map[string]string{"refused": refusedToken, "refused session": routerSessionTokenFor(t, refused), "alice": aliceToken, "alice's session": routerSessionTokenFor(t, alice), "a token without the scope": logsOnlyToken} {
		for _, path := range reads {
			answer := send(credential, http.MethodGet, path, "")
			assert.Equal(t, http.StatusForbidden, answer.Code, "%s %s", name, path)
			assert.NotContains(t, answer.Body.String(), "det-1")
		}
	}
	for name, credential := range map[string]string{"admin": adminToken, "admin's session": routerSessionTokenFor(t, admin), "deputy": deputyToken, "alice": aliceToken, "root's token without the scope": logsOnlyToken} {
		assert.Equal(t, http.StatusForbidden, send(credential, http.MethodPut, ofUser(alice), `{"enabled":false}`).Code, name)
		assert.Equal(t, http.StatusForbidden, send(credential, http.MethodDelete, ofUser(alice)+"/records", "").Code, name)
	}
	assert.True(t, model.RequestDetailEnabled(alice))

	// The mark in the usage logs.
	other := model.NewLogOther()
	other.SetRoot("request_detail", true)
	other.SetRoot("site_ip", true)
	other.SetRoot("diagnosis", "for ops")
	other.SetAdmin("note", "for admins")
	require.NoError(t, db.Create(&model.Log{UserId: alice, Username: "det-alice", Type: model.LogTypeConsume, CreatedAt: time.Now().Unix(), Quota: 700, Ip: "203.0.113.9", RequestId: "det-1", Other: other.JSONString()}).Error)
	period := fmt.Sprintf("start_timestamp=%d", time.Now().Unix()-3600)
	for name, want := range map[string]struct{ credential, rootInfo string }{
		"root":                   {rootToken, `{"diagnosis":"for ops","request_detail":true,"site_ip":true}`},
		"admin":                  {adminToken, `{"diagnosis":"for ops","request_detail":true}`},
		"deputy":                 {deputyToken, `{"diagnosis":"for ops","request_detail":true}`},
		"admin without ops:read": {noOpsToken, `{"request_detail":true}`},
		"refused":                {refusedToken, `{"diagnosis":"for ops"}`},
	} {
		for _, path := range []string{"/api/log/", "/api/log/?fast=1", "/api/log/?request_id=det-1", "/api/log/export?" + period} {
			line, _, _ := strings.Cut(send(want.credential, http.MethodGet, path, "").Body.String(), "\n")
			var page struct {
				Data struct {
					Items []model.Log `json:"items"`
				} `json:"data"`
				Other string `json:"other"`
			}
			require.NoError(t, common.UnmarshalJsonStr(line, &page), line)
			text := page.Other
			if text == "" {
				require.Len(t, page.Data.Items, 1, "%s %s", name, path)
				text = page.Data.Items[0].Other
			}
			assert.JSONEq(t, `{"admin_info":{"note":"for admins"},"root_info":`+want.rootInfo+`}`, text, "%s %s", name, path)
		}
	}
	for _, credential := range []string{aliceToken, routerSessionTokenFor(t, alice)} {
		for _, path := range []string{"/api/log/self", "/api/log/self?fast=1", "/api/log/self/export?" + period} {
			body := send(credential, http.MethodGet, path, "").Body.String()
			assert.Contains(t, body, `"request_id":"det-1"`, path)
			assert.NotContains(t, body, "request_detail", path)
		}
	}

	// The site-wide totals.
	hour := time.Now().Unix() / 3600 * 3600
	require.NoError(t, db.Create(&model.QuotaData{UserID: alice, Username: "det-alice", ModelName: "gpt-4o", UseGroup: "default", CreatedAt: hour, Quota: 700, Count: 1}).Error)
	hours := fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", hour-3600, hour+3600)
	for name, reader := range map[string]struct {
		credential string
		allowed    bool
	}{
		"root": {rootToken, true}, "root's session": {routerSessionTokenFor(t, root), true}, "a token with log:read alone": {logsOnlyToken, true},
		"chosen": {chosenToken, true}, "chosen, session": {routerSessionTokenFor(t, chosen), true},
		"admin": {adminToken, false}, "admin's session": {routerSessionTokenFor(t, admin), false}, "deputy": {deputyToken, false}, "deputy's session": {routerSessionTokenFor(t, deputy), false},
	} {
		for _, path := range []string{"/api/log/stat", "/api/log/stat?fast=1", "/api/log/stat?type=2&username=det-alice", "/api/log/stat?fast=1&type=2&username=det-alice",
			"/api/data/?" + hours, "/api/data/?username=det-alice&" + hours, "/api/data/users?" + hours, "/api/data/flow?" + hours, "/api/data/flow?username=det-alice&" + hours} {
			answer := send(reader.credential, http.MethodGet, path, "")
			if reader.allowed {
				assert.Contains(t, answer.Body.String(), `"quota":700`, "%s %s", name, path)
				continue
			}
			assert.Equal(t, http.StatusForbidden, answer.Code, "%s %s", name, path)
			assert.NotContains(t, answer.Body.String(), "700", "%s %s", name, path)
		}
		if name == "a token with log:read alone" {
			continue
		}
		assert.Contains(t, send(reader.credential, http.MethodGet, "/api/log/self/stat", "").Body.String(), `"quota":0`, name)
		for path, own := range map[string]string{"/api/data/self?" + hours: `"data":[]`, "/api/data/flow/self?" + hours: `"data":[]`, "/api/data/perf-metrics/summary": `"success":true`} {
			assert.Contains(t, send(reader.credential, http.MethodGet, path, "").Body.String(), own, "%s %s", name, path)
		}
	}

	// What adds up to them elsewhere is left out, not 0, and what administrators
	// need to work stays.
	const used, requests = 7_700_001, 7_700_002
	require.NoError(t, db.Model(&model.User{}).Where("id IN ?", []int{root, admin, deputy, chosen, alice}).Updates(map[string]any{"quota": 5, "used_quota": used, "request_count": requests}).Error)
	channel := model.Channel{Name: "det-channel", Key: "sk-det", Type: constant.ChannelTypeGemini, Status: common.ChannelStatusEnabled, Group: "default", Models: "gpt-4o", Balance: 5, UsedQuota: used, Tag: common.GetPointer("det-tag")}
	require.NoError(t, db.Create(&channel).Error)
	require.NoError(t, db.Create(&model.Ability{ChannelId: channel.Id, Model: "gpt-4o", Group: "default", Enabled: true}).Error)
	require.NoError(t, db.Create(&model.ChannelQuotaLimit{ChannelId: channel.Id, LimitQuota: used, LimitCount: requests + 1, UsedQuota: used, UsedCount: requests}).Error)
	t.Cleanup(func() { // the limits in memory outlive the database
		_, err := model.SetChannelQuotaLimit(channel.Id, 0, 0, false, "")
		assert.NoError(t, err)
	})
	require.NoError(t, db.Create(&model.EmptyRefund{UserId: alice, Quota: 5, LogCount: 1, Status: model.EmptyRefundStatusGranted, CreatedAt: hour}).Error)
	require.NoError(t, db.Create(&model.FpAuditAccount{UserId: alice, Status: model.FpAuditAccountStatusActive}).Error)
	costly := model.NewLogOther()
	costly.MergePublic(map[string]any{"cache_tokens": 21, "model_ratio": 1.5, "model_price": 0.0014, "matched_tier": "price", "content_parts": []*common.Message{
		common.NewMessage("{{name}} called {{count}} times, cost {{quota}}", map[string]any{"name": "Search", "count": 3, "quota": "$0.0014"}), common.NewMessage("Upstream returned no usage")}})
	costly.MergeAdmin(map[string]any{"use_channel": []string{"5"}, "reject_reason": "claude_stop_reason=refusal", "provider_bill": map[string]any{"quota": 700}})
	require.NoError(t, db.Create(&model.Log{UserId: alice, Username: "det-alice", TokenName: "laptop", ModelName: "gpt-4o", Type: model.LogTypeConsume, CreatedAt: time.Now().Unix() + 1, Quota: 700, PromptTokens: 30, CompletionTokens: 12, UseTime: 9,
		RequestId: "det-5", Content: "Search called 3 times, cost $0.0014, Upstream returned no usage", Other: costly.JSONString()}).Error)
	dataExport := common.DataExportEnabled
	common.DataExportEnabled = true
	model.InvalidatePricingCache()
	t.Cleanup(func() {
		common.DataExportEnabled = dataExport
		model.InvalidatePricingCache()
	})
	channelPath, limitPath := fmt.Sprintf("/api/channel/%d", channel.Id), fmt.Sprintf("/api/channel/%d/quota_limit", channel.Id)
	type fields map[string]any
	for name, reader := range map[string]struct {
		id         int
		credential string
		allowed    bool
	}{
		"root": {root, rootToken, true}, "root's session": {root, routerSessionTokenFor(t, root), true},
		"chosen": {chosen, chosenToken, true}, "chosen, session": {chosen, routerSessionTokenFor(t, chosen), true},
		"admin": {admin, adminToken, false}, "admin's session": {admin, routerSessionTokenFor(t, admin), false}, "deputy": {deputy, deputyToken, false}, "deputy's session": {deputy, routerSessionTokenFor(t, deputy), false},
	} {
		for _, read := range []struct {
			method, path, body string
			at                 []any // the way to the object in data
			shown, totals      fields
		}{
			{path: "/api/channel/?sort_by=used_quota", at: []any{"items", 0}, shown: fields{"balance": 5}, totals: fields{"used_quota": used}},
			{path: "/api/channel/?tag_mode=true", at: []any{"items", 0}, shown: fields{"balance": 5, "tag": "det-tag"}, totals: fields{"used_quota": used}},
			{path: "/api/channel/search?keyword=det-channel", at: []any{"items", 0}, shown: fields{"balance": 5}, totals: fields{"used_quota": used}},
			{path: channelPath, shown: fields{"balance": 5}, totals: fields{"used_quota": used}},
			{method: http.MethodPut, path: "/api/channel/", body: fmt.Sprintf(`{"id":%d,"remark":"seen","used_quota":3}`, channel.Id), shown: fields{"balance": 5, "remark": "seen"}, totals: fields{"used_quota": used}},
			{path: "/api/channel/quota_limits", at: []any{0}, shown: fields{"limit_quota": used, "limit_count": requests + 1, "exhausted": true},
				totals: fields{"used_quota": used, "used_count": requests, "current_used": used, "current_used_count": requests}},
			{method: http.MethodPut, path: limitPath, body: fmt.Sprintf(`{"limit_quota":%d,"limit_count":%d}`, used, requests+1), shown: fields{"limit_quota": used, "exhausted": true},
				totals: fields{"used_quota": used, "used_count": requests, "current_used": used, "current_used_count": requests}},
			{path: channelPath + "/gemini_free_key_usage", at: []any{"keys", 0, "models", 0}, shown: fields{"model": "gpt-4o"}, totals: fields{"rpm_used": 0, "tpm_used": 0, "rpd_used": 0}},
			{path: "/api/user/search?keyword=det-alice", at: []any{"items", 0}, shown: fields{"quota": 5}, totals: fields{"used_quota": used, "request_count": requests}},
			{path: fmt.Sprintf("/api/user/%d", alice), shown: fields{"quota": 5}, totals: fields{"used_quota": used, "request_count": requests}},
			{path: "/api/user/self", shown: fields{"quota": 5, "used_quota": used, "request_count": requests}},
			{path: "/api/models/square_usage", at: []any{0}, shown: fields{"model_name": "gpt-4o"}, totals: fields{"requests": 1, "tokens": 0}},
			{path: "/api/performance/stats", at: []any{"cache_stats"}, shown: fields{"active_disk_files": 0}, totals: fields{"disk_cache_hits": 0, "memory_cache_hits": nil}},
			{path: "/api/fingerprints/admin/audit-accounts", at: []any{0}, shown: fields{"username": "det-alice", "quota": 5}, totals: fields{"used_quota": used}},
			{path: "/api/empty_refund/overview", at: []any{"top_users", 0}, shown: fields{"username": "det-alice", "quota": 5}, totals: fields{"used_before_refunds": used + 5}},
		} {
			answer := send(reader.credential, cmp.Or(read.method, http.MethodGet), read.path, read.body)
			if strings.HasPrefix(read.path, "/api/empty_refund") && reader.id == deputy {
				assert.Equal(t, http.StatusForbidden, answer.Code)
				continue
			}
			var found any
			data(answer, &found)
			for _, step := range read.at {
				if key, ok := step.(string); ok {
					found = found.(map[string]any)[key]
				} else {
					require.NotEmpty(t, found, "%s %s", name, read.path)
					found = found.([]any)[step.(int)]
				}
			}
			require.IsType(t, map[string]any{}, found, "%s %s: %s", name, read.path, answer.Body)
			for field, value := range read.shown {
				assert.EqualValues(t, value, found.(map[string]any)[field], "%s %s %s", name, read.path, field)
			}
			for field, value := range read.totals {
				got, ok := found.(map[string]any)[field]
				assert.Equal(t, reader.allowed, ok, "%s %s %s", name, read.path, field)
				if ok && value != nil {
					assert.EqualValues(t, value, got, "%s %s %s", name, read.path, field)
				}
			}
		}

		// Everybody sees in the list of the users what he used himself.
		var users struct {
			Items []map[string]any `json:"items"`
		}
		data(send(reader.credential, http.MethodGet, "/api/user/?page_size=100&sort_by=used_quota", ""), &users)
		require.NotEmpty(t, users.Items)
		for _, user := range users.Items {
			want := reader.allowed || user["id"] == float64(reader.id)
			for _, field := range []string{"used_quota", "request_count"} {
				_, ok := user[field]
				assert.Equal(t, want, ok, "%s %s of %s", name, field, user["username"])
			}
			assert.Contains(t, user, "quota")
		}
		for _, path := range []string{"/api/fingerprints/admin/passive/summary", "/api/fingerprints/admin/passive/runtime"} {
			assert.Equal(t, !reader.allowed, send(reader.credential, http.MethodGet, path, "").Code == http.StatusForbidden, "%s %s", name, path)
		}

		// The list of the logs has what each request cost. The export of all users'
		// logs has it only for one user.
		for path, whole := range map[string]bool{
			"/api/log/": true, "/api/log/?fast=1": true, "/api/log/export?username=det-alice&" + period: true, "/api/log/export?" + period: reader.allowed,
			"/api/log/export?username=det-alic%25&" + period: reader.allowed, "/api/log/export?model_name=gpt-4o&token_name=laptop&" + period: reader.allowed,
		} {
			line, _, _ := strings.Cut(send(reader.credential, http.MethodGet, path, "").Body.String(), "\n")
			var page struct {
				Data struct {
					Items []map[string]any `json:"items"`
				} `json:"data"`
			}
			require.NoError(t, common.UnmarshalJsonStr(line, &page), line)
			log := map[string]any{}
			if len(page.Data.Items) > 0 {
				log = page.Data.Items[0]
			} else {
				require.NoError(t, common.UnmarshalJsonStr(line, &log), line)
			}
			require.Equal(t, "det-5", log["request_id"], "%s %s", name, path)
			assert.EqualValues(t, 9, log["use_time"])
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log["other"].(string), &other))
			assert.Equal(t, "refusal", other["reject_code"])
			if whole {
				assert.Equal(t, []any{700.0, 30.0, 12.0}, []any{log["quota"], log["prompt_tokens"], log["completion_tokens"]}, "%s %s", name, path)
				assert.Equal(t, "Search called 3 times, cost $0.0014, Upstream returned no usage", log["content"])
				assert.Contains(t, line, "cache_tokens")
				assert.Contains(t, line, "provider_bill")
				continue
			}
			for _, field := range []string{"quota", "prompt_tokens", "completion_tokens"} {
				assert.NotContains(t, log, field, "%s %s", name, path)
			}
			assert.Equal(t, "Upstream returned no usage", log["content"])
			assert.Equal(t, map[string]any{"use_channel": []any{"5"}, "reject_reason": "claude_stop_reason=refusal"}, other["admin_info"])
			for _, text := range []string{"cost", "0.0014", "tokens", "ratio", "price", "700"} {
				assert.NotContains(t, line, text, "%s %s", name, path)
			}
		}
		assert.Contains(t, send(reader.credential, http.MethodGet, "/api/log/self/export?"+period, "").Body.String(), `"success":true`)
	}
	// The rankings are for everybody or for nobody: no administrator gets them for
	// being one.
	setOption := func(value string) {
		common.OptionMapRWMutex.Lock()
		defer common.OptionMapRWMutex.Unlock()
		if common.OptionMap == nil {
			common.OptionMap = map[string]string{}
		}
		common.OptionMap["HeaderNavModules"] = value
	}
	t.Cleanup(func() { setOption("") })
	for modules, code := range map[string]int{`{"rankings":{"enabled":false,"requireAuth":true}}`: http.StatusForbidden, `{"rankings":{"enabled":true,"requireAuth":true}}`: http.StatusOK} {
		setOption(modules)
		for _, credential := range []string{routerSessionTokenFor(t, alice), routerSessionTokenFor(t, admin), routerSessionTokenFor(t, root)} {
			assert.Equal(t, code, send(credential, http.MethodGet, "/api/rankings?period=today", "").Code, modules)
		}
	}

	// Root deletes alice's records and switches her off. The console says so in the
	// audit log.
	assert.JSONEq(t, `{"success":true,"message":"","data":{"deleted":3}}`, send(rootToken, http.MethodDelete, ofUser(alice)+"/records", "").Body.String())
	assert.Equal(t, http.StatusNotFound, send(rootToken, http.MethodGet, list+"/by_request/det-1", "").Code)
	assert.Equal(t, http.StatusOK, send(rootToken, http.MethodGet, list+"/by_request/det-3", "").Code)
	data(send(rootToken, http.MethodPut, ofUser(alice), `{"enabled":false}`), &state)
	assert.Equal(t, model.RequestDetailUserState{UserId: alice, Username: "det-alice"}, state)
	assert.False(t, model.RequestDetailEnabled(alice))
	assert.True(t, model.RequestDetailEnabled(admin))
	var audited []string
	require.NoError(t, db.Model(&model.AuditLog{}).Where("user_id = ? AND action LIKE ?", root, "user.request_detail%").Order("created_at, id").Pluck("content", &audited).Error)
	assert.Equal(t, []string{
		fmt.Sprintf("Turned on detailed logs of user det-alice (ID: %d)", alice), fmt.Sprintf("Turned on detailed logs of user det-alice (ID: %d)", alice), fmt.Sprintf("Turned on detailed logs of user det-admin (ID: %d)", admin),
		fmt.Sprintf("Deleted 3 detailed logs of user det-alice (ID: %d)", alice), fmt.Sprintf("Turned off detailed logs of user det-alice (ID: %d)", alice),
	}, audited)
	assert.NotContains(t, send(aliceToken, http.MethodGet, "/api/audit/self", "").Body.String(), "detailed logs")

	// A deleted account takes its records along.
	_, err := model.HardDeleteUserById(admin)
	require.NoError(t, err)
	assert.JSONEq(t, `{"success":true,"message":"","data":[]}`, send(rootToken, http.MethodGet, list+"/users", "").Body.String())
	assert.Equal(t, http.StatusNotFound, send(rootToken, http.MethodGet, list+"/by_request/det-3", "").Code)
}
