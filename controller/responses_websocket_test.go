package controller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var responsesWSTestUserSequence atomic.Int64

// TestMain runs the package with the passive usage observer registered at
// sampling rate 1.0 when FP_TEST_OBSERVER=1, so the whole suite proves that
// observing every reply changes no response, settlement or log.
//
// Without dashboard data the price list does not read the usage it is ordered
// by. That happens in the background, and would go on after a test has put its
// database away. The tests that need the data turn it on.
func TestMain(m *testing.M) {
	common.DataExportEnabled = false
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

// responsesWSObservations records the passive usage observations of the
// "ws-billing" model, so a test can hold them against its settlements.
type responsesWSObservations struct {
	mu       sync.Mutex
	observed []relaycommon.UsageObservation
}

func (r *responsesWSObservations) Sample(publicModel string) (bool, bool) {
	return publicModel == "ws-billing", false
}

func (r *responsesWSObservations) Observe(s relaycommon.UsageObservation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observed = append(r.observed, s)
}

func (r *responsesWSObservations) all() []relaycommon.UsageObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.observed)
}

// observeResponsesWS registers a recorder with the observation switched on,
// or no observer with it switched off, for one test, and restores the
// observer and switch it replaced when the test ends.
func observeResponsesWS(t *testing.T, observed bool) *responsesWSObservations {
	t.Helper()
	recorder := &responsesWSObservations{}
	var observer service.RelayUsageObserver
	if observed {
		observer = recorder
	}
	previous := service.RegisterRelayUsageObserver(observer)
	previousEnabled := relaycommon.UsageObservationEnabled()
	relaycommon.SetUsageObservationEnabled(observed)
	t.Cleanup(func() {
		service.RegisterRelayUsageObserver(previous)
		relaycommon.SetUsageObservationEnabled(previousEnabled)
	})
	return recorder
}

func setupResponsesWSRequestTest(t *testing.T) (*model.User, *model.Token) {
	t.Helper()
	// Rate-limit and credential refusals render their message through i18n.
	require.NoError(t, i18n.Init())
	previousDB := model.DB
	previousLogDB := model.LOG_DB
	previousType := common.MainDatabaseType()
	previousLogType := common.LogDatabaseType()
	previousRedis := common.RedisEnabled
	previousRDB := common.RDB
	previousMaster, previousMemory, previousSQLite := common.IsMasterNode, common.MemoryCacheEnabled, common.SQLitePath
	previousEnabled := setting.ModelRequestRateLimitEnabled
	previousDuration := setting.ModelRequestRateLimitDurationMinutes
	previousTotal := setting.ModelRequestRateLimitCount
	previousSuccess := setting.ModelRequestRateLimitSuccessCount
	setting.ModelRequestRateLimitMutex.Lock()
	previousGroups := setting.ModelRequestRateLimitGroup
	setting.ModelRequestRateLimitGroup = nil
	setting.ModelRequestRateLimitMutex.Unlock()
	t.Setenv("SQL_DSN", os.Getenv("TEST_RESPONSES_SQL_DSN"))
	t.Setenv("LOG_SQL_DSN", os.Getenv("TEST_RESPONSES_LOG_SQL_DSN"))
	common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled = false, false, false
	common.SQLitePath = filepath.Join(t.TempDir(), "responses.db")
	require.NoError(t, model.InitDB())
	db := model.DB
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	// A separate test log database needs the gateway's own initialization,
	// including the ClickHouse log table that GORM cannot create.
	common.IsMasterNode = os.Getenv("LOG_SQL_DSN") != ""
	err = model.InitLogDB()
	common.IsMasterNode = false
	require.NoError(t, err)
	if model.LOG_DB != db {
		logSQL, err := model.LOG_DB.DB()
		require.NoError(t, err)
		logSQL.SetMaxOpenConns(1)
		t.Cleanup(func() { require.NoError(t, logSQL.Close()) })
	}
	setting.ModelRequestRateLimitEnabled = false
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		model.DB = previousDB
		model.LOG_DB = previousLogDB
		common.SetDatabaseTypes(previousType, previousLogType)
		common.RedisEnabled = previousRedis
		common.RDB = previousRDB
		common.IsMasterNode, common.MemoryCacheEnabled, common.SQLitePath = previousMaster, previousMemory, previousSQLite
		setting.ModelRequestRateLimitEnabled = previousEnabled
		setting.ModelRequestRateLimitDurationMinutes = previousDuration
		setting.ModelRequestRateLimitCount = previousTotal
		setting.ModelRequestRateLimitSuccessCount = previousSuccess
		setting.ModelRequestRateLimitMutex.Lock()
		setting.ModelRequestRateLimitGroup = previousGroups
		setting.ModelRequestRateLimitMutex.Unlock()
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}))
	// The shared in-memory limiters outlive each database fixture. Give every
	// user and token a bucket of its own, including when the tests run with -count.
	user := &model.User{Id: 5062000 + int(responsesWSTestUserSequence.Add(1)), Username: "responses-ws-user", Status: common.UserStatusEnabled, Group: "default", Quota: 1000, AuthVersion: 1}
	require.NoError(t, db.Create(user).Error)
	token := &model.Token{Id: user.Id, UserId: user.Id, Key: "responseswstoken", Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: 100}
	require.NoError(t, db.Create(token).Error)
	t.Cleanup(func() {
		require.NoError(t, db.Unscoped().Delete(token).Error)
		require.NoError(t, db.Unscoped().Delete(user).Error)
	})
	return user, token
}

func newResponsesWSTestRunner(t *testing.T, token *model.Token) (relay.ResponsesWSRequestRunner, *http.Request) {
	t.Helper()
	var runner relay.ResponsesWSRequestRunner
	engine := gin.New()
	require.NoError(t, engine.SetTrustedProxies([]string{"127.0.0.1"}))
	engine.GET("/v1/responses", middleware.TokenAuth(), func(c *gin.Context) {
		runner = newResponsesWSRequestRunner(c)
	})
	request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer sk-"+token.Key)
	request.Header.Set("X-Forwarded-For", "203.0.113.8")
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Key", "handshake-key")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Extensions", "permessage-deflate")
	request.Header.Set("Sec-WebSocket-Protocol", "responses")
	request.Header.Set("Content-Length", "99")
	request.Header.Set("Content-Encoding", "gzip")
	request.Header.Set("X-Application-Header", "preserved")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	require.NotNil(t, runner)
	return runner, request
}

// admitResponsesWSEvent admits an event without naming a model, so no
// per-model rule applies to it.
func admitResponsesWSEvent(*gin.Context) *types.NewAPIError { return nil }

// admitResponsesWSModel admits an event for model, as the relay does for an
// event its connection and token allow.
func admitResponsesWSModel(model string) func(*gin.Context) *types.NewAPIError {
	return func(c *gin.Context) *types.NewAPIError {
		common.SetContextKey(c, constant.ContextKeyOriginalModel, model)
		return nil
	}
}

func TestResponsesWSRequestRunnerRefreshesBillingContextAndCleansBody(t *testing.T) {
	user, token := setupResponsesWSRequestTest(t)
	allowedIP := "203.0.113.8"
	require.NoError(t, model.DB.Model(token).Update("allow_ips", allowedIP).Error)
	runner, handshake := newResponsesWSTestRunner(t, token)
	// A later upstream header mutation must not replace the client's credential.
	handshake.Header.Set("Authorization", "Bearer upstream-secret")
	handshake.Header.Set("X-Forwarded-For", "198.51.100.99")
	var storage common.BodyStorage
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"first"}`))
	require.Nil(t, runner(request, "ws-first", admitResponsesWSEvent, func(c *gin.Context) *types.NewAPIError {
		assert.Equal(t, user.Id, c.GetInt("id"))
		assert.Equal(t, 100, c.GetInt("token_quota"))
		assert.Equal(t, "203.0.113.8", c.ClientIP())
		assert.Equal(t, "ws-first", c.GetString(common.RequestIdKey))
		assert.Equal(t, "ws-first", c.Request.Context().Value(common.RequestIdKey))
		for _, header := range []string{"Connection", "Upgrade", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Extensions", "Sec-WebSocket-Protocol", "Content-Length", "Content-Encoding"} {
			assert.Empty(t, c.GetHeader(header))
		}
		assert.Equal(t, "preserved", c.GetHeader("X-Application-Header"))
		c.Set("previous_turn", true)
		var err error
		storage, err = common.GetBodyStorage(c)
		require.NoError(t, err)
		data, err := storage.Bytes()
		require.NoError(t, err)
		assert.JSONEq(t, `{"input":"first"}`, string(data))
		return nil
	}))
	_, err := storage.Bytes()
	assert.ErrorIs(t, err, common.ErrStorageClosed)
	require.NoError(t, model.DB.Model(token).Updates(map[string]any{
		"remain_quota": 2, "model_limits_enabled": true, "model_limits": "gpt-5.1",
	}).Error)
	require.NoError(t, model.DB.Model(user).Updates(map[string]any{
		"group": "updated", "setting": `{"billing_preference":"wallet_only"}`,
	}).Error)
	request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"second"}`))
	require.Nil(t, runner(request, "ws-second", admitResponsesWSEvent, func(c *gin.Context) *types.NewAPIError {
		assert.Equal(t, 2, c.GetInt("token_quota"))
		assert.True(t, c.GetBool("token_model_limit_enabled"))
		modelLimits, _ := c.Get("token_model_limit")
		assert.Equal(t, map[string]bool{"gpt-5.1": true}, modelLimits)
		assert.Equal(t, "updated", common.GetContextKeyString(c, constant.ContextKeyUsingGroup))
		userSetting, ok := common.GetContextKeyType[dto.UserSetting](c, constant.ContextKeyUserSetting)
		require.True(t, ok)
		assert.Equal(t, "wallet_only", userSetting.BillingPreference)
		assert.Equal(t, "ws-second", c.GetString(common.RequestIdKey))
		_, leaked := c.Get("previous_turn")
		assert.False(t, leaked)
		_, leaked = c.Get(common.KeyBodyStorage)
		assert.False(t, leaked)
		return nil
	}))
}

func TestResponsesWSRequestRunnerRejectsRevokedCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		update func(*testing.T, *model.User, *model.Token)
	}{
		{name: "disabled token", status: http.StatusUnauthorized, update: func(t *testing.T, _ *model.User, token *model.Token) {
			require.NoError(t, model.DB.Model(token).Update("status", common.TokenStatusDisabled).Error)
		}},
		{name: "expired token", status: http.StatusUnauthorized, update: func(t *testing.T, _ *model.User, token *model.Token) {
			require.NoError(t, model.DB.Model(token).Update("expired_time", time.Now().Add(-time.Minute).Unix()).Error)
		}},
		{name: "exhausted token", status: http.StatusUnauthorized, update: func(t *testing.T, _ *model.User, token *model.Token) {
			require.NoError(t, model.DB.Model(token).Update("remain_quota", 0).Error)
		}},
		{name: "disabled user", status: http.StatusForbidden, update: func(t *testing.T, user *model.User, _ *model.Token) {
			require.NoError(t, model.DB.Model(user).Update("status", common.UserStatusDisabled).Error)
		}},
		{name: "deleted token", status: http.StatusUnauthorized, update: func(t *testing.T, _ *model.User, token *model.Token) {
			require.NoError(t, model.DB.Delete(token).Error)
		}},
		{name: "changed IP restriction", status: http.StatusForbidden, update: func(t *testing.T, _ *model.User, token *model.Token) {
			require.NoError(t, model.DB.Model(token).Update("allow_ips", "198.51.100.0/24").Error)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, token := setupResponsesWSRequestTest(t)
			runner, _ := newResponsesWSTestRunner(t, token)
			require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "before", admitResponsesWSEvent, func(*gin.Context) *types.NewAPIError { return nil }))
			tc.update(t, user, token)
			called := false
			apiError := runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "after", admitResponsesWSEvent, func(*gin.Context) *types.NewAPIError {
				called = true
				return nil
			})
			require.NotNil(t, apiError)
			assert.Equal(t, tc.status, apiError.StatusCode)
			assert.False(t, called)
			assert.NotContains(t, apiError.Error(), token.Key)
		})
	}
}

func TestResponsesWSRequestRunnerUsesExistingMemoryRateLimit(t *testing.T) {
	require.NoError(t, i18n.Init())
	_, token := setupResponsesWSRequestTest(t)
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 1
	setting.ModelRequestRateLimitCount = 1
	setting.ModelRequestRateLimitSuccessCount = 100
	runner, _ := newResponsesWSTestRunner(t, token)
	called := 0
	handle := func(*gin.Context) *types.NewAPIError { called++; return nil }
	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "first", admitResponsesWSEvent, handle))
	apiError := runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "limited", admitResponsesWSEvent, handle)
	require.NotNil(t, apiError)
	assert.Equal(t, http.StatusTooManyRequests, apiError.StatusCode)
	message := i18n.Translate("", i18n.MsgRateLimitTotalReached, map[string]any{"Minutes": 1, "Max": 1})
	assert.Equal(t, common.MessageWithRequestId(message, "limited"), apiError.Error())
	assert.Equal(t, 1, called)
}

// Each response.create event counts against the rate limit of the API key, not
// only the connection.
func TestResponsesWSRequestRunnerAppliesTheTokenRateLimit(t *testing.T) {
	_, token := setupResponsesWSRequestTest(t)
	require.NoError(t, model.DB.Model(token).Updates(map[string]any{"rate_limit_count": 1, "rate_limit_minutes": 2}).Error)
	runner, _ := newResponsesWSTestRunner(t, token)
	called := 0
	handle := func(*gin.Context) *types.NewAPIError { called++; return nil }
	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "first", admitResponsesWSEvent, handle))
	apiError := runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "limited", admitResponsesWSEvent, handle)
	require.NotNil(t, apiError)
	assert.Equal(t, http.StatusTooManyRequests, apiError.StatusCode)
	// The wait is in whole seconds, and one may pass between the two events.
	var messages []string
	for _, seconds := range []int{120, 119} {
		message := i18n.Translate("", i18n.MsgTokenRateLimitReached, map[string]any{"Minutes": 2, "Max": 1, "Seconds": seconds})
		messages = append(messages, common.MessageWithRequestId(message, "limited"))
	}
	assert.Contains(t, messages, apiError.Error())
	assert.Equal(t, 1, called)
}

// Each response.create event runs the per-model limit of the model its
// admission names, like an HTTP request after Distribute.
func TestResponsesWSRequestRunnerAppliesPerModelRateLimit(t *testing.T) {
	require.NoError(t, i18n.Init())
	_, token := setupResponsesWSRequestTest(t)
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 1
	setting.ModelRequestRateLimitCount = 0
	setting.ModelRequestRateLimitSuccessCount = 100
	previousModels := setting.ModelRequestRateLimitModel2JSONString()
	t.Cleanup(func() { require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(previousModels)) })
	require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(`{"gpt-5.1": {"duration_minutes": 2, "total_count": 1, "success_count": 0}}`))
	runner, _ := newResponsesWSTestRunner(t, token)
	called := 0
	handle := func(*gin.Context) *types.NewAPIError { called++; return nil }

	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "first", admitResponsesWSModel("gpt-5.1"), handle))
	apiError := runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "limited", admitResponsesWSModel("gpt-5.1"), handle)
	require.NotNil(t, apiError)
	assert.Equal(t, http.StatusTooManyRequests, apiError.StatusCode)
	message := i18n.Translate("", i18n.MsgModelRateLimitTotalReached, map[string]any{"Model": "gpt-5.1", "Minutes": 2, "Max": 1})
	assert.Equal(t, common.MessageWithRequestId(message, "limited"), apiError.Error())
	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "other model", admitResponsesWSModel("gpt-5.1-mini"), handle))
	assert.Equal(t, 2, called)
}

// A prefix rule limits each response.create event of every model it matches,
// as it limits HTTP requests.
func TestResponsesWSRequestRunnerAppliesPrefixModelRateLimit(t *testing.T) {
	require.NoError(t, i18n.Init())
	_, token := setupResponsesWSRequestTest(t)
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 1
	setting.ModelRequestRateLimitCount = 0
	setting.ModelRequestRateLimitSuccessCount = 100
	previousModels := setting.ModelRequestRateLimitModel2JSONString()
	t.Cleanup(func() { require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(previousModels)) })
	require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(`{"[按次]": {"duration_minutes": 2, "total_count": 1, "success_count": 0, "match": "prefix", "shared": true}}`))
	runner, _ := newResponsesWSTestRunner(t, token)
	called := 0
	handle := func(*gin.Context) *types.NewAPIError { called++; return nil }

	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "first", admitResponsesWSModel("[按次]gpt-5.1"), handle))
	apiError := runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "limited", admitResponsesWSModel("[按次]gpt-5.1-mini"), handle)
	require.NotNil(t, apiError)
	assert.Equal(t, http.StatusTooManyRequests, apiError.StatusCode)
	message := i18n.Translate("", i18n.MsgModelRuleSharedTotalReached, map[string]any{"Model": "[按次]gpt-5.1-mini", "Rule": "[按次]*", "Minutes": 2, "Max": 1})
	assert.Equal(t, common.MessageWithRequestId(message, "limited"), apiError.Error())
	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "untagged", admitResponsesWSModel("gpt-5.1"), handle))
	assert.Equal(t, 2, called)
}

