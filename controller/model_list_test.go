package controller

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type listModelsResponse struct {
	Success bool               `json:"success"`
	Data    []dto.OpenAIModels `json:"data"`
	Object  string             `json:"object"`
}

type userModelsResponse struct {
	Success bool     `json:"success"`
	Data    []string `json:"data"`
}

func setupModelListControllerTestDB(t *testing.T) *gorm.DB {
	t.Helper()

	initModelListColumnNames(t)

	gin.SetMode(gin.TestMode)
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled = false

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	model.DB = db
	model.LOG_DB = db

	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Channel{}, &model.Ability{}, &model.Model{}, &model.Vendor{}, &model.SystemTask{}, &model.SystemTaskLock{}))

	t.Cleanup(func() {
		sqlDB, err := db.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	})

	return db
}

func initModelListColumnNames(t *testing.T) {
	t.Helper()

	originalIsMasterNode := common.IsMasterNode
	originalSQLitePath := common.SQLitePath
	originalMainDatabaseType := common.MainDatabaseType()
	originalLogDatabaseType := common.LogDatabaseType()
	originalSQLDSN, hadSQLDSN := os.LookupEnv("SQL_DSN")
	defer func() {
		common.IsMasterNode = originalIsMasterNode
		common.SQLitePath = originalSQLitePath
		common.SetDatabaseTypes(originalMainDatabaseType, originalLogDatabaseType)
		if hadSQLDSN {
			require.NoError(t, os.Setenv("SQL_DSN", originalSQLDSN))
		} else {
			require.NoError(t, os.Unsetenv("SQL_DSN"))
		}
	}()

	common.IsMasterNode = false
	common.SQLitePath = fmt.Sprintf("file:%s_init?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, os.Setenv("SQL_DSN", "local"))

	require.NoError(t, model.InitDB())
	if model.DB != nil {
		sqlDB, err := model.DB.DB()
		if err == nil {
			_ = sqlDB.Close()
		}
	}
}

func withTieredBillingConfig(t *testing.T, modes map[string]string, exprs map[string]string) {
	t.Helper()

	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(key, value string) error {
		if strings.HasPrefix(key, "billing_setting.") {
			saved[key] = value
		}
		return nil
	}))
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(saved))
		model.InvalidatePricingCache()
	})

	modeBytes, err := common.Marshal(modes)
	require.NoError(t, err)
	exprBytes, err := common.Marshal(exprs)
	require.NoError(t, err)

	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": string(modeBytes),
		"billing_setting.billing_expr": string(exprBytes),
	}))
	model.InvalidatePricingCache()
}

func withSelfUseModeDisabled(t *testing.T) {
	t.Helper()

	original := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = false
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = original
	})
}

func withSelfUseModeEnabled(t *testing.T) {
	t.Helper()

	original := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = true
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = original
	})
}

func decodeListModelsPayload(t *testing.T, recorder *httptest.ResponseRecorder) listModelsResponse {
	t.Helper()

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload listModelsResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	require.Equal(t, "list", payload.Object)
	return payload
}

func decodeListModelsResponse(t *testing.T, recorder *httptest.ResponseRecorder) map[string]struct{} {
	t.Helper()

	payload := decodeListModelsPayload(t, recorder)
	ids := make(map[string]struct{}, len(payload.Data))
	for _, item := range payload.Data {
		ids[item.Id] = struct{}{}
	}
	return ids
}

func pricingByModelName(pricings []model.Pricing) map[string]model.Pricing {
	byName := make(map[string]model.Pricing, len(pricings))
	for _, pricing := range pricings {
		byName[pricing.ModelName] = pricing
	}
	return byName
}