// An event the connection or its token rejects never reaches the per-model
// limit, as on HTTP, where Distribute rejects such a request first: events for
// another model than the one the connection is locked to keep getting 400 and
// do not use up that model's rule.
func TestResponsesWebSocketRejectedEventsDoNotUseTheModelRateLimit(t *testing.T) {
	require.NoError(t, i18n.Init())
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		completed := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"ws-billing","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(completed))) {
			return
		}
		_, _, _ = ws.ReadMessage()
	})
	// The total count runs on the memory limiter: the Redis token bucket binds
	// to the first Redis client of the process.
	common.RedisEnabled = false
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 1
	setting.ModelRequestRateLimitCount = 0
	setting.ModelRequestRateLimitSuccessCount = 100
	previousModels := setting.ModelRequestRateLimitModel2JSONString()
	t.Cleanup(func() { require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(previousModels)) })
	require.NoError(t, setting.UpdateModelRequestRateLimitModelByJSONString(`{"other-model": {"duration_minutes": 1, "total_count": 1, "success_count": 0}}`))

	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	require.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
	for range 2 {
		require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"other-model","input":"hi"}`)))
		rejected := readResponsesWSTestEvent(t, fixture.client)
		assert.Equal(t, float64(http.StatusBadRequest), rejected["status"], "%v", rejected)
	}
}

func TestResponsesWSRequestRunnerSharesRedisSuccessLimitWithHTTP(t *testing.T) {
	_, token := setupResponsesWSRequestTest(t)
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	common.RedisEnabled = true
	common.RDB = client
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 1
	setting.ModelRequestRateLimitCount = 0
	setting.ModelRequestRateLimitSuccessCount = 1
	runner, _ := newResponsesWSTestRunner(t, token)
	failed := types.NewErrorWithStatusCode(errors.New("invalid input"), types.ErrorCodeInvalidRequest, http.StatusBadRequest)
	assert.Same(t, failed, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "failed", admitResponsesWSEvent, func(*gin.Context) *types.NewAPIError { return failed }))
	require.Nil(t, runner(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), "successful", admitResponsesWSEvent, func(*gin.Context) *types.NewAPIError { return nil }))
	engine := gin.New()
	called := false
	engine.POST("/v1/responses", middleware.TokenAuth(), middleware.ModelRequestRateLimit(), func(c *gin.Context) { called = true })
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	request.Header.Set("Authorization", "Bearer sk-"+token.Key)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusTooManyRequests, response.Code)
	assert.False(t, called)
}

type responsesWSBillingTest struct {
	httpUpstream http.HandlerFunc
	// httpRelayed, when set, inspects the gateway context after an HTTP relay.
	httpRelayed  func(*gin.Context)
	httpDone     chan struct{}
	user         *model.User
	token        *model.Token
	channel      *model.Channel
	client       *websocket.Conn
	done         chan struct{}
	upstreamDone chan struct{}
	connections  atomic.Int32
	gatewayURL   string
}

func (fixture *responsesWSBillingTest) closeAndWait(t *testing.T) {
	t.Helper()
	_ = fixture.client.Close()
	select {
	case <-fixture.done:
	case <-time.After(3 * time.Second):
		t.Error("gateway handler did not stop after closing its client")
	}
	if fixture.connections.Load() > 0 {
		select {
		case <-fixture.upstreamDone:
		case <-time.After(3 * time.Second):
			t.Error("upstream connection was not closed")
		}
	}
	// Health classification is synchronous at the request boundary; only the
	// Redis write is asynchronous, see waitPerfCounters.
}

// waitPerfCounters waits for the asynchronous health samples of the fixture
// model to reach wantRequests and returns the request and success counters.
func waitPerfCounters(t *testing.T, wantRequests int64) (requests, successes int64) {
	t.Helper()
	require.Eventually(t, func() bool {
		requests, successes = 0, 0
		keys, err := common.RDB.Keys(context.Background(), "perf:ws-billing:*").Result()
		if err != nil {
			return false
		}
		for _, key := range keys {
			n, _ := common.RDB.HGet(context.Background(), key, "req").Int64()
			requests += n
			n, _ = common.RDB.HGet(context.Background(), key, "ok").Int64()
			successes += n
		}
		return requests >= wantRequests
	}, 3*time.Second, 10*time.Millisecond)
	return requests, successes
}

func newResponsesWSBillingTest(t *testing.T, expression string, handle func(*websocket.Conn, *http.Request), httpEvents ...string) *responsesWSBillingTest {
	t.Helper()
	user, token := setupResponsesWSRequestTest(t)
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	previousBatch, previousLogs, previousCount, previousQuota := common.BatchUpdateEnabled, common.LogConsumeEnabled, constant.CountToken, common.QuotaPerUnit
	common.BatchUpdateEnabled, common.LogConsumeEnabled, constant.CountToken, common.QuotaPerUnit = false, true, false, 500000
	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		switch key {
		case "billing_setting.billing_mode", "billing_setting.billing_expr", "group_ratio_setting.group_ratio", "perf_metrics_setting.enabled":
			saved[key] = value
		}
		return nil
	}))
	t.Cleanup(func() {
		common.BatchUpdateEnabled, common.LogConsumeEnabled, constant.CountToken, common.QuotaPerUnit = previousBatch, previousLogs, previousCount, previousQuota
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
	})
	expressions, err := common.Marshal(map[string]string{"ws-billing": expression})
	require.NoError(t, err)
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode":    `{"ws-billing":"tiered_expr"}`,
		"billing_setting.billing_expr":    string(expressions),
		"group_ratio_setting.group_ratio": `{"default":1}`,
		"perf_metrics_setting.enabled":    "true",
	}))
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Ability{}))
	if model.LOG_DB == model.DB {
		require.NoError(t, model.LOG_DB.AutoMigrate(&model.Log{}))
	}
	require.NoError(t, model.DB.Model(user).Updates(map[string]any{"quota": 100000, "setting": `{"billing_preference":"wallet_only"}`}).Error)
	require.NoError(t, model.DB.Model(token).Update("remain_quota", 3000).Error)

	fixture := &responsesWSBillingTest{user: user, token: token, done: make(chan struct{}), upstreamDone: make(chan struct{}), httpDone: make(chan struct{}, 1)}
	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	common.RDB, common.RedisEnabled = redisClient, true
	t.Cleanup(func() { require.NoError(t, redisClient.Close()) })
	var upstreamClosed sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			if fixture.httpUpstream != nil {
				fixture.httpUpstream(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, event := range httpEvents {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		fixture.connections.Add(1)
		defer ws.Close()
		defer upstreamClosed.Do(func() { close(fixture.upstreamDone) })
		handle(ws, r)
	}))
	t.Cleanup(upstream.Close)
	channel := &model.Channel{Name: "responses-ws-upstream", Key: "upstream-first\nupstream-second", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: "ws-billing", BaseURL: &upstream.URL,
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}}
	modelMapping := `{"ws-billing":"gpt-4o"}`
	channel.ModelMapping = &modelMapping
	channel.SetSetting(dto.ChannelSettings{ResponsesWebSocketEnabled: true})
	channel.SetOtherSettings(dto.ChannelOtherSettings{AllowServiceTier: true})
	require.NoError(t, model.DB.Create(channel).Error)
	fixture.channel = channel
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "ws-billing", Group: "default", Enabled: true}).Error)
	t.Cleanup(func() {
		require.NoError(t, model.LOG_DB.Where("token_id = ?", token.Id).Delete(&model.Log{}).Error)
		require.NoError(t, model.DB.Where("channel_id = ?", channel.Id).Delete(&model.Ability{}).Error)
		require.NoError(t, model.DB.Delete(channel).Error)
	})
	engine := gin.New()
	engine.GET("/v1/responses", middleware.TokenAuth(), func(c *gin.Context) {
		defer close(fixture.done)
		c.Set(common.RequestIdKey, "responses-ws-billing")
		ResponsesWebSocket(c)
	})
	engine.POST("/v1/responses", middleware.TokenAuth(), middleware.ModelRequestRateLimit(), middleware.Distribute(), func(c *gin.Context) {
		defer func() { fixture.httpDone <- struct{}{} }()
		c.Set(common.RequestIdKey, "responses-http-billing")
		Relay(c, types.RelayFormatOpenAIResponses)
		if fixture.httpRelayed != nil {
			fixture.httpRelayed(c)
		}
	})
	gateway := httptest.NewServer(engine)
	fixture.gatewayURL = gateway.URL
	t.Cleanup(gateway.Close)
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+"/v1/responses", http.Header{"Authorization": []string{"Bearer sk-" + token.Key}})
	require.NoError(t, err)
	fixture.client = client
	t.Cleanup(func() { fixture.closeAndWait(t) })
	return fixture
}

func TestResponsesInterruptedStreamHealth(t *testing.T) {
	for _, scenario := range []string{"websocket timeout", "sse timeout", "sse upstream eof", "sse client cancel"} {
		t.Run(scenario, func(t *testing.T) {
			events := []string{`{"type":"response.created","response":{"id":"partial","status":"in_progress"}}`, `{"type":"response.output_text.delta","delta":"hello"}`}
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
				if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
					return
				}
				for _, event := range events {
					if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
						return
					}
				}
				_, _, _ = ws.ReadMessage()
			})
			constant.StreamingTimeout = 1
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, event := range events {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
				}
				w.(http.Flusher).Flush()
				if scenario == "sse upstream eof" {
					return
				}
				<-r.Context().Done()
			}
			if scenario == "websocket timeout" {
				require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hello"}`)))
				assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
				assert.Equal(t, "response.output_text.delta", readResponsesWSTestEvent(t, fixture.client)["type"])
				_, _, err := fixture.client.ReadMessage()
				require.Error(t, err, "idle timeout closes the incomplete stream")
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello","stream":true}`))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
				request.Header.Set("Content-Type", "application/json")
				response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
				require.NoError(t, err)
				if scenario == "sse client cancel" {
					reader := bufio.NewReader(response.Body)
					for {
						line, err := reader.ReadString('\n')
						require.NoError(t, err)
						if strings.Contains(line, "response.output_text.delta") {
							break
						}
					}
					cancel()
				} else {
					// The cut stream ends with one error event after the
					// delivered events, not with a silent close.
					body, err := io.ReadAll(response.Body)
					require.NoError(t, err)
					assert.Equal(t, 1, strings.Count(string(body), "event: error\n"), string(body))
					assert.True(t, strings.HasSuffix(string(body), "event: error\n"+`data: {"code":"upstream_stream_interrupted","message":"upstream stream ended before the response was complete (request id: responses-http-billing)","param":"","type":"error"}`+"\n\n"), string(body))
					assert.Equal(t, 1, strings.Count(string(body), "event: response.output_text.delta\n"), "delivered output is never retried")
				}
				require.NoError(t, response.Body.Close())
				select {
				case <-fixture.httpDone:
				case <-time.After(3 * time.Second):
					t.Fatal("interrupted SSE request did not finish")
				}
			}
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, []int{1000})
			if scenario != "websocket timeout" {
				var logs []model.Log
				require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeConsume).Find(&logs).Error)
				require.Len(t, logs, 1)
				var other map[string]any
				require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
				stream := other["stream_status"].(map[string]any)
				if scenario == "sse client cancel" {
					assert.NotContains(t, stream, "response_status", "a client that left is not reported as an upstream cut")
					// The upstream read fails with the client's cancellation
					// as well; it must not be logged as a scanner error.
					assert.Equal(t, "client_gone", stream["end_reason"])
				} else {
					assert.Equal(t, "failed", stream["response_status"])
				}
			}
			if scenario == "sse client cancel" {
				keys, err := common.RDB.Keys(context.Background(), "perf:ws-billing:*").Result()
				require.NoError(t, err)
				assert.Empty(t, keys, "client cancellation must not affect model health")
				return
			}
			// The upstream answered before it was cut: a successful call.
			requests, successes := waitPerfCounters(t, 1)
			assert.Equal(t, int64(1), requests)
			assert.Equal(t, int64(1), successes)
		})
	}
}

// A client that gives up on a slow non-stream request takes the upstream
// request with it: the upstream connection closes at once, no other channel
// is tried, the channel is not blamed and the reservation is refunded.
func TestResponsesClientCancelAbortsUpstreamRequest(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {})
	previousRetries, previousErrorLog := common.RetryTimes, constant.ErrorLogEnabled
	common.RetryTimes, constant.ErrorLogEnabled = 2, true
	t.Cleanup(func() { common.RetryTimes, constant.ErrorLogEnabled = previousRetries, previousErrorLog })
	// A second channel the relay could switch to.
	second := &model.Channel{Name: "responses-ws-second", Key: "upstream-third", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: "ws-billing", BaseURL: fixture.channel.BaseURL}
	require.NoError(t, model.DB.Create(second).Error)
	require.NoError(t, model.DB.Create(&model.Ability{ChannelId: second.Id, Model: "ws-billing", Group: "default", Enabled: true}).Error)
	t.Cleanup(func() {
		require.NoError(t, model.DB.Where("channel_id = ?", second.Id).Delete(&model.Ability{}).Error)
		require.NoError(t, model.DB.Delete(second).Error)
	})

	var upstreamRequests atomic.Int32
	reserved, upstreamClosed, testDone := make(chan int, 1), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(testDone) })
	fixture.httpUpstream = func(_ http.ResponseWriter, r *http.Request) {
		// net/http notices a closed connection only after the body is read.
		_, _ = io.ReadAll(r.Body)
		if upstreamRequests.Add(1) > 1 {
			return
		}
		var token model.Token
		if assert.NoError(t, model.DB.First(&token, fixture.token.Id).Error) {
			reserved <- token.RemainQuota
		}
		select {
		case <-r.Context().Done():
			close(upstreamClosed)
		case <-testDone:
		}
	}
	var usedChannels []string
	var events []service.PolicyEvent
	fixture.httpRelayed = func(c *gin.Context) {
		usedChannels = c.GetStringSlice("use_channel")
		events = service.RequestPolicy(c).Events()
	}

	ctx, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello"}`))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	request.Header.Set("Content-Type", "application/json")
	clientErr := make(chan error, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		clientErr <- err
	}()
	select {
	case quota := <-reserved:
		assert.Equal(t, 2000, quota, "the request reserved quota before contacting upstream")
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not receive the request")
	}
	disconnect()
	require.ErrorIs(t, <-clientErr, context.Canceled)
	select {
	case <-upstreamClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("the upstream request stayed open after the client left")
	}
	select {
	case <-fixture.httpDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the abandoned request did not finish")
	}

	assert.Equal(t, int32(1), upstreamRequests.Load())
	assert.Len(t, usedChannels, 1, "no other channel is tried for a client that left")
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	assert.Equal(t, service.PolicyDecision{Action: "stop", Reason: "client_gone", Source: "client"}, last.Decision)
	assert.Equal(t, "unchanged", last.Health)
	var errorLogs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeError).Count(&errorLogs).Error)
	assert.Zero(t, errorLogs, "the channel is not blamed for the client leaving")
	// The refund runs asynchronously and restores the token last.
	require.Eventually(t, func() bool {
		var token model.Token
		return model.DB.First(&token, fixture.token.Id).Error == nil && token.RemainQuota == 3000
	}, 3*time.Second, 10*time.Millisecond, "the reservation is refunded")
	assertResponsesWSAccounting(t, fixture, nil)
	keys, err := common.RDB.Keys(context.Background(), "perf:ws-billing:*").Result()
	require.NoError(t, err)
	assert.Empty(t, keys, "client cancellation must not affect model health")
}

// A WebSocket client that closes while the upstream dial is still pending
// cancels the dial itself: the channel is not blamed and the reservation is
// refunded.
func TestResponsesWebSocketClientLeavingDuringDialDoesNotBlameChannel(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {})
	previousRetries, previousErrorLog := common.RetryTimes, constant.ErrorLogEnabled
	common.RetryTimes, constant.ErrorLogEnabled = 2, true
	t.Cleanup(func() { common.RetryTimes, constant.ErrorLogEnabled = previousRetries, previousErrorLog })
	// The upstream accepts the connection but never answers the TLS
	// handshake, so the dial waits until it is cancelled.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			select {
			case accepted <- conn:
			default:
				_ = conn.Close()
			}
		}
	}()
	require.NoError(t, model.DB.Model(fixture.channel).Update("base_url", "https://"+listener.Addr().String()).Error)

	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hello"}`)))
	select {
	case conn := <-accepted:
		t.Cleanup(func() { _ = conn.Close() })
	case <-time.After(3 * time.Second):
		t.Fatal("the upstream dial did not start")
	}
	fixture.closeAndWait(t)

	var errorLogs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeError).Count(&errorLogs).Error)
	assert.Zero(t, errorLogs, "the channel is not blamed for the client leaving")
	// The refund runs asynchronously and restores the token last.
	require.Eventually(t, func() bool {
		var token model.Token
		return model.DB.First(&token, fixture.token.Id).Error == nil && token.RemainQuota == 3000
	}, 3*time.Second, 10*time.Millisecond, "the reservation is refunded")
	assertResponsesWSAccounting(t, fixture, nil)
}

func readResponsesWSTestEvent(t *testing.T, client *websocket.Conn) map[string]any {
	t.Helper()
	require.NoError(t, client.SetReadDeadline(time.Now().Add(3*time.Second)))
	_, data, err := client.ReadMessage()
	require.NoError(t, err)
	var event map[string]any
	require.NoError(t, common.Unmarshal(data, &event))
	return event
}

// recordRequestDetails switches the detailed logs of a user on for the test.
func recordRequestDetails(t *testing.T, userId int) {
	t.Helper()
	require.NoError(t, model.DB.AutoMigrate(&model.RequestDetailUser{}, &model.RequestDetail{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	require.NoError(t, model.SetRequestDetail(userId, true))
	t.Cleanup(func() { assert.NoError(t, model.SetRequestDetail(userId, false)) })
}

func TestResponsesWebSocketFirstResponseTimeExcludesMetadataEvents(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"resp_ttft","status":"in_progress"}}`,
			`{"type":"response.in_progress","response":{"id":"resp_ttft","status":"in_progress"}}`,
		} {
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
				return
			}
		}
		time.Sleep(120 * time.Millisecond)
		for _, event := range []string{
			`{"type":"response.output_text.delta","delta":"hello"}`,
			`{"type":"response.completed","response":{"id":"resp_ttft","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}}`,
		} {
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
				return
			}
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hello","store":false}`)))
	for _, want := range []string{"response.created", "response.in_progress", "response.output_text.delta", "response.completed"} {
		assert.Equal(t, want, readResponsesWSTestEvent(t, fixture.client)["type"])
	}

	var frt float64
	require.Eventually(t, func() bool {
		var logs []model.Log
		if err := model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeConsume).Order("id").Find(&logs).Error; err != nil || len(logs) != 1 {
			return false
		}
		var other map[string]any
		if err := common.UnmarshalJsonStr(logs[0].Other, &other); err != nil {
			return false
		}
		value, ok := other["frt"].(float64)
		if !ok {
			return false
		}
		frt = value
		return true
	}, 3*time.Second, 10*time.Millisecond)
	assert.GreaterOrEqual(t, frt, float64(100), "frt must wait for the first output event, not response.created/in_progress")
}

func assertResponsesWSAccounting(t *testing.T, fixture *responsesWSBillingTest, expectedQuotas []int) {
	t.Helper()
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Order("id").Find(&logs).Error)
	require.Len(t, logs, len(expectedQuotas))
	var charged int
	for index, quota := range expectedQuotas {
		assert.Equal(t, quota, logs[index].Quota)
		charged += quota
	}
	require.NoError(t, model.DB.First(fixture.token, fixture.token.Id).Error)
	require.NoError(t, model.DB.First(fixture.user, fixture.user.Id).Error)
	assert.Equal(t, 3000-charged, fixture.token.RemainQuota)
	assert.Equal(t, charged, fixture.token.UsedQuota)
	assert.Equal(t, 100000-charged, fixture.user.Quota)
	assert.Equal(t, charged, fixture.user.UsedQuota)
}

func TestResponsesWebSocketReusesConnectionAndSettlesEachRequest(t *testing.T) {
	for _, observed := range []bool{false, true} {
		t.Run(fmt.Sprintf("observed=%t", observed), func(t *testing.T) {
			testResponsesWebSocketReusesConnectionAndSettlesEachRequest(t, observed)
		})
	}
}

func testResponsesWebSocketReusesConnectionAndSettlesEachRequest(t *testing.T, observed bool) {
	observations := observeResponsesWS(t, observed)
	type upstreamRequest struct {
		Authorization      string
		Type               string `json:"type"`
		Model              string `json:"model"`
		PreviousResponseID string `json:"previous_response_id"`
		ServiceTier        string `json:"service_tier"`
	}
	received := make(chan upstreamRequest, 3)
	fixture := newResponsesWSBillingTest(t, `param("service_tier") == "priority" ? tier("priority", p * 4) : tier("base", p * 2)`, func(ws *websocket.Conn, r *http.Request) {
		for index := 1; ; index++ {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var event upstreamRequest
			if !assert.NoError(t, common.Unmarshal(data, &event)) {
				return
			}
			event.Authorization = r.Header.Get("Authorization")
			received <- event
			if index == 2 {
				duplicate := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`
				if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(duplicate))) {
					return
				}
			}
			// The second answer asks the client to run a tool.
			output := ""
			if index == 2 {
				output = `{"type":"custom_tool_call","id":"ctc_1","call_id":"call_1","name":"apply_patch","input":"x"}`
			}
			terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","model":"ws-billing","output":[%s],"usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`, index, output)
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(terminal))) {
				return
			}
		}
	})
	client, user, token := fixture.client, fixture.user, fixture.token
	if observed { // nothing below changes with the detailed logs of the user on
		recordRequestDetails(t, user.Id)
	}

	var exchanged [][2]string
	for index, payload := range []string{
		`{"type":"response.create","model":"ws-billing","input":"first","service_tier":"default"}`,
		`{"type":"response.create","model":"ws-billing","input":[{"type":"custom_tool_call_output","call_id":"call_0","output":"ok"}],"previous_response_id":"resp_1","service_tier":"priority"}`,
	} {
		require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(payload)))
		require.NoError(t, client.SetReadDeadline(time.Now().Add(3*time.Second)))
		_, data, err := client.ReadMessage()
		require.NoError(t, err)
		var terminal struct {
			Type     string `json:"type"`
			Response struct {
				ID string `json:"id"`
			} `json:"response"`
		}
		require.NoError(t, common.Unmarshal(data, &terminal))
		require.Equal(t, "response.completed", terminal.Type, "unexpected response: %s", data)
		assert.Equal(t, fmt.Sprintf("resp_%d", index+1), terminal.Response.ID)
		exchanged = append(exchanged, [2]string{payload, "data: " + string(data) + "\n\n"})
		observed := <-received
		assert.Equal(t, "Bearer upstream-first", observed.Authorization)
		assert.Equal(t, "gpt-4o", observed.Model)
		assert.Equal(t, "response.create", observed.Type)
		if index == 0 {
			assert.Empty(t, observed.PreviousResponseID)
			assert.Equal(t, "default", observed.ServiceTier)
		} else {
			assert.Equal(t, "resp_1", observed.PreviousResponseID)
			assert.Equal(t, "priority", observed.ServiceTier)
		}
	}

	if observed {
		service.WaitForRequestDetails(5 * time.Second)
		for index, want := range exchanged {
			record, err := model.GetRequestDetail(t.Context(), common.RoleRootUser, 0, fmt.Sprintf("responses-ws-billing-ws-%d", index))
			require.NoError(t, err)
			require.NotNil(t, record, index)
			assert.Equal(t, want, [2]string{*record.Request, *record.Response})
			assert.Equal(t, [4]any{int64(1000 * (index + 1)), 200, "text/event-stream", true}, [4]any{record.Quota, record.StatusCode, record.ResponseType, record.IsStream})
		}
	}

	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"exhausted"}`)))
	require.NoError(t, client.SetReadDeadline(time.Now().Add(3*time.Second)))
	_, data, err := client.ReadMessage()
	require.NoError(t, err)
	var rejection struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	require.NoError(t, common.Unmarshal(data, &rejection))
	assert.Equal(t, "error", rejection.Type)
	assert.Equal(t, http.StatusUnauthorized, rejection.Status)
	assert.Equal(t, int32(1), fixture.connections.Load())
	assert.Empty(t, received, "exhausted token must be rejected before contacting upstream")
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Order("id").Find(&logs).Error)
	require.Len(t, logs, 2)
	for index, expectedQuota := range []int{1000, 2000} {
		assert.Equal(t, expectedQuota, logs[index].Quota)
		assert.Equal(t, fmt.Sprintf("responses-ws-billing-ws-%d", index), logs[index].RequestId)
		assert.Equal(t, 1000, logs[index].PromptTokens)
		assert.Equal(t, 10, logs[index].CompletionTokens)
	}
	// Routing decisions are persisted per request: the first create selects a
	// channel, later creates on the same connection reuse it as a pin.
	for index, wantDecision := range []string{"attempt:channel_selected", "select:pinned_channel"} {
		var other struct {
			AdminInfo struct {
				RequestPolicy []struct {
					ChannelID int `json:"channel_id"`
					Decision  struct {
						Action string `json:"action"`
						Reason string `json:"reason"`
					} `json:"decision"`
				} `json:"request_policy"`
			} `json:"admin_info"`
		}
		require.NoError(t, common.UnmarshalJsonStr(logs[index].Other, &other))
		var decisions []string
		for _, event := range other.AdminInfo.RequestPolicy {
			assert.Equal(t, fixture.channel.Id, event.ChannelID)
			decisions = append(decisions, event.Decision.Action+":"+event.Decision.Reason)
		}
		assert.Contains(t, decisions, wantDecision, "request %d policy events: %v", index, decisions)
	}
	// The history before resp_1 is upstream's, so the log cannot say which
	// request of the question the second one is.
	assert.NotContains(t, logs[0].Other, "tool_use")
	assert.Contains(t, logs[1].Other, `"tool_use":{"calls":1,"results":1}`)
	require.NoError(t, model.DB.First(token, token.Id).Error)
	require.NoError(t, model.DB.First(user, user.Id).Error)
	assert.Zero(t, token.RemainQuota)
	assert.Equal(t, 3000, token.UsedQuota)
	assert.Equal(t, 97000, user.Quota)
	assert.Equal(t, 3000, user.UsedQuota)
	if !observed {
		return
	}
	// One observation per settlement: the request rejected before upstream
	// settles nothing and is not observed.
	got := observations.all()
	require.Len(t, got, len(logs))
	for _, s := range got {
		assert.Equal(t, fixture.channel.Id, s.ChannelID)
		assert.Equal(t, types.RelayFormat(types.RelayFormatOpenAIResponses), s.ClientFormat)
		assert.Equal(t, relaycommon.UsageStateReported, s.UsageState)
		assert.Equal(t, relaycommon.UsageOutcomeCompleted, s.Outcome)
		assert.Equal(t, 1000, s.PromptTokens)
		assert.Equal(t, 10, s.CompletionTokens)
		assert.Nil(t, s.TokenCheck)
	}
}

// Both transports must reach the same upstream target with the same
// credential placement and settle identically for every supported channel type.
func TestResponsesWebSocketDialsNativeResponsesChannelTypes(t *testing.T) {
	type upstreamTarget struct {
		Path, Authorization, QueryKey string
	}
	queryAuthRoute := dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{Routes: []dto.AdvancedCustomRoute{{
		IncomingPath: "/v1/responses", UpstreamPath: "/upstream/responses",
		Auth: &dto.AdvancedCustomRouteAuth{Type: dto.AdvancedCustomAuthTypeQuery, Name: "api_key", Value: "{api_key}"},
	}}}}
	bearer := func(key string) upstreamTarget {
		return upstreamTarget{Path: "/v1/responses", Authorization: "Bearer " + key}
	}
	for _, tc := range []struct {
		name          string
		channelType   int
		otherSettings dto.ChannelOtherSettings
		want          func(key string) upstreamTarget
	}{
		{name: "new api", channelType: constant.ChannelTypeNewAPI, want: bearer},
		{name: "sub2api", channelType: constant.ChannelTypeSub2API, want: bearer},
		{name: "advanced custom query auth", channelType: constant.ChannelTypeAdvancedCustom, otherSettings: queryAuthRoute, want: func(key string) upstreamTarget {
			return upstreamTarget{Path: "/upstream/responses", QueryKey: key}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const terminal = `{"type":"response.completed","response":{"id":"first","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`
			targets := make(chan upstreamTarget, 2)
			observe := func(r *http.Request) {
				targets <- upstreamTarget{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), QueryKey: r.URL.Query().Get("api_key")}
			}
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, r *http.Request) {
				observe(r)
				if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
					return
				}
				if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(terminal))) {
					return
				}
				_, _, _ = ws.ReadMessage()
			})
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				observe(r)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", terminal)
			}
			fixture.channel.SetOtherSettings(tc.otherSettings)
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{"type": tc.channelType, "settings": fixture.channel.OtherSettings}).Error)

			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
			assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
			assert.Equal(t, tc.want("upstream-first"), <-targets)

			request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hi","stream":true}`))
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			assert.Equal(t, http.StatusOK, response.StatusCode)
			assert.Contains(t, string(body), terminal)
			select {
			case <-fixture.httpDone:
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP request did not finish")
			}
			// The polling multi-key channel rotates to its second key for the HTTP request.
			assert.Equal(t, tc.want("upstream-second"), <-targets)
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, []int{1000, 1000})
		})
	}
}

func TestResponsesWebSocketDisconnectSettlesDeliveredOutputOnce(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("output", c * 2)`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"partial","status":"in_progress"}}`,
			`{"type":"response.output_text.delta","delta":"hello"}`,
		} {
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
				return
			}
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi","max_output_tokens":1}`)))
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	delta := readResponsesWSTestEvent(t, fixture.client)
	require.Equal(t, "response.output_text.delta", delta["type"])
	assert.Equal(t, "hello", delta["delta"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1})
	keys, err := common.RDB.Keys(context.Background(), "perf:ws-billing:*").Result()
	require.NoError(t, err)
	assert.Empty(t, keys, "client cancellation must not affect model health")
}

func TestResponsesWebSocketCancelErrorDoesNotFinishActiveRequest(t *testing.T) {
	complete := make(chan struct{})
	defer close(complete)
	allowCreated := make(chan struct{}, 1)
	defer close(allowCreated)
	receivedCreate := make(chan struct{}, 1)
	fixture := newResponsesWSBillingTest(t, `tier("base", p * 2)`, func(ws *websocket.Conn, _ *http.Request) {
		_, create, err := ws.ReadMessage()
		if !assert.NoError(t, err) || !assert.Contains(t, string(create), `"type":"response.create"`) {
			return
		}
		receivedCreate <- struct{}{}
		<-allowCreated
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"active","status":"in_progress"}}`))) {
			return
		}
		_, cancel, err := ws.ReadMessage()
		if !assert.NoError(t, err) || !assert.JSONEq(t, `{"type":"response.cancel","response_id":"wrong"}`, string(cancel)) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"response_not_found","message":"No such response"}}`))) {
			return
		}
		<-complete
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"active","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`))) {
			return
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	select {
	case <-receivedCreate:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not receive the initial request")
	}
	// Queue cancellation before the upstream accepts the response. The following
	// conflict is an acknowledgement that the client loop processed both frames.
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","response_id":"wrong"}`)))
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"before-acceptance"}`)))
	assert.Equal(t, float64(http.StatusConflict), readResponsesWSTestEvent(t, fixture.client)["status"])
	allowCreated <- struct{}{}
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	cancelError := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, "error", cancelError["type"])
	assert.Equal(t, float64(http.StatusBadRequest), cancelError["status"])
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"overlapping","stream_id":"other","event_id":"busy"}`)))
	conflict := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, "error", conflict["type"])
	assert.Equal(t, float64(http.StatusConflict), conflict["status"])
	assert.Equal(t, "other", conflict["stream_id"])
	assert.Equal(t, "busy", conflict["event_id"])
	complete <- struct{}{}
	assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1000})
}

func TestResponsesWebSocketInitialUpstreamRejectionRefundsReservation(t *testing.T) {
	for _, tc := range []struct {
		name, upstream, wantType, wantMessage string
		wantCode                              any
		status                                int
		// hideBalanceErrors turns upstream_quota_error_mask_enabled on.
		hideBalanceErrors bool
	}{
		{name: "structured error", upstream: `{"type":"error","response_id":"rejected","status":400,"error":{"type":"invalid_request_error","code":"invalid_input","message":"Invalid input"}}`, status: http.StatusBadRequest, wantType: "invalid_request_error", wantCode: "invalid_input", wantMessage: "Invalid input"},
		// A frame without an error object is still reported as a request error.
		{name: "bare error", upstream: `{"type":"error","status":500,"message":"upstream rejected"}`, status: http.StatusInternalServerError, wantType: "invalid_request_error", wantCode: "", wantMessage: "upstream rejected"},
		// A new-api upstream out of balance rejects the request with its
		// pre-consume failure. A channel that hides those answers its own
		// message, and the reservation is still refunded.
		{name: "upstream balance error on a channel that hides those", upstream: `{"type":"error","status":403,"error":{"type":"new_api_error","code":"pre_consume_token_quota_failed","message":"预扣费额度失败, 用户剩余额度: ＄0.120000, 需要预扣费额度: ＄0.280000 (request id: 20261104012629802206256826)"}}`, hideBalanceErrors: true, status: http.StatusForbidden, wantType: "new_api_error", wantCode: "service_quota_exhausted", wantMessage: "上游tokens数量不足 (request id: responses-ws-billing-ws-0)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preConsumed := make(chan int, 1)
			tokenID := make(chan int, 1)
			// Pre-consume no longer estimates completion tokens, so an output-priced expression reserves nothing to refund.
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
				if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
					return
				}
				var token model.Token
				if !assert.NoError(t, model.DB.First(&token, <-tokenID).Error) {
					return
				}
				preConsumed <- token.RemainQuota
				if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(tc.upstream))) {
					return
				}
				_, _, _ = ws.ReadMessage()
			})
			tokenID <- fixture.token.Id
			recordRequestDetails(t, fixture.user.Id)
			if tc.hideBalanceErrors {
				fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AllowServiceTier: true, UpstreamQuotaErrorMaskEnabled: true})
				require.NoError(t, model.DB.Model(fixture.channel).Update("settings", fixture.channel.OtherSettings).Error)
			}
			// Refund is asynchronous. Observe committed token writes instead of waiting
			// a fixed delay or returning while its worker still uses the test database.
			updates := make(chan struct{}, 4)
			require.NoError(t, model.DB.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("responses-ws-refund", func(tx *gorm.DB) {
				if tx.Error == nil && tx.Statement.Table == "tokens" {
					select {
					case updates <- struct{}{}:
					default:
					}
				}
			}))
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi","max_output_tokens":10}`)))
			rejection := readResponsesWSTestEvent(t, fixture.client)
			assert.Equal(t, "error", rejection["type"])
			assert.Equal(t, float64(tc.status), rejection["status"])
			rejectionError, _ := rejection["error"].(map[string]any)
			assert.Equal(t, tc.wantType, rejectionError["type"])
			assert.Equal(t, tc.wantCode, rejectionError["code"])
			assert.Equal(t, tc.wantMessage, rejectionError["message"])
			service.WaitForRequestDetails(5 * time.Second)
			record, err := model.GetRequestDetail(t.Context(), common.RoleRootUser, 0, "responses-ws-billing-ws-0")
			require.NoError(t, err)
			require.NotNil(t, record)
			assert.Equal(t, tc.status, record.StatusCode)
			sent, err := common.Marshal(rejection)
			require.NoError(t, err)
			assert.JSONEq(t, string(sent), strings.TrimPrefix(*record.Response, "data: "))
			assert.Equal(t, 2000, <-preConsumed, "the rejected request reserved quota before contacting upstream")
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			for {
				require.NoError(t, model.DB.First(fixture.token, fixture.token.Id).Error)
				if fixture.token.RemainQuota == 3000 {
					break
				}
				select {
				case <-updates:
				case <-deadline.C:
					t.Fatal("initial rejection did not refund the token reservation")
				}
			}
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, nil)
		})
	}
}

func TestClaudeResponsesFailureFixedPrice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output bool
		quotas []int
	}{
		{name: "refund after creation"},
		{name: "charge once after output", output: true, quotas: []int{1000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, nil)
			require.NoError(t, model.DB.Model(fixture.channel).Update("type", constant.ChannelTypeAnthropic).Error)
			var attempts atomic.Int32
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				var token model.Token
				if assert.NoError(t, model.DB.First(&token, fixture.token.Id).Error) {
					assert.Equal(t, 2000, token.RemainQuota, "the fixed price is reserved before the request")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, `data: {"type":"message_start","message":{"id":"m1","model":"claude-test","usage":{"input_tokens":12,"output_tokens":1}}}`+"\n\n")
				if tc.output {
					_, _ = fmt.Fprint(w, `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`+"\n\n")
				}
				_, _ = fmt.Fprint(w, `data: {"type":"error","error":{"type":"overloaded_error","message":"dial tcp backend.test:8080: i/o timeout"}}`+"\n\n")
			}
			request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello","stream":true}`))
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, http.StatusOK, response.StatusCode, string(body))
			assert.Equal(t, int32(1), attempts.Load())
			assert.Equal(t, 1, strings.Count(string(body), "event: error\n"))
			assert.Equal(t, 1, strings.Count(string(body), "event: response.failed\n"))
			assert.NotContains(t, string(body), "[DONE]")
			assert.NotContains(t, string(body), "backend.test")
			assert.Equal(t, 2, strings.Count(string(body), "Network connection failed or server not responding"))
			if tc.output {
				var log model.Log
				require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeConsume).Take(&log).Error)
				assert.NotContains(t, log.Other, "backend.test")
				assert.Contains(t, log.Other, "Network connection failed or server not responding")
			} else {
				// Refund runs asynchronously and restores the token after the wallet.
				require.EventuallyWithT(t, func(check *assert.CollectT) {
					var token model.Token
					require.NoError(check, model.DB.First(&token, fixture.token.Id).Error)
					assert.Equal(check, 3000, token.RemainQuota)
				}, 3*time.Second, 10*time.Millisecond)
			}
			assertResponsesWSAccounting(t, fixture, tc.quotas)
		})
	}
}

func TestResponsesEmptyFailureBilling(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousErrorLog := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = false
	t.Cleanup(func() { constant.ErrorLogEnabled = previousErrorLog })

	const created = `{"type":"response.created","response":{"id":"r","status":"in_progress"}}`
	const failed = `{"type":"response.failed","response":{"id":"r","status":"failed","usage":{"input_tokens":60101,"output_tokens":0,"total_tokens":60101}}}`
	const incomplete = `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","output":[]}}`
	const price = `tier("0_272k", p * 2 + c * 10)`
	for _, transport := range []string{"http-sse", "websocket"} {
		for _, tc := range []struct {
			name, expression       string
			events                 []string
			noCharge, emptyFailure bool
			wantQuota              int
		}{
			{name: "charge input by default", expression: price, events: []string{created, failed}, emptyFailure: true, wantQuota: 9616},
			{name: "waive input", expression: price, events: []string{created, failed}, noCharge: true, emptyFailure: true},
			{name: "search placeholder before failure", expression: price, events: []string{created, `{"type":"response.output_item.added","item":{"type":"web_search_call","status":"in_progress"}}`, failed}, noCharge: true, emptyFailure: true},
			{name: "refund reservation", expression: `tier("request", fixed(0.0125))`, events: []string{created, incomplete}, noCharge: true, emptyFailure: true},
			{name: "reasoning before failure", expression: price, events: []string{created, `{"type":"response.output_item.done","item":{"type":"reasoning","summary":[],"encrypted_content":"opaque"}}`, failed}, noCharge: true, wantQuota: 9616},
			{name: "bill delivered output despite reported zero", expression: price, events: []string{created, `{"type":"response.output_text.delta","delta":"hello"}`, failed}, noCharge: true, wantQuota: 9617},
		} {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				fixture := newResponsesWSBillingTest(t, tc.expression, func(ws *websocket.Conn, _ *http.Request) {
					if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
						return
					}
					for _, event := range tc.events {
						if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
							return
						}
					}
					_, _, _ = ws.ReadMessage()
				}, tc.events...)
				require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"group_ratio_setting.group_ratio": `{"default":0.16}`}))
				require.NoError(t, model.DB.Model(fixture.token).Update("remain_quota", 20000).Error)
				fixture.channel.SetSetting(dto.ChannelSettings{ResponsesWebSocketEnabled: true, NoChargeEmptyFailure: tc.noCharge})
				require.NoError(t, model.DB.Model(fixture.channel).Update("setting", fixture.channel.Setting).Error)

				if transport == "http-sse" {
					request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hi","stream":true}`))
					require.NoError(t, err)
					request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
					request.Header.Set("Content-Type", "application/json")
					response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
					require.NoError(t, err)
					body, err := io.ReadAll(response.Body)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					require.Equal(t, http.StatusOK, response.StatusCode)
					assert.Equal(t, len(tc.events), strings.Count(string(body), "data: "), "no retry or extra error after a terminal")
					for _, event := range tc.events {
						assert.Contains(t, string(body), event)
					}
				} else {
					require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
					for _, event := range tc.events {
						actual, err := common.Marshal(readResponsesWSTestEvent(t, fixture.client))
						require.NoError(t, err)
						assert.JSONEq(t, event, string(actual))
					}
				}
				fixture.closeAndWait(t)
				require.NoError(t, service.WaitForBilling(5*time.Second))
				require.NoError(t, model.DB.First(fixture.user, fixture.user.Id).Error)
				require.NoError(t, model.DB.First(fixture.token, fixture.token.Id).Error)
				assert.Equal(t, 100000-tc.wantQuota, fixture.user.Quota)
				assert.Equal(t, 20000-tc.wantQuota, fixture.token.RemainQuota)
				assert.Equal(t, tc.wantQuota, fixture.user.UsedQuota)
				assert.Equal(t, tc.wantQuota, fixture.token.UsedQuota)
				require.NoError(t, model.DB.First(fixture.channel, fixture.channel.Id).Error)
				assert.EqualValues(t, tc.wantQuota, fixture.channel.UsedQuota)
				if tc.wantQuota == 0 {
					assert.Zero(t, fixture.user.RequestCount)
				}
				var logs []model.Log
				require.NoError(t, model.LOG_DB.Where("token_id = ?", fixture.token.Id).Find(&logs).Error)
				require.Len(t, logs, 1)
				assert.Equal(t, model.LogTypeConsume, logs[0].Type)
				assert.Equal(t, tc.wantQuota, logs[0].Quota)
				var other map[string]any
				require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
				assert.Equal(t, tc.emptyFailure, other["empty_failure"] == true)
				stream, ok := other["stream_status"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "error", stream["status"])
			})
		}
	}
}