func modelSquareData[T any](t *testing.T, handler gin.HandlerFunc, path, userGroup string) T {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, path, nil)
	if userGroup != "" {
		common.SetContextKey(ctx, constant.ContextKeyUserGroup, userGroup)
	}
	handler(ctx)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool `json:"success"`
		Data    T    `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	return response.Data
}

func TestModelSquareGroupVisibility(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})

	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"internal":2}`))
			require.NoError(t, db.Create(&[]model.Ability{
				{Model: "shared", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "shared", Group: "internal", ChannelId: 1, Enabled: true},
				{Model: "private-only", Group: "internal", ChannelId: 1, Enabled: true},
				{Model: "wildcard", Group: "all", ChannelId: 1, Enabled: true},
				{Model: "wildcard", Group: "internal", ChannelId: 1, Enabled: true},
			}).Error)
			model.InvalidatePricingCache()
			t.Cleanup(model.InvalidatePricingCache)

			guest := pricingByModelName(modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", ""))
			assert.Equal(t, []string{"default"}, guest["shared"].EnableGroup)
			assert.Equal(t, []string{"all"}, guest["wildcard"].EnableGroup)
			assert.NotContains(t, guest, "private-only")
			member := pricingByModelName(modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", "internal"))
			assert.ElementsMatch(t, []string{"default", "internal"}, member["shared"].EnableGroup)
			assert.Equal(t, []string{"internal"}, member["private-only"].EnableGroup)

			require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
			ts := time.Now().Add(-time.Hour).Unix()
			require.NoError(t, db.Create(&[]model.PerfMetric{
				{ModelName: "shared", Group: "default", BucketTs: ts, RequestCount: 1, SuccessCount: 1},
				{ModelName: "shared", Group: "internal", BucketTs: ts, RequestCount: 1},
				{ModelName: "private-only", Group: "internal", BucketTs: ts, RequestCount: 1},
			}).Error)
			const detailPath = "/api/perf-metrics?model=shared"
			const summaryPath = "/api/perf-metrics/summary?recent_model=private-only"
			detail := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath, "")
			require.Len(t, detail.Groups, 1)
			assert.Equal(t, "default", detail.Groups[0].Group)
			denied := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath+"&group=internal", "")
			assert.Empty(t, denied.Groups)
			summary := modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "")
			require.Len(t, summary.Models, 1)
			assert.Equal(t, "shared", summary.Models[0].ModelName)
			assert.Equal(t, 100.0, summary.Models[0].SuccessRate)
			assert.NotContains(t, summary.RecentSuccessSeries, "private-only")
			allowed := modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath+"&group=internal", "internal")
			require.Len(t, allowed.Groups, 1)
			assert.Equal(t, "internal", allowed.Groups[0].Group)

			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{}`))
			assert.Empty(t, modelSquareData[[]model.Pricing](t, GetPricing, "/api/pricing", ""))
			assert.Empty(t, modelSquareData[perfmetrics.QueryResult](t, GetPerfMetrics, detailPath, "").Groups)
			assert.Empty(t, modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "").Models)
			dashboard := modelSquareData[perfmetrics.SummaryAllResult](t, GetDashboardPerfMetricsSummary, "/api/data/perf-metrics/summary", "")
			assert.Len(t, dashboard.Models, 2)
			require.NotNil(t, dashboard.Summary)
			assert.Equal(t, 33.33, dashboard.Summary.SuccessRate)
		})
	}
}

// countingLogger counts the statements gorm runs.
type countingLogger struct {
	logger.Interface
	statements atomic.Int64
}

func (l *countingLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *countingLogger) Trace(context.Context, time.Time, func() (string, int64), error) {
	l.statements.Add(1)
}

// TestPerfMetricsSummaryServesRepeatsFromMemory checks that the pricing
// page's summary answers a request it answered a moment ago for the same
// groups without reading the database again, that visitors with other groups
// get their own summary, and that the dashboard's own summary is kept as well.
// The page asks without model names: one statement, every model's series in
// models[]; an older page that names its models, with other hours, is answered
// from the same summary.
func TestPerfMetricsSummaryServesRepeatsFromMemory(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})
	db := modelManagementDB(t, "sqlite", "")
	// Every visitor may use default; a member of internal may also use internal.
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"internal":2}`))
	require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
	ts := time.Now().Add(-time.Hour).Unix()
	require.NoError(t, db.Create(&[]model.PerfMetric{
		{ModelName: "shared", Group: "default", BucketTs: ts, RequestCount: 2, SuccessCount: 2},
		{ModelName: "shared", Group: "internal", BucketTs: ts, RequestCount: 2},
		{ModelName: "private-only", Group: "internal", BucketTs: ts, RequestCount: 1},
	}).Error)

	counter := &countingLogger{Interface: logger.Discard}
	model.DB = db.Session(&gorm.Session{Logger: counter})
	statementsOf := func(fn func()) int64 {
		before := counter.statements.Load()
		fn()
		return counter.statements.Load() - before
	}
	const pagePath = "/api/perf-metrics/summary?hours=6"
	var page, pageAgain perfmetrics.SummaryAllResult
	assert.Equal(t, int64(1), statementsOf(func() {
		page = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, pagePath, "default")
	}))
	require.Len(t, page.Models, 1)
	assert.Equal(t, "shared", page.Models[0].ModelName)
	assert.Equal(t, 100.0, page.Models[0].SuccessRate)
	require.Len(t, page.Models[0].RecentSuccessSeries, 1)
	assert.Empty(t, page.RecentSuccessSeries)
	assert.Equal(t, int64(300), page.StatusPointSeconds)
	assert.Equal(t, 72, page.StatusPointCount)
	assert.Equal(t, int64(0), statementsOf(func() {
		pageAgain = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, pagePath, "default")
	}))
	assert.Equal(t, page, pageAgain)

	const summaryPath = "/api/perf-metrics/summary?hours=24&recent_model=shared&recent_model=private-only"

	var named perfmetrics.SummaryAllResult
	assert.Equal(t, int64(0), statementsOf(func() {
		named = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "default")
	}))
	assert.Equal(t, page.Models, named.Models)
	assert.Equal(t, page.Models[0].RecentSuccessSeries, named.RecentSuccessSeries["shared"])
	assert.NotContains(t, named.RecentSuccessSeries, "private-only")

	// A visitor who may use the internal group too sees its traffic.
	var internal perfmetrics.SummaryAllResult
	assert.Equal(t, int64(1), statementsOf(func() {
		internal = modelSquareData[perfmetrics.SummaryAllResult](t, GetPerfMetricsSummary, summaryPath, "internal")
	}))
	require.Len(t, internal.Models, 2)
	assert.Contains(t, internal.RecentSuccessSeries, "private-only")

	for _, statements := range []int64{1, 0} {
		assert.Equal(t, statements, statementsOf(func() {
			dashboard := modelSquareData[perfmetrics.SummaryAllResult](t, GetDashboardPerfMetricsSummary, "/api/data/perf-metrics/summary", "")
			assert.Len(t, dashboard.Models, 2)
		}))
	}
}