func (fixture *responsesWSBillingTest) relayTextEvents(t *testing.T, format types.RelayFormat, stream bool, upstreamPath string, events []string) *httptest.ResponseRecorder {
	t.Helper()
	var attempts atomic.Int32
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		assert.Equal(t, upstreamPath, r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}
	recorder := fixture.relayText(t, format, stream)
	assert.Equal(t, int32(1), attempts.Load(), "settling a stream must not replay the request")
	return recorder
}

func (fixture *responsesWSBillingTest) relayText(t *testing.T, format types.RelayFormat, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	constant.CountToken = true
	path := "/v1/chat/completions"
	requestBody := fmt.Sprintf(`{"model":"ws-billing","stream":%t,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`, stream)
	switch format {
	case types.RelayFormatClaude:
		path = "/v1/messages"
	case types.RelayFormatGemini:
		path = "/v1beta/models/ws-billing:generateContent"
		if stream {
			path = "/v1beta/models/ws-billing:streamGenerateContent"
		}
		requestBody = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	case types.RelayFormatOpenAIResponses:
		path = "/v1/responses"
		requestBody = fmt.Sprintf(`{"model":"ws-billing","stream":%t,"input":"hello"}`, stream)
	}
	return fixture.relayHTTP(t, format, path, requestBody)
}

// Gin's c.Stream calls CloseNotify even for a client that stays connected.
type relayStreamRecorder struct{ *httptest.ResponseRecorder }

func (relayStreamRecorder) CloseNotify() <-chan bool { return nil }

func (fixture *responsesWSBillingTest) relayHTTP(t *testing.T, format types.RelayFormat, path, requestBody string) *httptest.ResponseRecorder {
	t.Helper()
	engine := gin.New()
	engine.POST(path, middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) { Relay(c, format) })
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(requestBody))
	req.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(relayStreamRecorder{recorder}, req)
	require.NoError(t, service.WaitForBilling(5*time.Second))
	return recorder
}

func TestChatAndClaudeEmptyFailureBilling(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousErrorLog := constant.ErrorLogEnabled
	previousPolicy := model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	constant.ErrorLogEnabled = false
	t.Cleanup(func() {
		constant.ErrorLogEnabled = previousErrorLog
		model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = previousPolicy
	})
	const tool = "billing_lookup"
	operation_setting.SetToolPriceForTest(tool, 1)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest(tool) })
	const chat = "/v1/chat/completions"
	const messages = "/v1/messages"
	const responses = "/v1/responses"
	const role = `{"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`
	const input = `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":0,"total_tokens":1000}}`
	const chatError = `{"error":{"type":"server_error","message":"Overloaded"}}`
	const start = `{"type":"message_start","message":{"id":"m1","model":"gpt-4o","usage":{"input_tokens":1000,"output_tokens":0}}}`
	const created = `{"type":"response.created","response":{"id":"r","status":"in_progress"}}`
	const incomplete = `{"type":"response.incomplete","response":{"id":"r","status":"incomplete","output":[],"usage":{"input_tokens":1000,"output_tokens":0}}}`
	for _, tc := range []struct {
		name, path      string
		events          []string
		upstream        string
		upstreamFailure bool
		// cut: the upstream closed without its terminal event, which the
		// client learns from one error event instead of a finish made up.
		cut         bool
		wantQuota   int
		wantMessage string
	}{
		{name: "chat empty text part", cut: true, path: chat, events: []string{`{"choices":[{"delta":{"content":[{"type":"text","text":""}]}}]}`, input}},
		{name: "responses via claude cut short", cut: true, path: responses, upstream: messages, events: []string{start}},
		{name: "responses via claude normal stop", path: responses, upstream: messages, events: []string{start, `{"type":"message_stop"}`}, wantQuota: 1000},
		{name: "chat via claude hidden reasoning", cut: true, path: chat, upstream: messages, events: []string{start, `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque"}}`}, wantQuota: 1000},
		{name: "chat via responses encrypted reasoning", path: chat, upstream: responses, events: []string{created, `{"type":"response.output_item.done","item":{"type":"reasoning","summary":[],"encrypted_content":"opaque"}}`, incomplete}, wantQuota: 1000},
		{name: "responses via chat tool counted once", cut: true, path: responses, upstream: chat, events: []string{role, `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"fn","type":"function","function":{"name":"billing_lookup","arguments":"{}"}}]}}]}`, input}, wantQuota: 1500},
		{name: "chat input only", cut: true, path: chat, events: []string{role, input}},
		{name: "responses via chat cut short", cut: true, path: responses, upstream: chat, events: []string{role, input}},
		{name: "responses via chat normal stop", path: responses, upstream: chat, events: []string{role, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, input, "[DONE]"}, wantQuota: 1000},
		{name: "chat failure finish reason", path: chat, events: []string{role, `{"choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`, input, "[DONE]"}},
		{name: "chat inline error", path: chat, events: []string{role, input, chatError, "[DONE]"}, wantMessage: "Overloaded"},
		{name: "chat error before usage", path: chat, events: []string{role, chatError, input, "[DONE]"}, wantMessage: "Overloaded"},
		{name: "chat error after output", path: chat, events: []string{role, `{"choices":[{"delta":{"content":"hello"}}]}`, chatError, input, "[DONE]"}, wantQuota: 1000, wantMessage: "Overloaded"},
		{name: "claude startup only", cut: true, path: messages, events: []string{start}},
		{name: "claude explicit error", upstreamFailure: true, path: messages, events: []string{start, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}, wantMessage: "Overloaded"},
		{name: "chat via responses cut short", cut: true, path: chat, upstream: responses, events: []string{created}},
		{name: "claude via responses incomplete", path: messages, upstream: responses, events: []string{created, incomplete}},
		{name: "chat delivered tool", cut: true, path: chat, events: []string{role, `{"choices":[{"delta":{"tool_calls":[{"id":"call1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`, input}, wantQuota: 1000},
		{name: "claude completed empty", path: messages, events: []string{start, `{"type":"message_stop"}`}, wantQuota: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
				Enabled: tc.upstream == responses, AllChannels: true, ModelPatterns: []string{"^ws-billing$"},
			}
			fixture := newResponsesWSBillingTest(t, `tier("input", p * 2)`, nil)
			format := types.RelayFormatOpenAI
			switch tc.path {
			case messages:
				format = types.RelayFormatClaude
			case responses:
				format = types.RelayFormatOpenAIResponses
			}
			channelType := constant.ChannelTypeOpenAI
			upstreamPath := tc.upstream
			if upstreamPath == "" {
				upstreamPath = tc.path
			}
			switch upstreamPath {
			case messages:
				channelType = constant.ChannelTypeAnthropic
			case chat:
				if tc.path == responses {
					channelType = constant.ChannelTypeAdvancedCustom
					fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{
						Routes: []dto.AdvancedCustomRoute{{IncomingPath: responses, UpstreamPath: chat, Converter: relayconvert.ConverterOpenAIResponsesToOpenAIChat}},
					}})
				}
			}
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: true})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{
				"type": channelType, "setting": fixture.channel.Setting, "settings": fixture.channel.OtherSettings,
			}).Error)
			recorder := fixture.relayTextEvents(t, format, true, upstreamPath, tc.events)
			body := recorder.Body.String()
			if tc.wantMessage != "" {
				assert.Equal(t, 1, strings.Count(body, tc.wantMessage), body)
			}
			if tc.upstreamFailure {
				assertResponsesWSAccounting(t, fixture, nil)
				assert.Equal(t, 1, strings.Count(body, "event: error\n"), body)
				return
			}
			assertResponsesWSAccounting(t, fixture, []int{tc.wantQuota})
			assert.Equal(t, http.StatusOK, recorder.Code)
			if tc.cut {
				assert.Equal(t, 1, strings.Count(body, "upstream stream ended before the response was complete"), body)
				assert.NotContains(t, body, "event: response.completed\n")
				assert.NotContains(t, body, "event: message_stop\n")
				if tc.path == chat {
					assert.True(t, strings.HasSuffix(body, "data: [DONE]\n\n"), body)
					assert.Equal(t, 1, strings.Count(body, "[DONE]"), body)
				}
				return
			}
			if tc.wantMessage == "" {
				assert.NotContains(t, body, `"error":`)
			}
			switch tc.path {
			case chat:
				assert.Equal(t, 1, strings.Count(body, "[DONE]"), body)
			case responses:
				assert.Equal(t, 1, strings.Count(body, "event: response.completed\n"), body)
			case messages:
				assert.NotContains(t, body, "event: error\n")
			}
		})
	}
}