func TestModelSquareOrderFollowsSavedSetting(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	originalOrder := *operation_setting.GetModelSquareSetting()
	originalDataExport := common.DataExportEnabled
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		*operation_setting.GetModelSquareSetting() = originalOrder
		common.DataExportEnabled = originalDataExport
	})

	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			// The service caches usage across databases, so usage ordering is
			// covered in the service tests and the query is checked directly below.
			common.DataExportEnabled = false
			*operation_setting.GetModelSquareSetting() = operation_setting.ModelSquareSetting{SortMode: "manual", SortMetric: "tokens", SortDays: 7, SortModels: []string{}}
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
			vendor := model.Vendor{Name: "Acme", Icon: "Acme.Color"}
			require.NoError(t, db.Create(&vendor).Error)
			require.NoError(t, db.Create(&model.Model{ModelName: "vip-only", Icon: "Vip.Color", VendorID: vendor.Id, Status: 1}).Error)
			require.NoError(t, db.Create(&[]model.Ability{
				{Model: "alpha", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "gamma", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "vip-only", Group: "vip", ChannelId: 1, Enabled: true},
			}).Error)
			model.InvalidatePricingCache()
			t.Cleanup(model.InvalidatePricingCache)

			manual := []string{"gamma", "alpha"}
			for _, step := range []struct {
				key, value string
				rejected   bool
				want       []string
			}{
				{want: []string{}},
				{key: "model_square_setting.sort_models", value: `["gamma","vip-only","alpha","gamma"]`, want: manual},
				{key: "model_square_setting.sort_mode", value: "random", rejected: true, want: manual},
				{key: "model_square_setting.sort_metric", value: "cost", rejected: true, want: manual},
				{key: "model_square_setting.sort_days", value: "3", rejected: true, want: manual},
				{key: "model_square_setting.sort_models", value: `"gamma"`, rejected: true, want: manual},
			} {
				if step.key != "" {
					err := model.UpdateOption(step.key, step.value)
					if step.rejected {
						require.Error(t, err, step.key)
					} else {
						require.NoError(t, err, step.key)
					}
				}
				recorder := httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(recorder)
				ctx.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)
				GetPricing(ctx)
				require.Equal(t, http.StatusOK, recorder.Code)
				var response struct {
					ModelOrder map[string][]string `json:"model_order"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				assert.Equal(t, map[string][]string{"recommended": step.want, "requests": {}, "tokens": {}}, response.ModelOrder, step.key)
			}

			// The admin preview offers the models of every group.
			assert.ElementsMatch(t, []modelSquareUsage{
				{ModelName: "alpha"},
				{ModelName: "gamma"},
				{ModelName: "vip-only", Icon: "Vip.Color", VendorName: "Acme", VendorIcon: "Acme.Color"},
			}, modelSquareData[[]modelSquareUsage](t, GetModelSquareUsage, "/api/models/square_usage?days=7", ""))

			require.NoError(t, db.AutoMigrate(&model.QuotaData{}))
			now := time.Now().Unix()
			require.NoError(t, db.Create(&[]model.QuotaData{
				{UserID: 1, Username: "a", ModelName: "alpha", CreatedAt: now - 3600, Count: 3, TokenUsed: 100},
				{UserID: 2, Username: "b", ModelName: "alpha", CreatedAt: now - 7200, Count: 2},
				{UserID: 1, Username: "a", ModelName: "vip-only", CreatedAt: now - 3600, Count: 1},
				{UserID: 1, Username: "a", ModelName: "gamma", CreatedAt: now - 8*24*3600, Count: 9, TokenUsed: 900},
				{UserID: 1, Username: "a", ModelName: "", CreatedAt: now - 3600, Count: 4, TokenUsed: 40},
			}).Error)
			totals, err := model.GetModelUsageTotals(now-7*24*3600, now)
			require.NoError(t, err)
			assert.ElementsMatch(t, []model.ModelUsageTotal{
				{ModelName: "alpha", Requests: 5, Tokens: 100},
				{ModelName: "vip-only", Requests: 1},
			}, totals)
		})
	}
}

func decodeUserModelsResponse(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload userModelsResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	return payload.Data
}

func TestGetUserModelsFiltersByRequestedGroup(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1002,
		Username: "playground-model-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-default-only-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-disabled-model", ChannelId: 1, Enabled: false},
	}).Error)

	defaultRecorder := httptest.NewRecorder()
	defaultContext, _ := gin.CreateTestContext(defaultRecorder)
	defaultContext.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=default", nil)
	defaultContext.Set("id", 1002)

	GetUserModels(defaultContext)

	defaultModels := decodeUserModelsResponse(t, defaultRecorder)
	require.ElementsMatch(t, []string{"zz-default-only-model"}, defaultModels)

	vipRecorder := httptest.NewRecorder()
	vipContext, _ := gin.CreateTestContext(vipRecorder)
	vipContext.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=vip", nil)
	vipContext.Set("id", 1002)

	GetUserModels(vipContext)

	require.Empty(t, decodeUserModelsResponse(t, vipRecorder))
}

func TestGetUserModelsExpandsAutoGroupsInConfiguredOrder(t *testing.T) {
	originalAutoGroups := setting.AutoGroups2JsonString()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalSpecialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup.ReadAll()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(originalAutoGroups))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		specialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
		specialGroups.Clear()
		specialGroups.AddAll(originalSpecialGroups)
	})

	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default","unavailable"]`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"auto":"自动分组","default":"默认分组","unavailable":"不可用分组"}`))
	specialGroups := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
	specialGroups.Clear()
	specialGroups.Set("default", map[string]string{
		"+:vip":         "VIP 分组",
		"-:unavailable": "",
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1003,
		Username: "playground-auto-model-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "vip", Model: "zz-vip-model", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "zz-shared-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-default-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-shared-model", ChannelId: 2, Enabled: true},
		{Group: "unavailable", Model: "zz-unavailable-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=auto", nil)
	context.Set("id", 1003)

	GetUserModels(context)

	models := decodeUserModelsResponse(t, recorder)
	require.Len(t, models, 3)
	assert.ElementsMatch(t, []string{"zz-vip-model", "zz-shared-model"}, models[:2])
	assert.Equal(t, "zz-default-model", models[2])
}

// /api/user/models lists the same models in the same order on both paths
// (the dashboard picks the first one): from the memory channel cache without
// any abilities query while it is on, and with one query per group from the
// database while it is off.
func TestGetUserModelsReadsTheMemoryCacheWhenOn(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	originalMemoryCacheEnabled := common.MemoryCacheEnabled
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		// Leave an empty channel cache behind for the next tests.
		common.MemoryCacheEnabled = true
		db.Exec("DELETE FROM abilities")
		db.Exec("DELETE FROM channels")
		model.InitChannelCache()
		common.MemoryCacheEnabled = originalMemoryCacheEnabled
	})
	require.NoError(t, db.Create(&model.User{
		Id:       1004,
		Username: "cached-model-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, model.BatchInsertChannels([]model.Channel{
		{Name: "one", Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled},
		{Name: "two", Models: "claude-sonnet-4,gpt-4o", Group: "default", Status: common.ChannelStatusEnabled},
		{Name: "off", Models: "disabled-model", Group: "default", Status: common.ChannelStatusManuallyDisabled},
		{Name: "vip", Models: "vip-model", Group: "vip", Status: common.ChannelStatusEnabled},
	}))
	var abilityQueries atomic.Int32
	model.WaitForChannelReloads()
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:count_ability_queries", func(tx *gorm.DB) {
		if tx.Statement.Table == "abilities" {
			abilityQueries.Add(1)
		}
	}))
	userModels := func() []string {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodGet, "/api/user/models?group=default", nil)
		context.Set("id", 1004)
		GetUserModels(context)
		return decodeUserModelsResponse(t, recorder)
	}

	common.MemoryCacheEnabled = false
	fromDatabase := userModels()
	assert.Equal(t, []string{"claude-sonnet-4", "gpt-4o"}, fromDatabase)
	assert.EqualValues(t, 1, abilityQueries.Load(), "one query for the group")

	common.MemoryCacheEnabled = true
	model.InitChannelCache()
	abilityQueries.Store(0)
	fromCache := userModels()
	assert.Equal(t, fromDatabase, fromCache)
	assert.Zero(t, abilityQueries.Load(), "no abilities query while the memory cache is on")
}

func TestListModelsIncludesTieredBillingModel(t *testing.T) {
	withSelfUseModeDisabled(t)
	withTieredBillingConfig(t, map[string]string{
		"zz-tiered-visible-model":      "tiered_expr",
		"zz-tiered-empty-expr-model":   "tiered_expr",
		"zz-tiered-missing-expr-model": "tiered_expr",
	}, map[string]string{
		"zz-tiered-visible-model":    `tier("base", p * 1 + c * 2)`,
		"zz-tiered-empty-expr-model": "   ",
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&model.User{
		Id:       1001,
		Username: "model-list-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-tiered-visible-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-tiered-empty-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-tiered-missing-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-unpriced-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	ctx.Set("id", 1001)

	ListModels(ctx, constant.ChannelTypeOpenAI)

	ids := decodeListModelsResponse(t, recorder)
	require.Contains(t, ids, "zz-tiered-visible-model")
	require.NotContains(t, ids, "zz-tiered-empty-expr-model")
	require.NotContains(t, ids, "zz-tiered-missing-expr-model")
	require.NotContains(t, ids, "zz-unpriced-model")

	pricingByName := pricingByModelName(model.GetPricing())
	visiblePricing, ok := pricingByName["zz-tiered-visible-model"]
	require.True(t, ok)
	require.Equal(t, "tiered_expr", visiblePricing.BillingMode)
	require.NotEmpty(t, visiblePricing.BillingExpr)

	emptyExprPricing, ok := pricingByName["zz-tiered-empty-expr-model"]
	require.True(t, ok)
	require.Empty(t, emptyExprPricing.BillingMode)
	require.Empty(t, emptyExprPricing.BillingExpr)

	missingExprPricing, ok := pricingByName["zz-tiered-missing-expr-model"]
	require.True(t, ok)
	require.Empty(t, missingExprPricing.BillingMode)
	require.Empty(t, missingExprPricing.BillingExpr)
}

func TestListModelsUsesAdvancedCustomEndpointTypesFromPricingCache(t *testing.T) {
	withSelfUseModeEnabled(t)
	db := setupModelListControllerTestDB(t)

	originalMemoryCacheEnabled := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		common.MemoryCacheEnabled = originalMemoryCacheEnabled
		model.InvalidatePricingCache()
	})

	require.NoError(t, db.Create(&model.User{
		Id:       1003,
		Username: "advanced-custom-model-list-user",
		Password: "password",
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)

	channel := &model.Channel{
		Id:     701,
		Type:   constant.ChannelTypeAdvancedCustom,
		Key:    "advanced-custom-key",
		Status: common.ChannelStatusEnabled,
		Name:   "advanced-custom-channel",
		Group:  "default",
		Models: "gemini-3.5-flash",
	}
	channel.SetOtherSettings(dto.ChannelOtherSettings{
		AdvancedCustom: &dto.AdvancedCustomConfig{
			Routes: []dto.AdvancedCustomRoute{
				{
					IncomingPath: "/v1/chat/completions",
					UpstreamPath: "/v1/chat/completions",
				},
				{
					IncomingPath: "/v1/responses",
					UpstreamPath: "/v1beta/models/{model}:generateContent",
					Converter:    "openai_responses_to_gemini_generate_content",
					Models:       []string{"re:^gemini-"},
				},
			},
		},
	})
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(&model.Ability{
		Group:     "default",
		Model:     "gemini-3.5-flash",
		ChannelId: 701,
		Enabled:   true,
	}).Error)

	model.InitChannelCache()
	model.GetPricing()

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	ctx.Set("id", 1003)

	ListModels(ctx, constant.ChannelTypeOpenAI)

	payload := decodeListModelsPayload(t, recorder)
	require.Len(t, payload.Data, 1)
	require.Equal(t, "gemini-3.5-flash", payload.Data[0].Id)
	require.Equal(t, []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
	}, payload.Data[0].SupportedEndpointTypes)
}

func TestListModelsTokenLimitIncludesTieredBillingModel(t *testing.T) {
	withSelfUseModeDisabled(t)
	withTieredBillingConfig(t, map[string]string{
		"zz-token-tiered-visible-model":      "tiered_expr",
		"zz-token-tiered-empty-expr-model":   "tiered_expr",
		"zz-token-tiered-missing-expr-model": "tiered_expr",
	}, map[string]string{
		"zz-token-tiered-visible-model":    `tier("base", p * 1 + c * 2)`,
		"zz-token-tiered-empty-expr-model": "",
	})
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "zz-token-tiered-visible-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-tiered-empty-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-tiered-missing-expr-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-token-unpriced-model", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimit, map[string]bool{
		"zz-token-tiered-visible-model":      true,
		"zz-token-tiered-empty-expr-model":   true,
		"zz-token-tiered-missing-expr-model": true,
		"zz-token-unpriced-model":            true,
	})

	ListModels(ctx, constant.ChannelTypeOpenAI)

	ids := decodeListModelsResponse(t, recorder)
	require.Contains(t, ids, "zz-token-tiered-visible-model")
	require.NotContains(t, ids, "zz-token-tiered-empty-expr-model")
	require.NotContains(t, ids, "zz-token-tiered-missing-expr-model")
	require.NotContains(t, ids, "zz-token-unpriced-model")
}

func TestListModelsTokenLimitUsesResolvedCustomAutoGroups(t *testing.T) {
	withSelfUseModeEnabled(t)
	originalMax := setting.GetMaxTokenAutoGroups()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	require.NoError(t, setting.UpdateMaxTokenAutoGroups("5"))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1}`))
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateMaxTokenAutoGroups(fmt.Sprintf("%d", originalMax)))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})

	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "vip", Model: "zz-vip-allowed", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "zz-vip-denied", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "zz-default-outside-snapshot", ChannelId: 1, Enabled: true},
	}).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(ctx, constant.ContextKeyTokenGroup, "auto")
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(ctx, constant.ContextKeyTokenModelLimit, map[string]bool{
		"zz-vip-allowed":              true,
		"zz-default-outside-snapshot": true,
		"zz-not-enabled":              true,
	})

	ListModels(ctx, constant.ChannelTypeOpenAI)
	ids := decodeListModelsResponse(t, recorder)
	require.Equal(t, map[string]struct{}{"zz-vip-allowed": {}}, ids)

	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default"}`))
	emptyRecorder := httptest.NewRecorder()
	emptyCtx, _ := gin.CreateTestContext(emptyRecorder)
	emptyCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	common.SetContextKey(emptyCtx, constant.ContextKeyUserGroup, "default")
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenGroup, "auto")
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenModelLimitEnabled, true)
	common.SetContextKey(emptyCtx, constant.ContextKeyTokenModelLimit, map[string]bool{"zz-vip-allowed": true})

	require.NotPanics(t, func() {
		ListModels(emptyCtx, constant.ChannelTypeAnthropic)
	})
	var anthropicResponse struct {
		Data    []dto.AnthropicModel `json:"data"`
		FirstID string               `json:"first_id"`
		LastID  string               `json:"last_id"`
	}
	require.NoError(t, common.Unmarshal(emptyRecorder.Body.Bytes(), &anthropicResponse))
	require.Empty(t, anthropicResponse.Data)
	require.Empty(t, anthropicResponse.FirstID)
	require.Empty(t, anthropicResponse.LastID)
}