// An attempt that gave the client nothing is refunded and tried again: a
// stream that starts with the upstream's error, and, on a channel that does
// not charge for it, a stream without one event.
func TestStreamThatGaveNothingIsTriedAgain(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousRetries, previousErrorLog := common.RetryTimes, constant.ErrorLogEnabled
	previousPolicy := model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	common.RetryTimes, constant.ErrorLogEnabled = 1, false
	t.Cleanup(func() {
		common.RetryTimes, constant.ErrorLogEnabled = previousRetries, previousErrorLog
		model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = previousPolicy
	})
	const chat, responses, messages, gemini = "/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1beta/models"
	answers := map[string][]string{
		chat: {`{"id":"c","choices":[{"index":0,"delta":{"content":"hello"}}]}`, `{"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, `{"id":"c","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`, "[DONE]"},
		responses: {`{"type":"response.created","response":{"id":"r","status":"in_progress"}}`, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello"}`,
			`{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`},
		messages: {`{"type":"message_start","message":{"id":"m","model":"gpt-4o","usage":{"input_tokens":3}}}`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`, `{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`, `{"type":"message_stop"}`},
		gemini: {`{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1,"totalTokenCount":4}}`},
	}
	const geminiError = `{"error":{"code":503,"message":"Overloaded","status":"UNAVAILABLE"}}`
	const chatError = `{"error":{"type":"server_error","message":"Overloaded"}}`
	const claudeError = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	for _, tc := range []struct {
		name             string
		format           types.RelayFormat
		upstream, failed string
	}{
		{"chat error", types.RelayFormatOpenAI, chat, chatError},
		{"chat error for Claude", types.RelayFormatClaude, chat, chatError},
		{"chat error for Gemini", types.RelayFormatGemini, chat, chatError},
		{"chat error for Responses", types.RelayFormatOpenAIResponses, chat, chatError},
		{"Claude error", types.RelayFormatClaude, messages, claudeError},
		{"Claude error for chat", types.RelayFormatOpenAI, messages, claudeError},
		{"Gemini error for chat", types.RelayFormatOpenAI, gemini, geminiError},
		{"Gemini error for Responses", types.RelayFormatOpenAIResponses, gemini, geminiError},
		{"no event", types.RelayFormatOpenAI, chat, ""},
		{"no event but the end", types.RelayFormatOpenAI, chat, "[DONE]"},
		{"no event for Claude", types.RelayFormatClaude, chat, ""},
		{"no event for Gemini", types.RelayFormatGemini, chat, ""},
		{"no event for Responses", types.RelayFormatOpenAIResponses, chat, ""},
		{"no Responses event", types.RelayFormatOpenAIResponses, responses, ""},
		{"no Responses event for chat", types.RelayFormatOpenAI, responses, ""},
		{"no Responses event for Claude", types.RelayFormatClaude, responses, ""},
		{"no Claude event", types.RelayFormatClaude, messages, ""},
		{"no Claude event for chat", types.RelayFormatOpenAI, messages, ""},
		{"no Claude event for Responses", types.RelayFormatOpenAIResponses, messages, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
				Enabled: tc.upstream == responses && tc.format != types.RelayFormatOpenAIResponses, AllChannels: true, ModelPatterns: []string{"^ws-billing$"},
			}
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, nil)
			channelType := constant.ChannelTypeOpenAI
			if tc.upstream == messages {
				channelType = constant.ChannelTypeAnthropic
			} else if tc.upstream == gemini {
				channelType = constant.ChannelTypeGemini
			} else if tc.upstream == chat && tc.format == types.RelayFormatOpenAIResponses {
				channelType = constant.ChannelTypeAdvancedCustom
				fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{
					Routes: []dto.AdvancedCustomRoute{{IncomingPath: responses, UpstreamPath: chat, Converter: relayconvert.ConverterOpenAIResponsesToOpenAIChat}},
				}})
			}
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: tc.failed == "" || tc.failed == "[DONE]"})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{
				"type": channelType, "setting": fixture.channel.Setting, "settings": fixture.channel.OtherSettings,
			}).Error)
			var attempts atomic.Int32
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if attempts.Add(1) == 1 {
					if tc.failed != "" {
						_, _ = fmt.Fprintf(w, "data: %s\n\n", tc.failed)
					}
					return
				}
				for _, event := range answers[tc.upstream] {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
				}
			}
			recorder := fixture.relayText(t, tc.format, true)
			body := recorder.Body.String()
			assert.Equal(t, int32(2), attempts.Load())
			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, body, `"hello"`)
			assert.NotContains(t, body, `"error"`)
			end := map[types.RelayFormat]string{types.RelayFormatOpenAI: "[DONE]", types.RelayFormatClaude: "event: message_stop\n", types.RelayFormatGemini: `"finishReason":"STOP"`, types.RelayFormatOpenAIResponses: "event: response.completed\n"}[tc.format]
			assert.Equal(t, 1, strings.Count(body, end), body)
			assertResponsesWSAccounting(t, fixture, []int{1000})
		})
	}
}

func TestGeminiEmptyFailureBilling(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousErrorLog := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = false
	t.Cleanup(func() { constant.ErrorLogEnabled = previousErrorLog })
	const searchPrice = "google_search:ws-billing*"
	operation_setting.SetToolPriceForTest(searchPrice, 1)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest(searchPrice) })
	const input = `{"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":0,"totalTokenCount":1000}}`
	const upstreamError = `{"error":{"code":503,"message":"Overloaded","status":"UNAVAILABLE"}}`
	// What a Gemini client gets when the upstream closed without a finishReason.
	const cutError = `{"error":{"code":502,"message":"upstream stream ended before the response was complete (request id: )","status":"UNAVAILABLE"}}`
	for _, tc := range []struct {
		name      string
		format    types.RelayFormat
		frame     string
		disabled  bool
		wantQuota int
	}{
		{name: "input only", format: types.RelayFormatGemini},
		{name: "switch off", format: types.RelayFormatGemini, disabled: true, wantQuota: 1000},
		{name: "inline error", format: types.RelayFormatGemini, frame: upstreamError},
		{name: "inline error for Responses", format: types.RelayFormatOpenAIResponses, frame: upstreamError, disabled: true},
		{name: "no image", format: types.RelayFormatGemini, frame: `{"candidates":[{"finishReason":"NO_IMAGE"}]}`},
		{name: "malformed response", format: types.RelayFormatGemini, frame: `{"candidates":[{"finishReason":"MALFORMED_RESPONSE"}]}`},
		{name: "failure after output", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`, wantQuota: 1000},
		{name: "empty part", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`},
		{name: "prompt blocked", format: types.RelayFormatGemini, frame: `{"promptFeedback":{"blockReason":"SAFETY"}}`, wantQuota: 1000},
		{name: "normal empty finish", format: types.RelayFormatGemini, frame: `{"candidates":[{"finishReason":"STOP"}]}`, wantQuota: 1000},
		{name: "text", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`, wantQuota: 1000},
		{name: "function", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{}}}]}}]}`, wantQuota: 1000},
		{name: "grounded search", format: types.RelayFormatGemini, frame: `{"candidates":[{"groundingMetadata":{"webSearchQueries":["example"]}}]}`, wantQuota: 1500},
		{name: "reasoning usage", format: types.RelayFormatGemini, frame: `{"usageMetadata":{"thoughtsTokenCount":5,"totalTokenCount":1005}}`, wantQuota: 1000},
		{name: "inline image", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"YQ=="}}]}}]}`, wantQuota: 1000},
		{name: "non PCM audio", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/mpeg","data":"YQ=="}}]}}]}`, wantQuota: 1000},
		{name: "code", format: types.RelayFormatGemini, frame: `{"candidates":[{"content":{"parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}}]}`, wantQuota: 1000},
		{name: "chat", format: types.RelayFormatOpenAI},
		{name: "claude", format: types.RelayFormatClaude},
		{name: "responses", format: types.RelayFormatOpenAIResponses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("input", p * 2)`, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: !tc.disabled})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{
				"type": constant.ChannelTypeGemini, "setting": fixture.channel.Setting, "model_mapping": `{"ws-billing":"gemini-2.5-flash"}`,
			}).Error)
			events := []string{input}
			if tc.frame != "" {
				events = append(events, tc.frame)
			}
			recorder := fixture.relayTextEvents(t, tc.format, true, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", events)
			body := recorder.Body.String()
			assert.Equal(t, http.StatusOK, recorder.Code)
			if tc.frame == upstreamError {
				// An error event of Google fails the request, which is refunded.
				assertResponsesWSAccounting(t, fixture, nil)
				failure := map[types.RelayFormat]string{types.RelayFormatGemini: `data: {"error":{"code":503,`, types.RelayFormatOpenAIResponses: "event: response.failed\n"}[tc.format]
				assert.Equal(t, 1, strings.Count(body, failure), body)
				assert.Contains(t, body, "Overloaded")
				return
			}
			assertResponsesWSAccounting(t, fixture, []int{tc.wantQuota})
			if tc.format == types.RelayFormatGemini {
				if !strings.Contains(tc.frame, "promptFeedback") && (!strings.Contains(tc.frame, "finishReason") || strings.Contains(tc.frame, "UNSPECIFIED")) {
					events = append(events, cutError)
				}
				assert.Equal(t, "data: "+strings.Join(events, "\n\ndata: ")+"\n\n", body)
			} else {
				assert.NotContains(t, body, "empty_response")
				assert.NotContains(t, body, "response.failed")
			}
		})
	}
}

func TestNonStreamEmptyFailureBilling(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousAudioRatio := ratio_setting.AudioRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateAudioRatioByJSONString(`{"ws-billing":1}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateAudioRatioByJSONString(previousAudioRatio)) })
	previousErrorLog, previousRetries := constant.ErrorLogEnabled, common.RetryTimes
	previousPolicy := model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	constant.ErrorLogEnabled = false
	t.Cleanup(func() {
		constant.ErrorLogEnabled, common.RetryTimes = previousErrorLog, previousRetries
		model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = previousPolicy
	})
	const (
		chat      = "/v1/chat/completions"
		responses = "/v1/responses"
		claude    = "/v1/messages"
		gemini    = "/v1beta/models/gemini-2.5-flash:generateContent"
		chatUsage = `"usage":{"prompt_tokens":1000,"completion_tokens":0,"total_tokens":1000}`
		usage     = `"usage":{"input_tokens":1000,"output_tokens":0,"total_tokens":1000}`
		metadata  = `"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":0,"totalTokenCount":1000}`
		failed    = `{"status":"failed","error":{"code":"server_error","message":"failed"},"output":[],` + usage + `}`
		forwarded = `"billing_usage":{"source":"oai_responses","openai_usage":{"input_tokens":1000,"output_tokens":0}}`
	)
	for _, tc := range []struct {
		name            string
		client          types.RelayFormat
		upstream, body  string
		upstreamStatus  int
		disabled, fixed bool
		audio           bool
		wantQuota       int
	}{
		{name: "http failure", client: types.RelayFormatOpenAIResponses, upstream: responses, upstreamStatus: http.StatusServiceUnavailable, body: `{"error":{"type":"server_error","message":"unavailable"}}`, fixed: true},
		{name: "empty body", client: types.RelayFormatOpenAI, upstream: chat, fixed: true},
		{name: "responses failed", client: types.RelayFormatOpenAIResponses, upstream: responses, body: failed},
		{name: "responses switch off", client: types.RelayFormatOpenAIResponses, upstream: responses, body: failed, disabled: true, wantQuota: 1000},
		{name: "responses incomplete fixed", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"incomplete","output":[]}`, fixed: true},
		{name: "responses encrypted reasoning", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"incomplete","output":[{"type":"reasoning","summary":[],"encrypted_content":"opaque"}],` + usage + `}`, wantQuota: 1000},
		{name: "responses content filter", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[],` + usage + `}`, wantQuota: 1000},
		{name: "responses completed", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"completed","output":[],` + usage + `}`, wantQuota: 1000},
		{name: "responses queued", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"queued","output":[],` + usage + `}`, wantQuota: 1000},
		{name: "responses partial text", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"incomplete","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}],` + usage + `}`, wantQuota: 1000},
		{name: "forwarded responses text", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hello world"}]}],"usage":{"input_tokens":1000,` + forwarded + `}}`, wantQuota: 1020},
		{name: "forwarded chat text", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"content":"hello world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,` + forwarded + `}}`, wantQuota: 1020},
		{name: "forwarded claude text", client: types.RelayFormatClaude, upstream: claude, body: `{"type":"message","content":[{"type":"text","text":"hello world"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,` + forwarded + `}}`, wantQuota: 1020},
		{name: "forwarded empty failure", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[],"usage":{"prompt_tokens":1000,` + forwarded + `}}`},
		{name: "responses reasoning", client: types.RelayFormatOpenAIResponses, upstream: responses, body: `{"status":"incomplete","output":[],"usage":{"input_tokens":1000,"output_tokens_details":{"reasoning_tokens":5}}}`, wantQuota: 1000},
		{name: "chat error", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"content":null},"finish_reason":"error"}],` + chatUsage + `}`},
		{name: "chat empty text part", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"content":[{"type":"text","text":""}]},"finish_reason":"error"}],` + chatUsage + `}`},
		{name: "chat delivered text part", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"content":[{"type":"text","text":"ok"}]},"finish_reason":"error"}],` + chatUsage + `}`, wantQuota: 1000},
		{name: "chat no choices", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[],` + chatUsage + `}`},
		{name: "chat audio input only", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[],"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"audio_tokens":50},"total_tokens":1000}}`, audio: true, fixed: true},
		{name: "chat audio output details", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens_details":{"audio_tokens":50},"total_tokens":1050}}`, audio: true, fixed: true, wantQuota: 1000},
		{name: "chat partial audio", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"audio":{"data":"YQ=="}},"finish_reason":"error"}],` + chatUsage + `}`, wantQuota: 1000},
		{name: "chat stopped", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"content":""},"finish_reason":"stop"}],` + chatUsage + `}`, wantQuota: 1000},
		{name: "chat tool", client: types.RelayFormatOpenAI, upstream: chat, body: `{"choices":[{"message":{"tool_calls":[{"type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"error"}],` + chatUsage + `}`, wantQuota: 1000},
		{name: "claude no content", client: types.RelayFormatClaude, upstream: claude, body: `{"type":"message","content":[],"stop_reason":null,` + usage + `}`},
		{name: "claude error", client: types.RelayFormatClaude, upstream: claude, body: `{"type":"error","error":{"message":"failed"},` + usage + `}`},
		{name: "claude end turn", client: types.RelayFormatClaude, upstream: claude, body: `{"type":"message","content":[],"stop_reason":"end_turn",` + usage + `}`, wantQuota: 1000},
		{name: "claude thinking", client: types.RelayFormatClaude, upstream: claude, body: `{"type":"message","content":[{"type":"thinking","thinking":"hello"}],` + usage + `}`, wantQuota: 1000},
		{name: "gemini no candidates", client: types.RelayFormatGemini, upstream: gemini, body: `{` + metadata + `}`},
		{name: "gemini empty candidate", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"content":{"parts":[{"text":""}]}}],` + metadata + `}`},
		{name: "gemini forwarded thoughts", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hello world"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"billing_usage":{"source":"gemini_chat","gemini_usage_metadata":{"promptTokenCount":1000,"thoughtsTokenCount":3}}}}`, wantQuota: 1030},
		{name: "gemini all zero snapshot", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hello world"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"billing_usage":{"source":"oai_responses","openai_usage":{"input_tokens":0,"output_tokens":0}}}}`, wantQuota: 1020},
		{name: "gemini malformed function call", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}],` + metadata + `}`},
		{name: "gemini malformed response", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"finishReason":"MALFORMED_RESPONSE"}],` + metadata + `}`},
		{name: "gemini blocked", client: types.RelayFormatGemini, upstream: gemini, body: `{"promptFeedback":{"blockReason":"SAFETY"},` + metadata + `}`, wantQuota: 1000},
		{name: "gemini audio", client: types.RelayFormatGemini, upstream: gemini, body: `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/mpeg","data":"YQ=="}}]}}],` + metadata + `}`, wantQuota: 1000},
		{name: "chat via gemini", client: types.RelayFormatOpenAI, upstream: gemini, body: `{"candidates":[],` + metadata + `}`},
		{name: "claude via responses", client: types.RelayFormatClaude, upstream: responses, body: failed},
		{name: "chat via buffered responses", client: types.RelayFormatOpenAI, upstream: responses, body: "data: " + `{"type":"response.created","response":{"status":"in_progress"}}` + "\n\n", fixed: true},
		{name: "buffered partial output", client: types.RelayFormatOpenAI, upstream: responses, body: "data: " + `{"type":"response.output_text.delta","delta":"hello"}` + "\n\n", fixed: true, wantQuota: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
				Enabled: tc.upstream == responses && tc.client != types.RelayFormatOpenAIResponses, AllChannels: true, ModelPatterns: []string{"^ws-billing$"},
			}
			price := `tier("tokens", p * 2 + c * 20)`
			if tc.fixed {
				price = `tier("request", fixed(0.002))`
			}
			fixture := newResponsesWSBillingTest(t, price, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: !tc.disabled})
			channel := map[string]any{"type": constant.ChannelTypeOpenAI, "setting": fixture.channel.Setting}
			switch tc.upstream {
			case claude:
				channel["type"] = constant.ChannelTypeAnthropic
			case gemini:
				channel["type"] = constant.ChannelTypeGemini
				channel["model_mapping"] = `{"ws-billing":"gemini-2.5-flash"}`
			}
			require.NoError(t, model.DB.Model(fixture.channel).Updates(channel).Error)
			var attempts atomic.Int32
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				assert.Equal(t, tc.upstream, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(tc.body, "data:") {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if tc.upstreamStatus != 0 {
					w.WriteHeader(tc.upstreamStatus)
				}
				_, _ = io.WriteString(w, tc.body)
			}
			// A failed generation in a valid reply must not cause a retry.
			// The HTTP and decode error controls exercise one failed attempt.
			common.RetryTimes = 2
			if tc.upstreamStatus != 0 || tc.body == "" {
				common.RetryTimes = 0
			}
			recorder := fixture.relayText(t, tc.client, false)
			if tc.upstream == gemini && tc.client == types.RelayFormatOpenAI {
				// An answer without candidates cannot be converted: it is an
				// error, which other channels may answer, and it is refunded.
				assert.Equal(t, int32(3), attempts.Load())
				assertResponsesWSAccounting(t, fixture, nil)
				assert.Equal(t, http.StatusInternalServerError, recorder.Code)
				return
			}
			assert.Equal(t, int32(1), attempts.Load())
			if tc.upstreamStatus != 0 || tc.body == "" {
				assertResponsesWSAccounting(t, fixture, nil)
				want := tc.upstreamStatus
				if want == 0 {
					want = http.StatusInternalServerError
				}
				assert.Equal(t, want, recorder.Code)
				return
			}
			assertResponsesWSAccounting(t, fixture, []int{tc.wantQuota})
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			if tc.upstream == responses && tc.client == types.RelayFormatOpenAIResponses ||
				tc.upstream == chat || tc.upstream == claude || tc.client == types.RelayFormatGemini {
				assert.JSONEq(t, tc.body, recorder.Body.String())
			}
			var log model.Log
			require.NoError(t, model.LOG_DB.Where("token_id = ?", fixture.token.Id).Take(&log).Error)
			assert.False(t, log.IsStream)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, tc.wantQuota == 0 || tc.disabled, other["empty_failure"] == true)
			if tc.audio {
				assert.Equal(t, true, other["audio"])
			}
			assert.NotContains(t, other, "stream_status")
		})
	}
}

// Chat estimates the missing prompt for the client. Settlement still sees
// reasoning reported exclusively in the original output details.
func TestChatPartialUsageSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	const body = `{"choices":[],"usage":{"completion_tokens":0,"completion_tokens_details":{"reasoning_tokens":12}}}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: true})
			require.NoError(t, model.DB.Model(fixture.channel).Update("setting", fixture.channel.Setting).Error)
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: %s\n\n", body)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}
			recorder := fixture.relayText(t, types.RelayFormatOpenAI, stream)
			require.Equal(t, http.StatusOK, recorder.Code)
			if stream {
				assert.Equal(t, 1, strings.Count(recorder.Body.String(), "[DONE]"))
			} else {
				var response dto.OpenAITextResponse
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Positive(t, response.Usage.PromptTokens)
				assert.Zero(t, response.Usage.CompletionTokenDetails.ReasoningTokens)
			}
			assertResponsesWSAccounting(t, fixture, []int{1000})
		})
	}
}

// Settlement must not depend on the converter's final usage snapshot or on
// whether the client requested a buffered reply. Keep the waiver disabled.
func TestConvertedStreamSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	prev := model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	operation_setting.SetToolPriceForTest("billing_lookup", 1)
	t.Cleanup(func() {
		model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = prev
		operation_setting.DeleteToolPriceForTest("billing_lookup")
	})
	const start = `{"type":"response.created","response":{"id":"r","status":"in_progress","usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":500}}}}`
	const text = `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello world"}`
	const end = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"output_tokens":5,"total_tokens":1005}}}`
	const inputOnly = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1000}}}`
	const call = `{"type":"function_call","id":"fc_1","call_id":"call1","name":"billing_lookup","arguments":"{}","status":"completed"}`
	const item = `{"type":"response.output_item.done","output_index":0,"item":` + call + `}`
	const terminal = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[` + call + `],"usage":{"input_tokens":1000}}}`
	const added = `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call1","name":"billing_lookup","status":"in_progress"}}`
	const doneByCall = `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call1","name":"billing_lookup","arguments":"{}"}}`
	const finalByID = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[{"type":"function_call","id":"fc_1","name":"billing_lookup","arguments":"{}"}],"usage":{"input_tokens":1000}}}`
	const cleared = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1000,"output_tokens":5,"input_tokens_details":{"cached_tokens":0}}}}`
	const partial = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"output_tokens":5,"total_tokens":1005,"billing_usage":{"source":"oai_responses","openai_usage":{"output_tokens":5,"total_tokens":1005}}}}}`
	const nativeZero = `"billing_usage":{"source":"oai_responses","openai_usage":{"input_tokens":1000,"output_tokens":0}}`
	const initialZero = `{"type":"response.created","response":{"id":"r","status":"in_progress","usage":{"input_tokens":1000,` + nativeZero + `}}}`
	const noCount = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1000,"output_tokens":0,` + nativeZero + `}}}`
	const finalZero = `{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1000,"output_tokens":5,"total_tokens":1005,` + nativeZero + `}}}`
	const claudeStart = `{"type":"message_start","message":{"id":"m","model":"gpt-4o","usage":{"input_tokens":1000}}}`
	const claudeText = `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello"}}`
	const chat = types.RelayFormatOpenAI
	const messages = types.RelayFormatClaude
	const responsesPath = "/v1/responses"
	const claudePath = "/v1/messages"
	for _, tc := range []struct {
		name     string
		format   types.RelayFormat
		upstream string
		buffered bool
		events   []string
		wantBody string
		quota    int
	}{
		{"split usage", chat, responsesPath, false, []string{start, text, end}, "hello world", 600},
		{"buffered split usage", chat, responsesPath, true, []string{start, text, end}, "hello world", 600},
		{"buffered Claude split usage", messages, responsesPath, true, []string{start, text, end}, "hello world", 600},
		{"terminal cache correction", chat, responsesPath, false, []string{start, text, cleared}, "hello world", 1050},
		{"partial upstream billing usage", chat, responsesPath, false, []string{start, text, partial}, "hello world", 600},
		{"partial upstream billing usage buffered", messages, responsesPath, true, []string{start, text, partial}, "hello world", 600},
		{"initial zero still allows final output", chat, responsesPath, false, []string{initialZero, text, end}, "hello world", 1050},
		{"both counts zero with delivered text", chat, responsesPath, false, []string{text, noCount}, "hello world", 1020},
		{"forwarded zero keeps reported output", chat, responsesPath, false, []string{text, finalZero}, "hello world", 1050},
		{"missing output count", chat, responsesPath, false, []string{text, inputOnly}, "hello world", 1020},
		{"terminal tool", chat, responsesPath, false, []string{terminal}, "billing_lookup", 1500},
		{"replayed tool", chat, responsesPath, false, []string{item, item, terminal}, "billing_lookup", 1500},
		{"tool aliases across events", chat, responsesPath, false, []string{added, doneByCall, finalByID}, "billing_lookup", 1500},
		{"invalid Claude tool", chat, claudePath, false, []string{claudeStart, claudeText, `{"type":"content_block_start","content_block":{"type":"tool_use","name":"billing_lookup","id":"fn","input":{}}}`}, "missing index", 1010},
		{"orphan Claude arguments", chat, claudePath, false, []string{claudeStart, claudeText, `{"type":"content_block_delta","index":8,"delta":{"type":"input_json_delta","partial_json":"this should not be counted"}}`}, "unknown content block index", 1010},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viaResponses := tc.upstream == responsesPath
			model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
				Enabled: viaResponses, AllChannels: true, ModelPatterns: []string{"^ws-billing$"},
			}
			fixture := newResponsesWSBillingTest(t, `tier("tokens", p*2 + c*20 + cr*0.2)`, nil)
			if !viaResponses {
				require.NoError(t, model.DB.Model(fixture.channel).Update("type", constant.ChannelTypeAnthropic).Error)
			}
			rec := fixture.relayTextEvents(t, tc.format, !tc.buffered, tc.upstream, tc.events)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, 1, strings.Count(rec.Body.String(), tc.wantBody), rec.Body.String())
			if !viaResponses {
				assert.Contains(t, rec.Body.String(), "hello")
				assert.NotContains(t, rec.Body.String(), "billing_lookup")
				assert.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
			}
			assertResponsesWSAccounting(t, fixture, []int{tc.quota})
		})
	}
}

func TestResponsesClaudeRoundTripSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	prev := model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	t.Cleanup(func() { model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = prev })
	model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{
		Enabled: true, AllChannels: true, ModelPatterns: []string{"^ws-billing$"},
	}
	f := newResponsesWSBillingTest(t, `tier("tokens", p*2 + c*20)`, nil)
	// Use the actual conversion as the next upstream. The original response omits
	// output_tokens, but the Claude message_delta serializes that counter as zero.
	first := f.relayTextEvents(t, types.RelayFormatClaude, true, "/v1/responses", []string{
		`{"type":"response.created","response":{"id":"r","model":"gpt-4o","status":"in_progress"}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello world"}`,
		`{"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1000}}}`,
	})
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var events []string
	for line := range strings.SplitSeq(first.Body.String(), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			events = append(events, data)
		}
	}
	require.NotEmpty(t, events)
	require.NoError(t, model.DB.Model(f.channel).Update("type", constant.ChannelTypeAnthropic).Error)
	second := f.relayTextEvents(t, types.RelayFormatOpenAIResponses, true, "/v1/messages", events)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	var terminal dto.ResponsesStreamResponse
	for line := range strings.SplitSeq(second.Body.String(), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(data, `"response.completed"`) {
			require.NoError(t, common.UnmarshalJsonStr(data, &terminal))
		}
	}
	require.NotNil(t, terminal.Response)
	require.NotNil(t, terminal.Response.Usage)
	usage := terminal.Response.Usage
	assert.Equal(t, 2, usage.OutputTokens)
	require.NotNil(t, usage.BillingUsage)
	require.NotNil(t, usage.BillingUsage.OpenAIUsage)
	assert.Zero(t, usage.BillingUsage.OpenAIUsage.OutputTokens)
	assertResponsesWSAccounting(t, f, []int{1020, 1020})
}

func TestChatCacheCorrectionSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	const start = `{"choices":[{"index":0,"delta":{"role":"assistant"}}],"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":500}}}`
	const answer = `{"choices":[{"index":0,"delta":{"content":"answer"}}]}`
	const stop = `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	const cleared = `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":5,"total_tokens":1005,"prompt_tokens_details":{"cached_tokens":0}}}`
	const omitted = `{"choices":[],"usage":{"completion_tokens":5,"total_tokens":1005}}`
	const forwarded = `{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":0,"billing_usage":{"source":"oai_responses","openai_usage":{"input_tokens":1000,"output_tokens":0}}}}`
	for _, tc := range []struct {
		name   string
		format types.RelayFormat
		last   string
		quota  int
	}{
		{"omitted", types.RelayFormatOpenAI, omitted, 600},
		{"cleared", types.RelayFormatOpenAI, cleared, 1050},
		{"cleared before Claude conversion", types.RelayFormatClaude, cleared, 1050},
		{"cleared before Responses conversion", types.RelayFormatOpenAIResponses, cleared, 1050},
		{"forwarded Chat", types.RelayFormatOpenAI, forwarded, 560},
		{"forwarded before Claude conversion", types.RelayFormatClaude, forwarded, 560},
		{"forwarded before Responses conversion", types.RelayFormatOpenAIResponses, forwarded, 560},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("tokens", p*2+c*20+cr*0.2)`, nil)
			const chat = "/v1/chat/completions"
			if tc.format == types.RelayFormatOpenAIResponses {
				fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AdvancedCustom: &dto.AdvancedCustomConfig{
					Routes: []dto.AdvancedCustomRoute{{IncomingPath: "/v1/responses", UpstreamPath: chat, Converter: relayconvert.ConverterOpenAIResponsesToOpenAIChat}},
				}})
				require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{"type": constant.ChannelTypeAdvancedCustom, "settings": fixture.channel.OtherSettings}).Error)
			}
			rec := fixture.relayTextEvents(t, tc.format, true, chat, []string{start, answer, stop, tc.last, "[DONE]"})
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), "answer")
			if tc.format == types.RelayFormatOpenAI {
				assert.Contains(t, rec.Body.String(), tc.last)
				assert.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
			}
			assertResponsesWSAccounting(t, fixture, []int{tc.quota})
		})
	}
}

func TestReplayedToolSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	operation_setting.SetToolPriceForTest("billing_lookup", 1)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("billing_lookup") })
	const claudeTool = `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"same","name":"billing_lookup","input":{}}}`
	const geminiTool = `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"same","name":"billing_lookup","args":{}}}]}}]}`
	for _, tc := range []struct {
		name    string
		channel int
		format  types.RelayFormat
		path    string
		events  []string
	}{
		{"Claude to Chat", constant.ChannelTypeAnthropic, types.RelayFormatOpenAI, "/v1/messages", []string{
			`{"type":"message_start","message":{"id":"m","model":"gpt-4o","usage":{"input_tokens":1000}}}`,
			claudeTool, claudeTool, `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`, `{"type":"message_stop"}`,
		}},
		{"Gemini", constant.ChannelTypeGemini, types.RelayFormatGemini, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", []string{
			geminiTool, geminiTool, `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":5,"totalTokenCount":1005}}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("tokens",p*2+c*20)`, nil)
			fields := map[string]any{"type": tc.channel}
			if tc.channel == constant.ChannelTypeGemini {
				fields["model_mapping"] = `{"ws-billing":"gemini-2.5-flash"}`
			}
			require.NoError(t, model.DB.Model(fixture.channel).Updates(fields).Error)
			rec := fixture.relayTextEvents(t, tc.format, true, tc.path, tc.events)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, 2, strings.Count(rec.Body.String(), "billing_lookup"), "preserve both upstream frames")
			assertResponsesWSAccounting(t, fixture, []int{1550})
		})
	}
}

func TestXAIOutputWithoutUsage(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("waiver=%t", enabled), func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("tokens",c*2)`, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: enabled})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{"type": constant.ChannelTypeXai, "setting": fixture.channel.Setting}).Error)
			var attempts atomic.Int32
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hey"},"finish_reason":"stop"}]}`)
			}
			rec := fixture.relayText(t, types.RelayFormatOpenAI, false)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, int32(1), attempts.Load())
			assert.Contains(t, rec.Body.String(), `"usage":null`)
			assert.Contains(t, rec.Body.String(), `"content":"hey"`)
			assertResponsesWSAccounting(t, fixture, []int{1})
		})
	}
}

func TestProviderEmptyFailureSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	const role = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}` + "\n\n"
	const stop = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	const ollama = `{"done":false,"message":{"role":"assistant","content":""}}`
	const sse = "text/event-stream"
	const jsonBody = "application/json"
	for _, tc := range []struct {
		name              string
		channel           int
		contentType, body string
		billable          bool
	}{
		{"xAI interrupted", constant.ChannelTypeXai, sse, role, false},
		{"xAI missing usage", constant.ChannelTypeXai, jsonBody, `{"choices":[]}`, false},
		{"xAI failed", constant.ChannelTypeXai, jsonBody, `{"choices":[{"message":{"content":""},"finish_reason":"error"}],"usage":{"prompt_tokens":10,"total_tokens":10}}`, false},
		{"xAI reasoning", constant.ChannelTypeXai, sse, `data: {"choices":[{"delta":{"reasoning_content":"hi"}}]}` + "\n\n", true},
		{"Cloudflare interrupted", constant.ChannelCloudflare, sse, role, false},
		{"Cloudflare failed", constant.ChannelCloudflare, jsonBody, `{"choices":[{"message":{"content":null},"finish_reason":"error"}]}`, false},
		{"Cloudflare normal stop", constant.ChannelCloudflare, sse, role + stop, true},
		{"Dify error", constant.ChannelTypeDify, sse, `data: {"event":"error","status":500}` + "\n\n", false},
		{"Dify workflow failure", constant.ChannelTypeDify, jsonBody, `{"data":{"status":"failed"}}`, false},
		{"Dify partial answer", constant.ChannelTypeDify, sse, `data: {"event":"message","answer":"hello"}` + "\n\n" + `data: {"event":"error"}` + "\n\n", true},
		{"Dify completed", constant.ChannelTypeDify, sse, `data: {"event":"message_end"}` + "\n\n", true},
		{"Cohere failed", constant.ChannelTypeCohere, jsonBody, `{"finish_reason":"ERROR","text":"","meta":{"billed_units":{"input_tokens":1000}}}`, false},
		{"Cohere completed", constant.ChannelTypeCohere, jsonBody, `{"finish_reason":"COMPLETE","text":""}`, true},
		{"Cohere stream failure", constant.ChannelTypeCohere, "application/x-ndjson", `{"event_type":"stream-end","is_finished":true,"finish_reason":"ERROR"}`, false},
		{"Cohere stream completed", constant.ChannelTypeCohere, "application/x-ndjson", `{"event_type":"stream-end","is_finished":true,"finish_reason":"COMPLETE"}`, true},
		{"Ollama interrupted", constant.ChannelTypeOllama, "application/x-ndjson", ollama, false},
		{"Ollama completed", constant.ChannelTypeOllama, "application/x-ndjson", `{"done":true,"message":{"role":"assistant","content":""}}`, true},
		{"Ollama unfinished JSON", constant.ChannelTypeOllama, jsonBody, ollama, false},
		{"Ollama partial tool", constant.ChannelTypeOllama, "application/x-ndjson", `{"done":false,"message":{"tool_calls":[{"function":{"name":"lookup"}}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: true})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{"type": tc.channel, "setting": fixture.channel.Setting}).Error)
			var attempts atomic.Int32
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.body)
			}
			rec := fixture.relayText(t, types.RelayFormatOpenAI, tc.contentType != jsonBody)
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, int32(1), attempts.Load())
			if tc.contentType == sse {
				assert.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
			}
			quota := 0
			if tc.billable {
				quota = 1000
			}
			assertResponsesWSAccounting(t, fixture, []int{quota})
		})
	}
}

// Input-only APIs must still charge for their work with the waiver enabled.
// Gemini embeddings share a relay mode with generation.
func TestInputOnlySettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	const batch = `{"embeddings":[{"values":[1,2]},{"values":[3,4]}],"usageMetadata":{"promptTokenCount":1000}}`
	for _, tc := range []struct {
		name                    string
		format                  types.RelayFormat
		channel                 int
		path, request, response string
	}{
		{"embedding", types.RelayFormatEmbedding, constant.ChannelTypeOpenAI, "/v1/embeddings",
			`{"model":"ws-billing","input":"hello"}`,
			`{"object":"list","data":[{"embedding":[1,2]}],"usage":{"prompt_tokens":1000,"total_tokens":1000}}`},
		{"gemini embedding", types.RelayFormatGemini, constant.ChannelTypeGemini, "/v1beta/models/ws-billing:embedContent",
			`{"model":"models/ws-billing","content":{"parts":[{"text":"hello"}]}}`,
			`{"embedding":{"values":[1,2]},"usageMetadata":{"promptTokenCount":1000}}`},
		{"gemini batch embedding", types.RelayFormatGemini, constant.ChannelTypeGemini, "/v1beta/models/ws-billing:batchEmbedContents",
			`{"requests":[{"model":"models/ws-billing","content":{"parts":[{"text":"hello"}]}},{"model":"models/ws-billing","content":{"parts":[{"text":"world"}]}}]}`,
			batch},
		{"OpenAI embedding via Gemini", types.RelayFormatEmbedding, constant.ChannelTypeGemini, "/v1/embeddings",
			`{"model":"ws-billing","input":["hello","world"]}`, batch},
		{"rerank", types.RelayFormatRerank, constant.ChannelTypeOpenAI, "/v1/rerank",
			`{"model":"ws-billing","query":"hello","documents":["hi","world"]}`,
			`{"results":[{"index":0,"relevance_score":0.8}],"usage":{"total_tokens":1000}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("input", p * 2)`, nil)
			fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: true})
			fields := map[string]any{"type": tc.channel, "setting": fixture.channel.Setting}
			convertedEmbedding := tc.format == types.RelayFormatEmbedding && tc.channel == constant.ChannelTypeGemini
			if tc.channel == constant.ChannelTypeGemini {
				// The requested action must survive mapping to a model without an embedding prefix.
				fields["model_mapping"] = `{"ws-billing":"vector-v2"}`
			}
			require.NoError(t, model.DB.Model(fixture.channel).Updates(fields).Error)
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				if convertedEmbedding {
					assert.Equal(t, "/v1beta/models/vector-v2:batchEmbedContents", r.URL.Path)
				}
				if tc.format == types.RelayFormatGemini {
					assert.Equal(t, strings.Replace(tc.path, "ws-billing", "vector-v2", 1), r.URL.Path)
					body, err := io.ReadAll(r.Body)
					if assert.NoError(t, err) {
						assert.JSONEq(t, strings.ReplaceAll(tc.request, "models/ws-billing", "models/vector-v2"), string(body))
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}
			recorder := fixture.relayHTTP(t, tc.format, tc.path, tc.request)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			if tc.format == types.RelayFormatGemini {
				assert.JSONEq(t, tc.response, recorder.Body.String())
			}
			if convertedEmbedding {
				var reply dto.OpenAIEmbeddingResponse
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &reply))
				require.Len(t, reply.Data, 2)
				assert.Equal(t, 1, reply.Data[1].Index)
			}
			assertResponsesWSAccounting(t, fixture, []int{1000})
			var log model.Log
			require.NoError(t, model.LOG_DB.Where("token_id = ?", fixture.token.Id).Take(&log).Error)
			assert.Zero(t, log.CompletionTokens)
			assert.NotContains(t, log.Other, "empty_failure")
		})
	}
}

func TestUnsupportedGeminiBatchEmbeddingDoesNotGenerate(t *testing.T) {
	require.NoError(t, i18n.Init())
	prevRetries, prevLog := common.RetryTimes, constant.ErrorLogEnabled
	common.RetryTimes, constant.ErrorLogEnabled = 1, false
	t.Cleanup(func() { common.RetryTimes, constant.ErrorLogEnabled = prevRetries, prevLog })
	fixture := newResponsesWSBillingTest(t, `tier("request",fixed(0.002))`, nil)
	fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{VertexKeyType: dto.VertexKeyTypeAPIKey})
	require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{
		"type": constant.ChannelTypeVertexAi, "settings": fixture.channel.OtherSettings,
		"model_mapping": `{"ws-billing":"gemini-embedding-001"}`,
	}).Error)
	var attempts atomic.Int32
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	rec := fixture.relayHTTP(t, types.RelayFormatGemini, "/v1beta/models/ws-billing:batchEmbedContents",
		`{"requests":[{"model":"models/ws-billing","content":{"parts":[{"text":"hello"}]}}]}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":"invalid_request"`)
	assert.Zero(t, attempts.Load())
	assertResponsesWSAccounting(t, fixture, nil)
}

func TestSubscriptionEmptyFailureSettlement(t *testing.T) {
	require.NoError(t, i18n.Init())
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, nil)
	require.NoError(t, model.DB.AutoMigrate(&model.SubscriptionPlan{}, &model.UserSubscription{}, &model.SubscriptionPreConsumeRecord{}))
	plan := &model.SubscriptionPlan{Title: "Text settlement", DurationUnit: model.SubscriptionDurationDay, DurationValue: 1, TotalAmount: 10000, QuotaResetPeriod: model.SubscriptionResetNever, Enabled: true}
	require.NoError(t, model.DB.Create(plan).Error)
	now := model.GetDBTimestamp()
	sub := &model.UserSubscription{UserId: fixture.user.Id, PlanId: plan.Id, AmountTotal: 10000, AmountUsed: 300, StartTime: now, EndTime: now + 3600, Status: "active"}
	require.NoError(t, model.DB.Create(sub).Error)
	t.Cleanup(func() {
		require.NoError(t, model.DB.Where("user_id = ?", fixture.user.Id).Delete(&model.SubscriptionPreConsumeRecord{}).Error)
		require.NoError(t, model.DB.Delete(sub).Error)
		require.NoError(t, model.DB.Delete(plan).Error)
		require.NoError(t, model.PurgeSubscriptionPlanCache())
	})
	require.NoError(t, model.UpdateUserSetting(fixture.user.Id, dto.UserSetting{BillingPreference: "subscription_only"}))
	fixture.channel.SetSetting(dto.ChannelSettings{NoChargeEmptyFailure: true})
	require.NoError(t, model.DB.Model(fixture.channel).Update("setting", fixture.channel.Setting).Error)
	const reply = `{"status":"incomplete","output":[],"usage":{"input_tokens":1000,"output_tokens":0}}`
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}
	recorder := fixture.relayText(t, types.RelayFormatOpenAIResponses, false)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.JSONEq(t, reply, recorder.Body.String())
	var reservation model.SubscriptionPreConsumeRecord
	require.NoError(t, model.DB.Where("user_id = ?", fixture.user.Id).Take(&reservation).Error)
	assert.EqualValues(t, 1000, reservation.PreConsumed)
	require.NoError(t, model.DB.First(sub, sub.Id).Error)
	assert.EqualValues(t, 300, sub.AmountUsed)
	assertResponsesWSAccounting(t, fixture, []int{0})
	assert.Zero(t, fixture.user.RequestCount)
}

// TEST_RESPONSES_SQL_DSN / TEST_RESPONSES_LOG_SQL_DSN optionally run these
// entry-point regressions against isolated real MySQL/PostgreSQL databases.
func TestResponsesStreamOutcomesPreserveAccounting(t *testing.T) {
	for _, observed := range []bool{false, true} {
		t.Run(fmt.Sprintf("observed=%t", observed), func(t *testing.T) {
			testResponsesStreamOutcomesPreserveAccounting(t, observed)
		})
	}
}