func TestGetPricingReturnsModelSquareSetting(t *testing.T) {
	setupModelListControllerTestDB(t)
	const (
		groupingKey       = operation_setting.ModelSquareVariantGroupingEnabledOptionKey
		versionFoldKey    = operation_setting.ModelSquareVersionSpellingFoldOptionKey
		snapshotFoldKey   = operation_setting.ModelSquareSnapshotFoldOptionKey
		rulesKey          = operation_setting.ModelSquareVariantRulesOptionKey
		basesKey          = operation_setting.ModelSquareFamilyBasesOptionKey
		groupFilterKey    = operation_setting.ModelSquareShowGroupFilterOptionKey
		vendorFilterKey   = operation_setting.ModelSquareShowVendorFilterOptionKey
		tagFilterKey      = operation_setting.ModelSquareShowTagFilterOptionKey
		quotaFilterKey    = operation_setting.ModelSquareShowQuotaTypeFilterOptionKey
		endpointFilterKey = operation_setting.ModelSquareShowEndpointTypeFilterOptionKey
	)
	optionKeys := []string{groupingKey, versionFoldKey, snapshotFoldKey, rulesKey, basesKey, groupFilterKey, vendorFilterKey, tagFilterKey, quotaFilterKey, endpointFilterKey}
	previousConfig := config.GlobalConfig.ExportAllConfigs()
	resetOptions := func() {
		for _, key := range optionKeys {
			operation_setting.LoadModelSquareOption(key, previousConfig[key])
		}
	}
	t.Cleanup(resetOptions)

	var defaultRules []operation_setting.ModelVariantRule
	require.NoError(t, common.UnmarshalJsonStr(previousConfig[rulesKey], &defaultRules))
	assert.Contains(t, defaultRules, operation_setting.ModelVariantRule{Suffix: "-thinking-high", Label: "thinking-high"})
	assert.Contains(t, defaultRules, operation_setting.ModelVariantRule{Suffix: "-nothinking", Label: "nothinking", Description: "会思考，但不返回思考内容"})
	assert.Contains(t, defaultRules, operation_setting.ModelVariantRule{Suffix: "-128", Label: "128", Description: "思考预算 128（最低思考强度）"})
	// Generic effort suffixes would fold distinct models such as gpt-5.1-codex-max.
	for _, rule := range defaultRules {
		assert.NotContains(t, []string{"-minimal", "-low", "-medium", "-high", "-xhigh", "-max"}, rule.Suffix)
	}

	// No base model is merged unless the admin names one.
	assert.Equal(t, "[]", previousConfig[basesKey])
	// The option map carries every switch with its default, so the settings
	// page shows them before any is saved. Tags and endpoint types are hidden.
	for key, want := range map[string]string{
		versionFoldKey: "true", snapshotFoldKey: "true", groupFilterKey: "true", vendorFilterKey: "true",
		tagFilterKey: "false", quotaFilterKey: "true", endpointFilterKey: "false",
	} {
		assert.Equal(t, want, previousConfig[key], key)
	}

	type filterSections struct {
		Groups        bool `json:"groups"`
		Vendors       bool `json:"vendors"`
		Tags          bool `json:"tags"`
		QuotaTypes    bool `json:"quota_types"`
		EndpointTypes bool `json:"endpoint_types"`
	}
	type modelSquare struct {
		VariantGroupingEnabled     bool                                 `json:"variant_grouping_enabled"`
		VersionSpellingFoldEnabled bool                                 `json:"version_spelling_fold_enabled"`
		SnapshotFoldEnabled        bool                                 `json:"snapshot_fold_enabled"`
		VariantRules               []operation_setting.ModelVariantRule `json:"variant_rules"`
		FamilyBases                []string                             `json:"family_bases"`
		FilterSections             filterSections                       `json:"filter_sections"`
	}
	defaults := modelSquare{
		VariantGroupingEnabled:     true,
		VersionSpellingFoldEnabled: true,
		SnapshotFoldEnabled:        true,
		VariantRules:               defaultRules,
		FamilyBases:                []string{},
		FilterSections:             filterSections{Groups: true, Vendors: true, QuotaTypes: true},
	}

	tests := []struct {
		name   string
		stored map[string]string
		want   modelSquare
	}{
		{
			name: "fresh config",
			want: defaults,
		},
		{
			name: "stored values",
			stored: map[string]string{
				groupingKey: "false", versionFoldKey: "false", snapshotFoldKey: "false",
				rulesKey:       `[{"suffix":"-fast","label":"fast"},{"suffix":"-128","label":"128","description":"思考预算 128"}]`,
				basesKey:       `["gemini-4-argon","gemini-4"]`,
				groupFilterKey: "false", vendorFilterKey: "false", tagFilterKey: "true", quotaFilterKey: "false", endpointFilterKey: "true",
			},
			want: modelSquare{
				VariantRules: []operation_setting.ModelVariantRule{
					{Suffix: "-fast", Label: "fast"},
					{Suffix: "-128", Label: "128", Description: "思考预算 128"},
				},
				FamilyBases:    []string{"gemini-4-argon", "gemini-4"},
				FilterSections: filterSections{Tags: true, EndpointTypes: true},
			},
		},
		{
			name: "invalid stored values fall back to defaults",
			stored: map[string]string{
				groupingKey: "yes", versionFoldKey: "no", snapshotFoldKey: "",
				rulesKey: `[{"suffix":"-fast"}]`, basesKey: `["gemini 4"]`,
				groupFilterKey: "off", vendorFilterKey: "off", tagFilterKey: "on", quotaFilterKey: "off", endpointFilterKey: "on",
			},
			want: defaults,
		},
		{
			name:   "empty rules fold no suffix",
			stored: map[string]string{groupingKey: "true", rulesKey: `[]`, basesKey: `[]`},
			want: modelSquare{
				VariantGroupingEnabled: true, VersionSpellingFoldEnabled: true, SnapshotFoldEnabled: true,
				VariantRules: []operation_setting.ModelVariantRule{}, FamilyBases: []string{},
				FilterSections: defaults.FilterSections,
			},
		},
		{
			// A site saved by an earlier release has rows for the first three
			// keys only: the new switches keep their defaults.
			name:   "upgrade",
			stored: map[string]string{groupingKey: "true", rulesKey: previousConfig[rulesKey], basesKey: `["gemini-4-argon"]`},
			want: modelSquare{
				VariantGroupingEnabled: true, VersionSpellingFoldEnabled: true, SnapshotFoldEnabled: true,
				VariantRules: defaultRules, FamilyBases: []string{"gemini-4-argon"},
				FilterSections: filterSections{Groups: true, Vendors: true, Tags: false, QuotaTypes: true, EndpointTypes: false},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resetOptions()
			for key, value := range tc.stored {
				operation_setting.LoadModelSquareOption(key, value)
			}
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)

			GetPricing(ctx)

			var response struct {
				Success     bool        `json:"success"`
				ModelSquare modelSquare `json:"model_square"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
			require.True(t, response.Success)
			assert.Equal(t, tc.want, response.ModelSquare)

			var raw struct {
				ModelSquare map[string]any `json:"model_square"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &raw))
			assert.ElementsMatch(t, []string{"variant_grouping_enabled", "version_spelling_fold_enabled", "snapshot_fold_enabled", "variant_rules", "family_bases", "filter_sections"}, slices.Collect(maps.Keys(raw.ModelSquare)))
		})
	}
}