func testResponsesStreamOutcomesPreserveAccounting(t *testing.T, observed bool) {
	for _, transport := range []string{"websocket", "http-sse"} {
		for _, tc := range []struct {
			name, expression, terminal string
			// sseTerminal is the flat error envelope used by the Responses SSE
			// protocol; the WebSocket protocol nests the error instead.
			sseTerminal string
			delta       bool
			failed      bool
			// rejection: the upstream refused the request itself, a
			// successful call.
			rejection bool
		}{
			{name: "failed-null-fixed", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"response.failed","response":{"id":"first","status":"failed","usage":null,"error":{"code":"server_error","message":"sensitive upstream detail"}}}`, failed: true},
			{name: "failed-missing-fixed", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"response.failed","response":{"id":"first","status":"failed"}}`, failed: true},
			{name: "failed-actual-usage", expression: `tier("input", p * 2)`, terminal: `{"type":"response.failed","response":{"id":"first","status":"failed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`, failed: true},
			{name: "failed-estimated-output", expression: `tier("output", c * 2000)`, terminal: `{"type":"response.failed","response":{"id":"first","status":"failed","usage":null}}`, delta: true, failed: true},
			{name: "error-after-created", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"error","status":500,"error":{"type":"server_error","code":"server_error","message":"Internal server error"}}`, sseTerminal: `{"type":"error","code":"server_error","message":"Internal server error","param":null,"sequence_number":2}`, failed: true},
			{name: "business-error-after-created", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"Input too long"}}`, sseTerminal: `{"type":"error","code":"context_length_exceeded","message":"Input too long","param":null,"sequence_number":2}`, failed: true, rejection: true},
			{name: "completed-at-output-limit", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"response.incomplete","response":{"id":"first","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":1000,"output_tokens":1,"total_tokens":1001}}}`},
			{name: "cut-by-content-filter", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"response.incomplete","response":{"id":"first","status":"incomplete","incomplete_details":{"reason":"content_filter"},"usage":{"input_tokens":1000,"output_tokens":1,"total_tokens":1001}}}`},
			{name: "completed-zero-fixed", expression: `tier("request", fixed(0.002))`, terminal: `{"type":"response.completed","response":{"id":"first","status":"completed","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}}`},
		} {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				observations := observeResponsesWS(t, observed)
				events := []string{`{"type":"response.created","response":{"id":"first","status":"in_progress"}}`}
				if tc.delta {
					events = append(events, `{"type":"response.output_text.delta","delta":"hello"}`)
				}
				terminal := tc.terminal
				if transport == "http-sse" && tc.sseTerminal != "" {
					terminal = tc.sseTerminal
				}
				events = append(events, terminal)
				fixture := newResponsesWSBillingTest(t, tc.expression, func(ws *websocket.Conn, _ *http.Request) {
					for turn := 0; ; turn++ {
						_, request, err := ws.ReadMessage()
						if err != nil {
							return
						}
						var body map[string]any
						if !assert.NoError(t, common.Unmarshal(request, &body)) {
							return
						}
						assert.Equal(t, "planner", body["stream_id"])
						assert.Equal(t, "gpt-4o", body["model"])
						output := events
						if transport == "http-sse" || turn > 0 {
							output = []string{`{"type":"response.completed","stream_id":"planner","response":{"id":"second","status":"completed","usage":{"input_tokens":1000,"output_tokens":1,"total_tokens":1001}}}`}
						}
						for _, event := range output {
							if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
								return
							}
						}
					}
				}, events...)
				setting.ModelRequestRateLimitEnabled = true
				setting.ModelRequestRateLimitDurationMinutes = 1
				setting.ModelRequestRateLimitSuccessCount = 1
				setting.ModelRequestRateLimitCount = 0
				if transport == "http-sse" {
					request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hi","stream":true,"max_output_tokens":1}`))
					require.NoError(t, err)
					request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
					request.Header.Set("Content-Type", "application/json")
					response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
					require.NoError(t, err)
					body, err := io.ReadAll(response.Body)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					assert.Equal(t, http.StatusOK, response.StatusCode)
					assert.Contains(t, string(body), terminal)
				} else {
					require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","stream_id":"planner","model":"ws-billing","input":"hi","max_output_tokens":1}`)))
					for _, expected := range events {
						actual, err := common.Marshal(readResponsesWSTestEvent(t, fixture.client))
						require.NoError(t, err)
						assert.JSONEq(t, expected, string(actual), "upstream frames must be delivered once and unchanged")
					}
				}
				quotas := []int{1000}
				if tc.failed {
					// The first terminal must complete settlement and middleware before
					// admitting this immediately following request.
					require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","stream_id":"planner","model":"ws-billing","input":"next","max_output_tokens":1}`)))
					assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
					quotas = append(quotas, 1000)
				}
				require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","event_id":"limited","stream_id":"planner","model":"ws-billing","input":"limited"}`)))
				limited := readResponsesWSTestEvent(t, fixture.client)
				assert.Equal(t, float64(http.StatusTooManyRequests), limited["status"])
				assert.Equal(t, "planner", limited["stream_id"])
				assert.Equal(t, "limited", limited["event_id"])
				fixture.closeAndWait(t)
				assertResponsesWSAccounting(t, fixture, quotas)
				var logs []model.Log
				require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeConsume).Order("id").Find(&logs).Error)
				require.Len(t, logs, len(quotas))
				var other map[string]any
				require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
				stream := other["stream_status"].(map[string]any)
				if tc.failed {
					assert.Equal(t, "error", stream["status"])
					assert.Equal(t, "failed", stream["response_status"])
				} else {
					assert.Equal(t, "ok", stream["status"])
					if tc.name == "completed-at-output-limit" || tc.name == "cut-by-content-filter" {
						assert.Equal(t, "incomplete", stream["response_status"])
					} else {
						assert.Equal(t, "completed", stream["response_status"])
					}
				}
				assert.NotContains(t, logs[0].Other, "sensitive upstream detail")
				// The reason of a filtered answer is logged for administrators.
				if tc.name == "cut-by-content-filter" {
					assert.Contains(t, logs[0].Other, `"reject_reason":"openai_finish_reason=content_filter"`)
				} else {
					assert.NotContains(t, logs[0].Other, "reject_reason")
				}
				expectedRequests, expectedSuccesses := int64(len(quotas)), int64(1)
				if tc.rejection {
					expectedSuccesses++
				}
				requests, successes := waitPerfCounters(t, expectedRequests)
				assert.Equal(t, expectedRequests, requests)
				assert.Equal(t, expectedSuccesses, successes)
				if !observed {
					return
				}
				// One observation per settlement, in order; the rate-limited
				// request settles nothing and is not observed.
				got := observations.all()
				require.Len(t, got, len(quotas))
				first := got[0]
				assert.Equal(t, fixture.channel.Id, first.ChannelID)
				assert.Equal(t, types.RelayFormat(types.RelayFormatOpenAIResponses), first.ClientFormat)
				assert.True(t, first.Stream)
				switch {
				case tc.failed:
					assert.Equal(t, relaycommon.UsageStateFailed, first.UsageState)
					assert.Equal(t, relaycommon.UsageOutcomeFailed, first.Outcome)
				case tc.name == "completed-at-output-limit":
					assert.Equal(t, relaycommon.UsageStateReported, first.UsageState)
					assert.Equal(t, relaycommon.UsageOutcomeIncompletePrefix+"max_output_tokens", first.Outcome)
					assert.Equal(t, 1000, first.PromptTokens)
					assert.Equal(t, 1, first.CompletionTokens)
				case tc.name == "cut-by-content-filter":
					assert.Equal(t, relaycommon.UsageStateReported, first.UsageState)
					assert.Equal(t, relaycommon.UsageOutcomeRejectedContentFilter, first.Outcome)
				default:
					assert.Equal(t, relaycommon.UsageStateMissingOther, first.UsageState)
					assert.Equal(t, relaycommon.UsageOutcomeCompleted, first.Outcome)
				}
				for _, next := range got[1:] {
					assert.Equal(t, relaycommon.UsageStateReported, next.UsageState)
					assert.Equal(t, relaycommon.UsageOutcomeCompleted, next.Outcome)
				}
			})
		}
	}
}

func TestResponsesHTTPHealthCountsFinalResult(t *testing.T) {
	for _, tc := range []struct {
		name, code            string
		firstStatus, attempts int
		// status is what the client receives; healthy, whether the one
		// sample of the request is a success.
		status  int
		healthy bool
	}{
		{"upstream rejection is a successful call", "context_length_exceeded", 400, 1, http.StatusBadRequest, true},
		{"credentials rejected as 400", "invalid_api_key", 400, 1, http.StatusBadRequest, false},
		{"retry succeeds", "server_error", 500, 2, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {})
			oldRetries := common.RetryTimes
			common.RetryTimes = 1
			t.Cleanup(func() { common.RetryTimes = oldRetries })
			var attempts atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if attempts.Add(1) == 1 {
					w.WriteHeader(tc.firstStatus)
					_, _ = fmt.Fprintf(w, `{"error":{"type":"%s","code":"%s","message":"test rejection"}}`, tc.code, tc.code)
					return
				}
				_, _ = fmt.Fprint(w, `{"id":"completed","status":"completed","usage":{"input_tokens":1000,"output_tokens":1,"total_tokens":1001}}`)
			}))
			t.Cleanup(upstream.Close)
			require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", "responses-ws-upstream").Update("base_url", upstream.URL).Error)
			request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello"}`))
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
			request.Header.Set("Content-Type", "application/json")
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			_, err = io.Copy(io.Discard, response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			select {
			case <-fixture.httpDone:
			case <-time.After(3 * time.Second):
				t.Fatal("HTTP request did not finish")
			}
			fixture.closeAndWait(t)
			assert.Equal(t, int64(tc.attempts), attempts.Load())
			assert.Equal(t, tc.status, response.StatusCode)
			requests, successes := waitPerfCounters(t, 1)
			assert.Equal(t, int64(1), requests)
			if tc.healthy {
				assert.Equal(t, int64(1), successes)
			} else {
				assert.Zero(t, successes)
			}
		})
	}
}

// Keepalive end to end through Relay: the upstream holds its answer until the
// client has read a keepalive, so the response is committed before the
// upstream decides how the attempt ends. A second request then shows whether
// the success limiter (SuccessCount 1) counted the first one as a success.
func TestResponsesHTTPKeepAlive(t *testing.T) {
	// The success limiter's 429 is translated.
	require.NoError(t, i18n.Init())
	const completed = `{"id":"completed","status":"completed","usage":{"input_tokens":1000,"output_tokens":1,"total_tokens":1001}}`
	for _, tc := range []struct {
		name     string
		disabled bool
		stream   bool
		statuses []int // upstream status per attempt
		// the upstream pauses after its first event instead of before it
		afterCreated bool
		frame        string
		attempts     int64
		success      bool
	}{
		{name: "json body follows whitespace", statuses: []int{200}, frame: "\n", attempts: 1, success: true},
		{name: "retry after keepalive", statuses: []int{500, 200}, frame: "\n", attempts: 2, success: true},
		{name: "error after keepalive", statuses: []int{400}, frame: "\n", attempts: 1},
		// The OpenAI SDK stream helpers reject any event ahead of
		// response.created; Codex only counts events.
		{name: "stream pings before events", stream: true, statuses: []int{200}, frame: ": PING\n\n", attempts: 1, success: true},
		{name: "stream keepalive event after the first event", stream: true, afterCreated: true, statuses: []int{200}, frame: "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n", attempts: 1, success: true},
		{name: "disabled", disabled: true, statuses: []int{400}, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {})
			settings := operation_setting.GetGeneralSetting()
			previous := *settings
			t.Cleanup(func() { *settings = previous })
			settings.PingIntervalEnabled, settings.NonStreamPingEnabled, settings.PingIntervalSeconds = !tc.disabled, true, 1
			oldRetries := common.RetryTimes
			common.RetryTimes = 1
			t.Cleanup(func() { common.RetryTimes = oldRetries })
			setting.ModelRequestRateLimitEnabled = true
			setting.ModelRequestRateLimitDurationMinutes = 1
			setting.ModelRequestRateLimitSuccessCount = 1
			setting.ModelRequestRateLimitCount = 0

			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseUpstream := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releaseUpstream)
			var attempts atomic.Int64
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				attempt := int(attempts.Add(1))
				if attempt == 1 && !tc.afterCreated {
					<-release
				}
				status := tc.statuses[min(attempt, len(tc.statuses))-1]
				if tc.stream && status == http.StatusOK {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"completed\",\"status\":\"in_progress\"}}\n\n")
					if tc.afterCreated {
						w.(http.Flusher).Flush()
						<-release
					}
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":%s}\n\n", completed)
					_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = fmt.Fprint(w, completed)
					return
				}
				code := "context_length_exceeded"
				if status >= http.StatusInternalServerError {
					code = "server_error"
				}
				_, _ = fmt.Fprintf(w, `{"error":{"type":"%s","code":"%s","message":"test rejection"}}`, code, code)
			}
			send := func() *http.Response {
				body := `{"model":"ws-billing","input":"hello"}`
				if tc.stream {
					body = `{"model":"ws-billing","input":"hello","stream":true}`
				}
				request, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(body))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
				request.Header.Set("Content-Type", "application/json")
				response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
				require.NoError(t, err)
				return response
			}
			waitRelay := func() {
				select {
				case <-fixture.httpDone:
				case <-time.After(10 * time.Second):
					t.Fatal("HTTP request did not finish")
				}
			}

			if tc.disabled {
				// Without keepalive nothing is sent before the upstream answers.
				releaseUpstream()
			}
			response := send()
			reader := bufio.NewReader(response.Body)
			var head string
			for tc.afterCreated && !strings.HasSuffix(head, "\n\n") {
				line, err := reader.ReadString('\n')
				require.NoError(t, err)
				if head == "" && line == ": PING\n" {
					// A keepalive ahead of the first event stays a comment.
					_, err = reader.ReadString('\n')
					require.NoError(t, err)
					continue
				}
				head += line
			}
			frame := make([]byte, len(tc.frame))
			_, err := io.ReadFull(reader, frame)
			require.NoError(t, err)
			assert.Equal(t, tc.frame, string(frame))
			releaseUpstream()
			rest, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			waitRelay()
			assert.Equal(t, tc.attempts, attempts.Load())
			payload := strings.TrimLeft(string(rest), "\n")

			switch {
			case tc.disabled:
				assert.Equal(t, http.StatusBadRequest, response.StatusCode)
				assert.Equal(t, string(rest), payload, "no keepalive bytes without the switch")
				assert.Contains(t, payload, "test rejection")
			case tc.stream:
				assert.Equal(t, http.StatusOK, response.StatusCode)
				assert.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
				events := head + payload
				assert.True(t, strings.HasPrefix(events, "event: response.created\ndata: "), events)
				assert.Contains(t, events, "event: response.completed\ndata: ")
				assert.NotContains(t, events, "keepalive", "one keepalive per idle interval")
			default:
				// The status line went out with the first keepalive; the body is
				// whitespace followed by one JSON document either way.
				assert.Equal(t, http.StatusOK, response.StatusCode)
				assert.Equal(t, "application/json", response.Header.Get("Content-Type"))
				if tc.success {
					assert.JSONEq(t, completed, payload)
					break
				}
				var failure struct {
					Error struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				require.NoError(t, common.UnmarshalJsonStr(payload, &failure), payload)
				assert.Equal(t, "context_length_exceeded", failure.Error.Code)
				assert.Contains(t, failure.Error.Message, "test rejection")
			}

			// Middleware reads the handler's status, not the keepalive's 200.
			next := send()
			_, err = io.Copy(io.Discard, next.Body)
			require.NoError(t, err)
			require.NoError(t, next.Body.Close())
			if tc.success {
				assert.Equal(t, http.StatusTooManyRequests, next.StatusCode)
				return
			}
			waitRelay()
			assert.Equal(t, http.StatusBadRequest, next.StatusCode)
		})
	}
}

// A non-stream chat request whose upstream answers with SSE anyway is relayed
// as a stream. JSON keepalive ends at the first byte of that stream, so the
// stream scanner's own pings must keep the rest of it alive: the upstream only
// finishes once the client has seen one.
func TestChatKeepAliveKeepsForcedStreamAlive(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {})
	settings := operation_setting.GetGeneralSetting()
	previous := *settings
	t.Cleanup(func() { *settings = previous })
	settings.PingIntervalEnabled, settings.NonStreamPingEnabled, settings.PingIntervalSeconds = true, true, 1

	sawPing := make(chan struct{})
	var sawPingOnce sync.Once
	releaseUpstream := func() { sawPingOnce.Do(func() { close(sawPing) }) }
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"hi"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-sawPing
		_, _ = fmt.Fprint(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}
	done := make(chan struct{})
	engine := gin.New()
	engine.POST("/v1/chat/completions", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer close(done)
		Relay(c, types.RelayFormatOpenAI)
	})
	gateway := httptest.NewServer(engine)
	t.Cleanup(gateway.Close)
	// Runs before Close, so a failing test cannot leave the upstream blocked.
	t.Cleanup(releaseUpstream)

	request, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"ws-billing","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	require.NoError(t, err)
	defer response.Body.Close()

	reader := bufio.NewReader(response.Body)
	var body strings.Builder
	for {
		line, err := reader.ReadString('\n')
		body.WriteString(line)
		if line == ": PING\n" {
			releaseUpstream()
		}
		if err == io.EOF {
			break
		}
		require.NoError(t, err, "no keepalive reached the client during the upstream's pause")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("relay did not finish")
	}
	assert.Contains(t, body.String(), "data: {\"id\":\"c1\"")
	assert.True(t, strings.HasSuffix(body.String(), "data: [DONE]\n\n"), body.String())
}

func TestResponsesWebSocketLocalErrorsKeepStreamIdentity(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {
		t.Error("local rejection reached upstream")
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","event_id":"invalid","stream_id":"planner","model":"ws-billing","max_output_tokens":18446744073709551615}`)))
	invalid := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, float64(http.StatusBadRequest), invalid["status"])
	assert.Equal(t, "planner", invalid["stream_id"])
	assert.Equal(t, "invalid", invalid["event_id"])
	fixture.token.Status = common.TokenStatusDisabled
	require.NoError(t, fixture.token.SelectUpdate())
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","event_id":"revoked","stream_id":"planner","model":"ws-billing","input":"hi"}`)))
	revoked := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, float64(http.StatusUnauthorized), revoked["status"])
	assert.Equal(t, "planner", revoked["stream_id"])
	assert.Equal(t, "revoked", revoked["event_id"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, nil)
}

func TestResponsesWebSocketAmbiguousControlErrorClosesAndSettlesOnce(t *testing.T) {
	const terminal = `{"type":"error","status":500,"error":{"type":"server_error","code":"server_error","message":"Internal server error"}}`
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"active","status":"in_progress"}}`))) {
			return
		}
		_, cancel, err := ws.ReadMessage()
		if !assert.NoError(t, err) {
			return
		}
		assert.Contains(t, string(cancel), `"type":"response.cancel"`)
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(terminal))) {
			return
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","response_id":"active"}`)))
	body, err := common.Marshal(readResponsesWSTestEvent(t, fixture.client))
	require.NoError(t, err)
	assert.JSONEq(t, terminal, string(body))
	_, _, err = fixture.client.ReadMessage()
	// A dropped socket would read as a synthetic 1006; 1011 is the gateway's frame.
	var closeErr *websocket.CloseError
	require.ErrorAs(t, err, &closeErr, "an unattributed error must close the connection instead of remaining busy")
	assert.Equal(t, websocket.CloseInternalServerErr, closeErr.Code)
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1000})
}

// Every way a session ends sends the client a close frame whose code says
// why. A dropped socket would read as a synthetic 1006 close error, so a
// received 1000, 1001, 1008 or 1011 proves the gateway sent the frame.
func TestResponsesWebSocketCloseCodes(t *testing.T) {
	require.NoError(t, i18n.Init())
	const (
		created   = `{"type":"response.created","response":{"id":"active","status":"in_progress"}}`
		delta     = `{"type":"response.output_text.delta","delta":"hello"}`
		completed = `{"type":"response.completed","response":{"id":"active","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`
	)
	for _, tc := range []struct {
		name   string
		events []string // upstream events after the create, all relayed
		// After the events, and after the client read them with waitClient,
		// upstream sends upstreamClose or drops the socket. Otherwise it reads
		// until the gateway closes the connection.
		upstreamClose    int
		drop, waitClient bool
		timeout          bool
		end              func(*testing.T, *responsesWSBillingTest)
		code             int
		reason           string
		upstreamCode     int // the close code upstream receives, when checked
	}{
		{name: "upstream closes after completion", events: []string{completed}, upstreamClose: websocket.CloseNormalClosure, code: websocket.CloseNormalClosure, reason: "upstream connection closed"},
		{name: "idle upstream goes away", events: []string{completed}, waitClient: true, upstreamClose: websocket.CloseGoingAway, code: websocket.CloseGoingAway, reason: "upstream connection closed"},
		{name: "idle upstream drops", events: []string{completed}, waitClient: true, drop: true, code: websocket.CloseInternalServerErr, reason: "upstream connection closed"},
		// A normal upstream close still truncates the active response.
		{name: "upstream closes mid-response", events: []string{created, delta}, upstreamClose: websocket.CloseNormalClosure, code: websocket.CloseInternalServerErr, reason: "upstream connection closed"},
		{name: "upstream drops mid-response", events: []string{created, delta}, drop: true, code: websocket.CloseInternalServerErr, reason: "upstream connection closed"},
		{name: "upstream response times out", events: []string{created}, timeout: true, code: websocket.CloseInternalServerErr, reason: "upstream response timed out", upstreamCode: websocket.CloseInternalServerErr},
		{name: "client closes", events: []string{completed}, end: func(t *testing.T, fixture *responsesWSBillingTest) {
			require.NoError(t, fixture.client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)))
		}, code: websocket.CloseNormalClosure, upstreamCode: websocket.CloseNormalClosure},
		{name: "channel disabled", events: []string{completed}, end: func(t *testing.T, fixture *responsesWSBillingTest) {
			require.Equal(t, 1, service.CloseActiveWebSocketsForChannel(fixture.channel.Id, service.ChannelDisabledCloseReason))
		}, code: websocket.ClosePolicyViolation, reason: service.ChannelDisabledCloseReason, upstreamCode: websocket.ClosePolicyViolation},
		{name: "token revoked", events: []string{completed}, end: func(t *testing.T, fixture *responsesWSBillingTest) {
			fixture.token.Status = common.TokenStatusDisabled
			require.NoError(t, fixture.token.SelectUpdate())
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"again"}`)))
			assert.Equal(t, float64(http.StatusUnauthorized), readResponsesWSTestEvent(t, fixture.client)["status"])
		}, code: websocket.ClosePolicyViolation, upstreamCode: websocket.ClosePolicyViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientRead := make(chan struct{})
			upstreamCodes := make(chan int, 2)
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
				defaultClose := ws.CloseHandler()
				ws.SetCloseHandler(func(code int, text string) error {
					upstreamCodes <- code
					return defaultClose(code, text)
				})
				if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
					return
				}
				for _, event := range tc.events {
					if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
						return
					}
				}
				if tc.waitClient {
					<-clientRead
				}
				if tc.drop {
					return
				}
				if tc.upstreamClose != 0 && !assert.NoError(t, ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(tc.upstreamClose, "upstream shutdown"), time.Now().Add(time.Second))) {
					return
				}
				for {
					if _, _, err := ws.ReadMessage(); err != nil {
						return
					}
				}
			})
			if tc.timeout {
				constant.StreamingTimeout = 1
			}
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
			for _, event := range tc.events {
				actual, err := common.Marshal(readResponsesWSTestEvent(t, fixture.client))
				require.NoError(t, err)
				assert.JSONEq(t, event, string(actual))
			}
			close(clientRead)
			if tc.end != nil {
				tc.end(t, fixture)
			}
			require.NoError(t, fixture.client.SetReadDeadline(time.Now().Add(5*time.Second)))
			_, _, err := fixture.client.ReadMessage()
			var closeErr *websocket.CloseError
			require.ErrorAs(t, err, &closeErr)
			assert.Equal(t, tc.code, closeErr.Code)
			assert.Equal(t, tc.reason, closeErr.Text)
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, []int{1000})
			if tc.upstreamCode != 0 {
				require.Len(t, upstreamCodes, 1)
				assert.Equal(t, tc.upstreamCode, <-upstreamCodes)
			}
		})
	}
}

// A control event queued while another is still outstanding is rejected
// locally instead of reaching upstream twice.
func TestResponsesWebSocketRejectsSecondControlWhileOnePending(t *testing.T) {
	receivedCancel := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"active","status":"in_progress"}}`))) {
			return
		}
		_, cancel, err := ws.ReadMessage()
		if !assert.NoError(t, err) || !assert.Contains(t, string(cancel), `"event_id":"first-cancel"`) {
			return
		}
		receivedCancel <- struct{}{}
		<-release
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"active","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`))) {
			return
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","event_id":"first-cancel","response_id":"active"}`)))
	select {
	case <-receivedCancel:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not receive the first cancel")
	}
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","event_id":"second-cancel","response_id":"active"}`)))
	rejected := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, "error", rejected["type"])
	assert.Equal(t, float64(http.StatusBadRequest), rejected["status"])
	assert.Equal(t, "second-cancel", rejected["event_id"])
	rejectedError, _ := rejected["error"].(map[string]any)
	assert.Contains(t, rejectedError["message"], "already pending")
	release <- struct{}{}
	assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1000})
}

// A control error resolves the outstanding control, so a corrected cancel is
// forwarded instead of being rejected as still pending.
func TestResponsesWebSocketAcceptsCancelAfterControlError(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"active","status":"in_progress"}}`))) {
			return
		}
		_, cancel, err := ws.ReadMessage()
		if !assert.NoError(t, err) || !assert.JSONEq(t, `{"type":"response.cancel","response_id":"wrong"}`, string(cancel)) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"response_not_found","message":"No such response"}}`))) {
			return
		}
		_, cancel, err = ws.ReadMessage()
		if !assert.NoError(t, err) || !assert.JSONEq(t, `{"type":"response.cancel","response_id":"active"}`, string(cancel)) {
			return
		}
		if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancelled","response":{"id":"active","status":"cancelled","usage":{"input_tokens":1000,"output_tokens":0,"total_tokens":1000}}}`))) {
			return
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","response_id":"wrong"}`)))
	cancelError := readResponsesWSTestEvent(t, fixture.client)
	assert.Equal(t, "error", cancelError["type"])
	assert.Equal(t, float64(http.StatusBadRequest), cancelError["status"])
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.cancel","response_id":"active"}`)))
	assert.Equal(t, "response.cancelled", readResponsesWSTestEvent(t, fixture.client)["type"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1000})
}

// A late error that names the previous response must not end the request
// that follows it on the same connection, whether that response completed or
// failed.
func TestResponsesWebSocketIgnoresLateErrorForPreviousResponse(t *testing.T) {
	for _, tc := range []struct {
		name, firstTerminal, firstTerminalType string
	}{
		{name: "after completed", firstTerminalType: "response.completed", firstTerminal: `{"type":"response.completed","response":{"id":"first","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`},
		{name: "after error", firstTerminalType: "error", firstTerminal: `{"type":"error","response_id":"first","status":500,"error":{"type":"server_error","code":"server_error","message":"Internal server error"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
				for _, turn := range [][]string{
					{`{"type":"response.created","response":{"id":"first","status":"in_progress"}}`, tc.firstTerminal},
					{
						`{"type":"error","response_id":"first","status":500,"error":{"type":"server_error","code":"server_error","message":"late failure"}}`,
						`{"type":"response.created","response":{"id":"second","status":"in_progress"}}`,
						`{"type":"response.completed","response":{"id":"second","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`,
					},
				} {
					if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
						return
					}
					for _, event := range turn {
						if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
							return
						}
					}
				}
				_, _, _ = ws.ReadMessage()
			})
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"first"}`)))
			assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
			assert.Equal(t, tc.firstTerminalType, readResponsesWSTestEvent(t, fixture.client)["type"])
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"second"}`)))
			created := readResponsesWSTestEvent(t, fixture.client)
			require.Equal(t, "response.created", created["type"], "the late error must not reach the client or end the request: %v", created)
			assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, []int{1000, 1000})
		})
	}
}

// An error that names a different response than the active one is relayed to
// the client and leaves the active generation running.
func TestResponsesWebSocketForwardsErrorForOtherResponseWithoutEndingRequest(t *testing.T) {
	const strayError = `{"type":"error","response_id":"other","status":500,"error":{"type":"server_error","code":"server_error","message":"unrelated failure"}}`
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
			return
		}
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"active","status":"in_progress"}}`,
			strayError,
			`{"type":"response.completed","response":{"id":"active","status":"completed","usage":{"input_tokens":1000,"output_tokens":10,"total_tokens":1010}}}`,
		} {
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
				return
			}
		}
		_, _, _ = ws.ReadMessage()
	})
	require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
	assert.Equal(t, "response.created", readResponsesWSTestEvent(t, fixture.client)["type"])
	stray, err := common.Marshal(readResponsesWSTestEvent(t, fixture.client))
	require.NoError(t, err)
	assert.JSONEq(t, strayError, string(stray))
	assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
	fixture.closeAndWait(t)
	assertResponsesWSAccounting(t, fixture, []int{1000})
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
	require.Len(t, logs, 1)
	var other map[string]any
	require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
	stream, _ := other["stream_status"].(map[string]any)
	assert.Equal(t, "ok", stream["status"])
	assert.Equal(t, "completed", stream["response_status"])
}

// A request with generate false only loads its prompt. Its log says that it got
// what it asked for, so it is not refunded as an empty answer; the same usage
// without that member is.
func TestResponsesWebSocketLogsARequestForNoOutputAsAnswered(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		for _, id := range []string{"warm", "empty"} {
			if _, _, err := ws.ReadMessage(); !assert.NoError(t, err) {
				return
			}
			event := `{"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[],"usage":{"input_tokens":1000,"output_tokens":0,"total_tokens":1000}}}`
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(event))) {
				return
			}
		}
		_, _, _ = ws.ReadMessage()
	})
	for _, member := range []string{`"generate":false,`, ""} {
		require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create",`+member+`"model":"ws-billing","input":"hi"}`)))
		assert.Equal(t, "response.completed", readResponsesWSTestEvent(t, fixture.client)["type"])
	}
	fixture.closeAndWait(t)
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Order("id").Find(&logs).Error)
	require.Len(t, logs, 2)
	for i, answered := range []bool{true, false} {
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(logs[i].Other, &other))
		adminInfo, _ := other["admin_info"].(map[string]any)
		assert.Equal(t, answered, adminInfo["answered"])
	}
}

// Requests rejected before a RelayInfo exists reach the model health sampler
// with the HTTP classification: routing failures count against the model,
// business rejections such as a token model limit do not.
func TestResponsesWebSocketPreRoutingRejectionsFollowHealthClassification(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		name    string
		reject  func(*testing.T, *responsesWSBillingTest)
		status  int
		sampled bool
	}{
		{name: "no eligible channel", status: http.StatusServiceUnavailable, sampled: true, reject: func(t *testing.T, fixture *responsesWSBillingTest) {
			require.NoError(t, model.DB.Model(&model.Ability{}).Where("channel_id = ?", fixture.channel.Id).Update("enabled", false).Error)
		}},
		{name: "token model limit", status: http.StatusForbidden, reject: func(t *testing.T, fixture *responsesWSBillingTest) {
			// Update through the model so the cached token is invalidated.
			fixture.token.ModelLimitsEnabled = true
			fixture.token.ModelLimits = "other-model"
			require.NoError(t, fixture.token.Update())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(*websocket.Conn, *http.Request) {
				t.Error("rejected request reached upstream")
			})
			tc.reject(t, fixture)
			require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
			rejected := readResponsesWSTestEvent(t, fixture.client)
			assert.Equal(t, "error", rejected["type"])
			assert.Equal(t, float64(tc.status), rejected["status"])
			fixture.closeAndWait(t)
			assertResponsesWSAccounting(t, fixture, nil)
			if !tc.sampled {
				keys, err := common.RDB.Keys(context.Background(), "perf:ws-billing:*").Result()
				require.NoError(t, err)
				assert.Empty(t, keys, "a business rejection must not affect model health")
				return
			}
			requests, successes := waitPerfCounters(t, 1)
			assert.Equal(t, int64(1), requests)
			assert.Zero(t, successes)
		})
	}
}

// A moderated channel checks every response.create of a connection before
// anything is written upstream: a flagged first event never dials, a flagged
// event on a locked connection is answered with an error event while the
// socket stays open, a failed check answers 503, and rejected events are
// refunded. The check runs before the payload builder, so a clean event
// still goes out under the channel's model mapping.
func TestResponsesWebSocketModeratesEachCreate(t *testing.T) {
	require.NoError(t, i18n.Init())
	var creates atomic.Int32
	fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
		for index := 1; ; index++ {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
			creates.Add(1)
			terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_mod_%d","status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}}`, index)
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(terminal))) {
				return
			}
		}
	})
	var moderationFails atomic.Bool
	var moderationCalls atomic.Int32
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/moderations" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		moderationCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if moderationFails.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"The server had an error","type":"server_error"}}`)
			return
		}
		flagged := strings.Contains(string(body), "MOD-FLAG-SEXUAL")
		_, _ = fmt.Fprintf(w, `{"id":"modr-ws","model":"omni-moderation-2024-09-26","results":[{"flagged":%t,"categories":{"sexual":%t},"category_scores":{"sexual":0.9},"category_applied_input_types":{"sexual":["text"]}}]}`, flagged, flagged)
	}
	fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AllowServiceTier: true, ModerationEnabled: true})
	require.NoError(t, model.DB.Model(fixture.channel).Update("settings", fixture.channel.OtherSettings).Error)
	create := func(input string) map[string]any {
		require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"`+input+`"}`)))
		return readResponsesWSTestEvent(t, fixture.client)
	}
	assertRejected := func(t *testing.T, event map[string]any, status int, code string) {
		t.Helper()
		assert.Equal(t, "error", event["type"], event)
		assert.Equal(t, float64(status), event["status"], event)
		eventError, _ := event["error"].(map[string]any)
		assert.Equal(t, code, eventError["code"], event)
	}

	assertRejected(t, create("MOD-FLAG-SEXUAL on a fresh connection"), http.StatusBadRequest, "content_moderation_flagged")
	assert.Zero(t, fixture.connections.Load(), "a flagged first event never dials")

	assert.Equal(t, "response.completed", create("a clean question")["type"])
	assert.Equal(t, int32(1), creates.Load())

	assertRejected(t, create("MOD-FLAG-SEXUAL on the locked connection"), http.StatusBadRequest, "content_moderation_flagged")
	moderationFails.Store(true)
	assertRejected(t, create("a question while moderation is down"), http.StatusServiceUnavailable, "content_moderation_unavailable")
	moderationFails.Store(false)
	assert.Equal(t, int32(1), creates.Load(), "no rejected event reached the upstream")

	assert.Equal(t, "response.completed", create("another clean question")["type"], "the socket stays open")
	assert.Equal(t, int32(2), creates.Load())
	assert.Equal(t, int32(5), moderationCalls.Load())

	fixture.closeAndWait(t)
	require.Eventually(t, func() bool {
		require.NoError(t, model.DB.First(fixture.token, fixture.token.Id).Error)
		return fixture.token.RemainQuota == 3000-2000
	}, 3*time.Second, 10*time.Millisecond, "rejected events are refunded")
	assertResponsesWSAccounting(t, fixture, []int{1000, 1000})

	var consumed model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Order("id").First(&consumed).Error)
	var other struct {
		RequestConversion []string `json:"request_conversion"`
		ResponseModel     struct {
			UpstreamModel string `json:"upstream_model"`
		} `json:"response_model"`
		AdminInfo struct {
			Moderation struct {
				Status    string `json:"status"`
				ChannelID int    `json:"channel_id"`
			} `json:"moderation"`
		} `json:"admin_info"`
	}
	require.NoError(t, common.UnmarshalJsonStr(consumed.Other, &other))
	assert.Equal(t, "gpt-4o", other.ResponseModel.UpstreamModel, "the payload builder ran after the check")
	assert.NotEmpty(t, other.RequestConversion)
	assert.Equal(t, "passed", other.AdminInfo.Moderation.Status)
	assert.Equal(t, fixture.channel.Id, other.AdminInfo.Moderation.ChannelID)
	var rejected []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeModeration).Order("id").Find(&rejected).Error)
	require.Len(t, rejected, 3)
	assert.Equal(t, []string{"responses-ws-billing-ws-0", "responses-ws-billing-ws-2", "responses-ws-billing-ws-3"}, []string{rejected[0].RequestId, rejected[1].RequestId, rejected[2].RequestId})
}

// A moderation call that says the key is unusable, on the first event of a
// connection, is the channel's error: nothing is dialled with that key, the
// key is disabled and the event moves to the next key; with no retry left the
// event gets the failed check's 503 and the socket stays open. A locked
// connection cannot move, so there the event is rejected like any failed
// check and the key stays enabled.
func TestResponsesWebSocketModerationKeyFailures(t *testing.T) {
	require.NoError(t, i18n.Init())
	previousAutoDisable, previousErrorLog, previousRetries := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes
	t.Cleanup(func() {
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled, common.RetryTimes = previousAutoDisable, previousErrorLog, previousRetries
	})
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, true
	for _, tc := range []struct {
		name    string
		retries int
	}{{"retried on the next key", 1}, {"without a retry", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			common.RetryTimes = tc.retries
			var creates atomic.Int32
			fixture := newResponsesWSBillingTest(t, `tier("request", fixed(0.002))`, func(ws *websocket.Conn, _ *http.Request) {
				for index := 1; ; index++ {
					if _, _, err := ws.ReadMessage(); err != nil {
						return
					}
					creates.Add(1)
					terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_key_%d","status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":10,"output_tokens":1,"total_tokens":11}}}`, index)
					if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(terminal))) {
						return
					}
				}
			})
			var dead sync.Map
			dead.Store("upstream-first", true)
			var checkedMu sync.Mutex
			var checked []string
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/moderations" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				checkedMu.Lock()
				checked = append(checked, key)
				checkedMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if _, ok := dead.Load(key); ok {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+key+`","type":"invalid_request_error","code":"invalid_api_key"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"id":"modr-ws","model":"omni-moderation-2024-09-26","results":[{"flagged":false,"categories":{"sexual":false},"category_scores":{"sexual":0.0001},"category_applied_input_types":{"sexual":["text"]}}]}`)
			}
			fixture.channel.SetOtherSettings(dto.ChannelOtherSettings{AllowServiceTier: true, ModerationEnabled: true})
			require.NoError(t, model.DB.Model(fixture.channel).Updates(map[string]any{"settings": fixture.channel.OtherSettings, "auto_ban": 1}).Error)
			create := func(input string) map[string]any {
				require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"`+input+`"}`)))
				return readResponsesWSTestEvent(t, fixture.client)
			}
			assertUnavailable := func(t *testing.T, event map[string]any) {
				t.Helper()
				assert.Equal(t, "error", event["type"], event)
				assert.Equal(t, float64(http.StatusServiceUnavailable), event["status"], event)
				eventError, _ := event["error"].(map[string]any)
				assert.Equal(t, "content_moderation_unavailable", eventError["code"], event)
				assert.NotContains(t, fmt.Sprint(event), "upstream-first")
			}
			keyStatus := func(index int) int {
				stored, err := model.GetChannelById(fixture.channel.Id, true)
				require.NoError(t, err)
				return stored.ChannelInfo.MultiKeyStatusList[index]
			}

			if tc.retries > 0 {
				assert.Equal(t, "response.completed", create("a question for the first key")["type"])
			} else {
				assertUnavailable(t, create("a question for the first key"))
				assert.Zero(t, fixture.connections.Load(), "nothing is dialled")
				assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 && keyStatus(0) == common.ChannelStatusAutoDisabled },
					3*time.Second, 10*time.Millisecond, "the key is disabled")
				assert.Equal(t, "response.completed", create("a question for the next key")["type"], "the socket stays open")
			}
			assert.Equal(t, int32(1), creates.Load())
			checkedMu.Lock()
			assert.Equal(t, []string{"upstream-first", "upstream-second"}, checked)
			checkedMu.Unlock()

			// The connection is locked to the second key.
			dead.Store("upstream-second", true)
			assertUnavailable(t, create("a question while the locked key is dead"))
			dead.Delete("upstream-second")
			assert.Equal(t, "response.completed", create("a question once the key works again")["type"], "the socket stays open")
			assert.Equal(t, int32(2), creates.Load())
			fixture.closeAndWait(t)
			assert.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 3*time.Second, 10*time.Millisecond)
			assert.NotEqual(t, common.ChannelStatusAutoDisabled, keyStatus(1), "a locked connection never disables its key")

			var errorRows, rejected []model.Log
			require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeError).Order("id").Find(&errorRows).Error)
			require.Len(t, errorRows, 1, "the first event's attempt on the unusable key")
			assert.Equal(t, "status_code=503, Content moderation is unavailable; the request was not sent", errorRows[0].Content)
			assert.NotContains(t, errorRows[0].Other, "upstream-first")
			require.NoError(t, model.LOG_DB.Where("token_id = ? AND type = ?", fixture.token.Id, model.LogTypeModeration).Order("id").Find(&rejected).Error)
			keyFailures := func(row model.Log) []any {
				var other struct {
					AdminInfo struct {
						Moderation struct {
							KeyFailures []any `json:"key_failures"`
						} `json:"moderation"`
					} `json:"admin_info"`
				}
				require.NoError(t, common.UnmarshalJsonStr(row.Other, &other))
				return other.AdminInfo.Moderation.KeyFailures
			}
			failure := func(retryIndex, keyIndex int) map[string]any {
				return map[string]any{"channel_id": float64(fixture.channel.Id), "retry_index": float64(retryIndex), "attempt": float64(1), "multi_key_index": float64(keyIndex), "class": "http_401", "status": float64(http.StatusUnauthorized)}
			}
			if tc.retries > 0 {
				require.Len(t, rejected, 1, "the event another key served is not rejected")
			} else {
				require.Len(t, rejected, 2)
				assert.Equal(t, []any{failure(0, 0)}, keyFailures(rejected[0]))
			}
			assert.Equal(t, []any{failure(0, 1)}, keyFailures(rejected[len(rejected)-1]))
		})
	}
}