func TestSetupLoginDoesNotTouchPasswordWhenPasswordFieldOmitted(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}, &model.UserSession{}, &model.TwoFA{}, &model.PasskeyCredential{}))

	hashedPassword, err := common.Password2Hash("CurrentPassword123")
	require.NoError(t, err)
	user := &model.User{
		Username: "twofa-user",
		Password: hashedPassword,
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
		Group:    "default",
	}
	require.NoError(t, db.Create(user).Error)

	router := gin.New()
	router.GET("/", func(c *gin.Context) {
		setupLogin(&model.User{
			Id:          user.Id,
			AuthVersion: user.AuthVersion,
			Username:    user.Username,
			Role:        user.Role,
			Status:      user.Status,
			Group:       user.Group,
		}, nil, c)
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var stored model.User
	require.NoError(t, db.First(&stored, user.Id).Error)
	assert.Equal(t, hashedPassword, stored.Password)
}

// The NovelAI price table is saved through PUT /api/option/, listed by GET
// /api/option/ (its defaults before the first save), and while enabled it
// prices every nai-diffusion-* model on the pricing page.
func TestNovelAIPricingOptionAndPricingPage(t *testing.T) {
	originalGroups := setting.UserUsableGroups2JSONString()
	previousRate := operation_setting.USDExchangeRate
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalGroups))
		operation_setting.USDExchangeRate = previousRate
		billing_setting.ResetNovelAIPricingForTest()
	})
	key := billing_setting.NovelAIPricingOptionKey
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			billing_setting.ResetNovelAIPricingForTest()
			operation_setting.USDExchangeRate = 7.3
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Public"}`))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"nai-diffusion-4-5-full":0.5,"gpt-image-1":0.03}`))
			require.NoError(t, db.Create(&[]model.Ability{
				{Model: "nai-diffusion-4-5-full", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "nai-diffusion-5-full-medium", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "nai-diffusion-5-full", Group: "default", ChannelId: 1, Enabled: true},
				{Model: "gpt-image-1", Group: "default", ChannelId: 2, Enabled: true},
			}).Error)
			model.InvalidatePricingCache()
			t.Cleanup(model.InvalidatePricingCache)

			put := func(value string) map[string]any {
				t.Helper()
				body, err := common.Marshal(OptionUpdateRequest{Key: key, Value: value})
				require.NoError(t, err)
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPut, "/api/option/", strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set("id", 9999)
				c.Set("role", common.RoleRootUser)
				c.Set("username", "root-operator")
				UpdateOption(c)
				var response map[string]any
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				return response
			}
			listed := func() billing_setting.NovelAIPricing {
				t.Helper()
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodGet, "/api/option/", nil)
				c.Set("role", common.RoleRootUser)
				GetOptions(c)
				var response struct {
					Data []model.Option `json:"data"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				var found []billing_setting.NovelAIPricing
				for _, option := range response.Data {
					if option.Key == key {
						var pricing billing_setting.NovelAIPricing
						require.NoError(t, common.UnmarshalJsonStr(option.Value, &pricing))
						found = append(found, pricing)
					}
				}
				require.Len(t, found, 1, "GET /api/option/ lists the table once")
				return found[0]
			}
			pricingPage := func() (map[string]model.Pricing, map[string]any) {
				t.Helper()
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodGet, "/api/pricing", nil)
				GetPricing(c)
				require.Equal(t, http.StatusOK, recorder.Code)
				var response struct {
					Data           []model.Pricing `json:"data"`
					NovelAIPricing map[string]any  `json:"novelai_pricing"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
				return pricingByModelName(response.Data), response.NovelAIPricing
			}

			// Never saved: the operator's yuan defaults at the site's rate.
			defaults := listed()
			assert.Equal(t, billing_setting.DefaultNovelAIPricing(), defaults)
			assert.InDelta(t, 0.12, defaults.V5LongImage*7.3, 1e-12)
			items, table := pricingPage()
			assert.Equal(t, map[string]any{
				"enabled": true, "unlimited_image": defaults.UnlimitedImage, "v5_medium_image": defaults.V5MediumImage,
				"v5_image": defaults.V5Image, "v5_long_image": defaults.V5LongImage, "precise_reference": defaults.PreciseReference,
				"upscale": defaults.Upscale, "anlas": defaults.Anlas, "min_group_ratio": defaults.MinGroupRatio,
			}, table)
			for name, price := range map[string]float64{
				"nai-diffusion-4-5-full":      defaults.UnlimitedImage,
				"nai-diffusion-5-full-medium": defaults.V5MediumImage,
				"nai-diffusion-5-full":        defaults.V5LongImage,
			} {
				assert.Equal(t, 1, items[name].QuotaType, name)
				assert.Equal(t, price, items[name].ModelPrice, name)
				assert.Zero(t, items[name].ModelRatio, name)
				assert.Empty(t, items[name].BillingMode, name)
			}
			assert.Equal(t, 0.03, items["gpt-image-1"].ModelPrice, "other models keep their price")
			// The shared pricing cache keeps the model's own price.
			assert.Equal(t, 0.5, pricingByModelName(model.GetPricing())["nai-diffusion-4-5-full"].ModelPrice)

			// A save stores every member: the submitted ones over the table in effect.
			response := put(`{"v5_long_image":0.02,"min_group_ratio":0.9}`)
			require.Equal(t, true, response["success"], response)
			var row model.Option
			require.NoError(t, db.Where(&model.Option{Key: key}).Take(&row).Error)
			var saved map[string]any
			require.NoError(t, common.UnmarshalJsonStr(row.Value, &saved))
			assert.Len(t, saved, 11)
			assert.Equal(t, false, saved["free_only"])
			want := defaults
			want.V5LongImage, want.MinGroupRatio = 0.02, 0.9
			assert.Equal(t, want, listed())
			items, table = pricingPage()
			assert.Equal(t, 0.02, items["nai-diffusion-5-full"].ModelPrice)
			assert.Equal(t, 0.9, table["min_group_ratio"], "the page floors the group prices")

			// An invalid table is refused with a console message key.
			response = put(`{"anlas":1}`)
			assert.Equal(t, false, response["success"])
			assert.Equal(t, "The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", response["message_key"])
			assert.Equal(t, map[string]any{"field": "anlas", "max": 0.5}, response["message_params"])
			response = put(`[1]`)
			assert.Equal(t, "The NovelAI price table must be a JSON object", response["message_key"])
			assert.Equal(t, want, listed())

			// Disabled: the models show their own prices and the table is gone.
			response = put(`{"enabled":false}`)
			require.Equal(t, true, response["success"], response)
			items, table = pricingPage()
			assert.Nil(t, table)
			assert.Equal(t, 0.5, items["nai-diffusion-4-5-full"].ModelPrice)
			assert.NotEqual(t, defaults.V5MediumImage, items["nai-diffusion-5-full-medium"].ModelPrice)
			want.Enabled = false
			assert.Equal(t, want, listed())
		})
	}
}

// A single model is answered under the same rules as the model list: a
// custom name a channel of the group serves exists, and a known name without
// a channel, or one outside the token's model limit, does not.
func TestRetrieveModelFollowsTheModelList(t *testing.T) {
	withSelfUseModeEnabled(t)
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.Create(&[]model.Channel{
		{Id: 1, Type: constant.ChannelTypeAnthropic, Name: "a", Key: "sk-a", Status: common.ChannelStatusEnabled, Group: "default", Models: "my-model,gpt-4o"},
		{Id: 2, Type: constant.ChannelTypeOpenAI, Name: "b", Key: "sk-b", Status: common.ChannelStatusEnabled, Group: "vip", Models: "vip-model"},
	}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "my-model", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "gpt-4o", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "vip-model", ChannelId: 2, Enabled: true},
	}).Error)
	for _, tc := range []struct {
		name, model string
		modelType   int
		limits      map[string]bool
		wantStatus  int
		want        string
	}{
		{name: "custom name", model: "my-model", wantStatus: http.StatusOK, want: `"owned_by":"claude"`},
		{name: "custom name, Anthropic client", model: "my-model", modelType: constant.ChannelTypeAnthropic, wantStatus: http.StatusOK, want: `"display_name":"my-model"`},
		{name: "known name", model: "gpt-4o", wantStatus: http.StatusOK, want: `"id":"gpt-4o"`},
		{name: "name with a modifier", model: "my-model@effort:max", wantStatus: http.StatusOK, want: `"id":"my-model@effort:max"`},
		{name: "known name without a channel", model: "gpt-4", wantStatus: http.StatusNotFound, want: `"code":"model_not_found"`},
		{name: "another group's model", model: "vip-model", wantStatus: http.StatusNotFound, want: `"code":"model_not_found"`},
		{name: "outside the token's limit", model: "my-model", limits: map[string]bool{"gpt-4o": true}, wantStatus: http.StatusNotFound, want: `"code":"model_not_found"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/models/"+tc.model, nil)
			ctx.Params = gin.Params{{Key: "model", Value: tc.model}}
			common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
			common.SetContextKey(ctx, constant.ContextKeyTokenModelLimitEnabled, tc.limits != nil)
			common.SetContextKey(ctx, constant.ContextKeyTokenModelLimit, tc.limits)

			RetrieveModel(ctx, tc.modelType)

			assert.Equal(t, tc.wantStatus, recorder.Code)
			assert.Contains(t, recorder.Body.String(), tc.want)
		})
	}
}

// Groups and models an administrator denied a user are left out of every list
// the user reads; anonymous visitors of the pricing page are unaffected.
func TestModelListsLeaveOutWhatTheUserIsDenied(t *testing.T) {
	withSelfUseModeEnabled(t)
	db := setupModelListControllerTestDB(t)
	originalAutoGroups := setting.AutoGroups2JsonString()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(originalAutoGroups))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
		model.InvalidatePricingCache()
	})
	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default"]`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","auto":"Auto"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":2}`))
	user := model.User{Id: 1003, Username: "restricted-lists", Password: "password", Group: "default", Status: common.UserStatusEnabled,
		AccessRestrictions: `{"denied_groups":["vip"],"denied_models":["claude"]}`}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "gpt-4o", ChannelId: 1, Enabled: true},
		{Group: "default", Model: "claude-3-5-sonnet-20241022", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "vip-only-model", ChannelId: 1, Enabled: true},
		{Group: "vip", Model: "claude-3-opus", ChannelId: 1, Enabled: true},
	}).Error)
	model.InvalidatePricingCache()
	serve := func(path string, signedIn bool, handler gin.HandlerFunc) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			ctx.Set("id", user.Id)
			user.ToBaseUser().WriteContext(ctx)
		}
		handler(ctx)
		return recorder
	}

	listed := serve("/v1/models", true, func(c *gin.Context) { ListModels(c, constant.ChannelTypeOpenAI) })
	assert.Equal(t, map[string]struct{}{"gpt-4o": {}}, decodeListModelsResponse(t, listed))
	for path, want := range map[string][]string{
		"/api/user/models":            {"gpt-4o"},
		"/api/user/models?group=auto": {"gpt-4o"},
		"/api/user/models?group=vip":  nil,
	} {
		assert.ElementsMatch(t, want, decodeUserModelsResponse(t, serve(path, true, GetUserModels)), path)
	}

	type pricingPage struct {
		Data        []model.Pricing    `json:"data"`
		UsableGroup map[string]string  `json:"usable_group"`
		GroupRatio  map[string]float64 `json:"group_ratio"`
		AutoGroups  []string           `json:"auto_groups"`
		ModelOrder  any                `json:"model_order"`
	}
	pricing := func(signedIn bool) pricingPage {
		var page pricingPage
		require.NoError(t, common.Unmarshal(serve("/api/pricing", signedIn, GetPricing).Body.Bytes(), &page))
		return page
	}
	restricted := pricing(true)
	assert.Equal(t, []string{"gpt-4o"}, slices.Collect(maps.Keys(pricingByModelName(restricted.Data))))
	assert.NotContains(t, restricted.UsableGroup, "vip")
	assert.NotContains(t, restricted.GroupRatio, "vip")
	assert.Equal(t, []string{"default"}, restricted.AutoGroups)
	order, err := common.Marshal(restricted.ModelOrder)
	require.NoError(t, err)
	assert.NotContains(t, string(order), "claude")
	anonymous := pricing(false)
	assert.ElementsMatch(t, []string{"gpt-4o", "claude-3-5-sonnet-20241022", "vip-only-model", "claude-3-opus"}, slices.Collect(maps.Keys(pricingByModelName(anonymous.Data))))
	assert.Contains(t, anonymous.UsableGroup, "vip")
	assert.Equal(t, []string{"vip", "default"}, anonymous.AutoGroups)
}
