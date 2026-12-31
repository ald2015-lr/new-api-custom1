package controller

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestChannelTagPagination(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			channels := []model.Channel{
				{Id: 1, Tag: new("b"), Name: "hit-b", Models: "target", Group: "vip", Type: 1},
				{Id: 2, Tag: new("a"), Name: "hit-a", Models: "target", Group: "default,vip", Type: 1},
				{Id: 3, Tag: new("a"), Name: "sibling", Models: "other", Group: "vip", Type: 1},
				{Id: 4, Tag: new("a"), Name: "another type", Group: "vip", Type: 2},
				{Id: 5, Tag: new("a"), Name: "another group", Group: "default", Type: 1},
				{Id: 6, Tag: new("0-disabled"), Name: "hit-disabled", Models: "target", Group: "vip", Type: 1, Status: common.ChannelStatusAutoDisabled},
				{Id: 7, Tag: new("0-other"), Name: "hit-other", Models: "target", Group: "vip", Type: 2},
				{Id: 8, Tag: new("c"), Name: "hit-c", Models: "other", Group: "vip", Type: 1},
				{Id: 9, Tag: new(""), Name: "hit-empty", Models: "target", Group: "vip", Type: 1},
				{Id: 10, Name: "hit-untagged", Models: "target", Group: "vip", Type: 1},
			}
			require.NoError(t, db.Create(&channels).Error)

			const filters = "group=vip&status=enabled&type=1&sort_by=id"
			const search = "/api/channel/search?keyword=hit&model=target&" + filters
			const tags = search + "&tag_mode=true&page_size=1"
			tagCounts := map[int]int{1: 3, 2: 2}
			for _, tc := range []struct {
				name    string
				handler gin.HandlerFunc
				path    string
				total   int
				ids     []int
				counts  map[int]int
			}{
				{"list", GetAllChannels, "/api/channel/?" + filters + "&tag_mode=true&page_size=1", 3, []int{3, 2}, map[int]int{1: 6, 2: 2}},
				{"first tag", SearchChannels, tags + "&p=1", 2, []int{3, 2}, tagCounts},
				{"second tag", SearchChannels, tags + "&p=2", 2, []int{1}, tagCounts},
				{"past last tag", SearchChannels, tags + "&p=3", 2, []int{}, tagCounts},
				{"overflowing offset", SearchChannels, fmt.Sprintf("%s&tag_mode=true&page_size=2&p=%d", search, math.MaxInt), 2, []int{}, tagCounts},
				{"no matches", SearchChannels, "/api/channel/search?tag_mode=true&keyword=missing", 0, []int{}, map[int]int{}},
				{"sort within tags", SearchChannels, search + "&tag_mode=true&page_size=2&sort_order=asc", 2, []int{2, 3, 1}, tagCounts},
				{"individual channels", SearchChannels, search + "&page_size=1&p=2", 4, []int{9}, map[int]int{1: 4, 2: 1}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var result struct {
						Success bool
						Data    struct {
							Total      int
							Items      []model.Channel
							TypeCounts map[int]int `json:"type_counts"`
						}
					}
					recorder := modelManagementRequest(t, tc.handler, http.MethodGet, tc.path, nil, &result)
					require.True(t, result.Success, recorder.Body.String())
					assert.Equal(t, tc.total, result.Data.Total)
					ids := make([]int, len(result.Data.Items))
					for i, item := range result.Data.Items {
						ids[i] = item.Id
					}
					assert.Equal(t, tc.ids, ids)
					assert.Equal(t, tc.counts, result.Data.TypeCounts)
				})
			}
		})
	}
}

func TestGetChannelDefaultBaseURLsUsesBuiltInDefaults(t *testing.T) {
	originalBaseURLs := constant.ChannelBaseURLs
	constant.ChannelBaseURLs = append([]string(nil), originalBaseURLs...)
	constant.ChannelBaseURLs[constant.ChannelTypeDeepSeek] = "https://deepseek.server.example"
	t.Cleanup(func() {
		constant.ChannelBaseURLs = originalBaseURLs
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/channel/default_base_urls", nil)
	GetChannelDefaultBaseURLs(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool           `json:"success"`
		Data    map[int]string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	assert.Equal(t, "https://deepseek.server.example", response.Data[constant.ChannelTypeDeepSeek])
	assert.Equal(t, "https://api.openai.com", response.Data[constant.ChannelTypeOpenAI])
	assert.NotContains(t, response.Data, constant.ChannelTypeAzure)
	assert.NotContains(t, response.Data, constant.ChannelTypeNewAPI)
	assert.NotContains(t, response.Data, constant.ChannelTypeTaskPlugin)
	assert.Equal(t, "https://opencode.ai/inference/openai", response.Data[constant.ChannelTypeOpenCode])
}

func TestValidateChannelProxy(t *testing.T) {
	tests := []struct {
		name    string
		proxy   string
		wantErr bool
	}{
		{name: "empty"},
		{name: "http", proxy: "http://proxy.example:8080"},
		{name: "https", proxy: "https://proxy.example:8443"},
		{name: "socks5", proxy: "socks5://proxy.example"},
		{name: "socks5h", proxy: "socks5h://proxy.example:1080/"},
		{name: "unsupported", proxy: "ftp://proxy.example", wantErr: true},
		{name: "path", proxy: "socks5://proxy.example:1080/path", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setting, err := common.Marshal(dto.ChannelSettings{Proxy: test.proxy})
			require.NoError(t, err)
			channel := &model.Channel{
				Type:    constant.ChannelTypeOpenAI,
				Setting: common.GetPointer(string(setting)),
			}

			err = validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "invalid channel proxy")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidateChannelRequiresNewAPIBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL *string
		wantErr bool
	}{
		{name: "missing", wantErr: true},
		{name: "blank", baseURL: common.GetPointer("  "), wantErr: true},
		{name: "configured", baseURL: common.GetPointer("https://new-api.example")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			channel := &model.Channel{
				Type:    constant.ChannelTypeNewAPI,
				BaseURL: test.baseURL,
			}

			err := validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "New API channel base URL cannot be empty")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestNewAPIChannelRegistration(t *testing.T) {
	apiType, ok := common.ChannelType2APIType(constant.ChannelTypeNewAPI)

	require.True(t, ok)
	assert.Equal(t, constant.APITypeNewAPI, apiType)
	assert.Equal(t, "New API", constant.GetChannelTypeName(constant.ChannelTypeNewAPI))
	require.Greater(t, len(constant.ChannelBaseURLs), constant.ChannelTypeNewAPI)
	assert.Empty(t, constant.ChannelBaseURLs[constant.ChannelTypeNewAPI])
}

// NovelAI is built-in type 64: its own API type and adaptor, NovelAI's image
// host as the default base URL, OpenAI image generation and chat completions
// (converted) and the NovelAI native endpoint for every model but the
// inpainting ones, which only the native endpoint (and a masked edit) serves,
// and the official models offered without asking an upstream for a list.
func TestNovelAIChannelRegistration(t *testing.T) {
	apiType, ok := common.ChannelType2APIType(constant.ChannelTypeNovelAI)

	require.True(t, ok)
	assert.Equal(t, 64, constant.ChannelTypeNovelAI)
	assert.Equal(t, constant.APITypeNovelAI, apiType)
	assert.Equal(t, "NovelAI", constant.GetChannelTypeName(constant.ChannelTypeNovelAI))
	assert.Equal(t, "https://image.novelai.net", constant.GetChannelBaseURL(constant.ChannelTypeNovelAI))
	imageEndpoints := []constant.EndpointType{constant.EndpointTypeImageGeneration, constant.EndpointTypeOpenAI, constant.EndpointTypeNovelAI}
	assert.Equal(t, imageEndpoints, common.GetEndpointTypesByChannelType(constant.ChannelTypeNovelAI, "nai-diffusion-4-5-full"))
	assert.Equal(t, imageEndpoints, common.GetEndpointTypesByChannelType(constant.ChannelTypeNovelAI, "gpt-image-2"))
	for _, inpainting := range []string{"nai-diffusion-4-5-full-inpainting", "nai-diffusion-5-full-medium-inpainting"} {
		assert.Equal(t, []constant.EndpointType{constant.EndpointTypeNovelAI}, common.GetEndpointTypesByChannelType(constant.ChannelTypeNovelAI, inpainting), inpainting)
	}
	assert.Equal(t, novelai.ModelList, channelId2Models[constant.ChannelTypeNovelAI])
	models, err := fetchChannelUpstreamModelIDs(&model.Channel{Type: constant.ChannelTypeNovelAI, Key: "pst-test"})
	require.NoError(t, err)
	assert.Equal(t, novelai.ModelList, models)
}

func TestOpenCodeChannelRegistration(t *testing.T) {
	apiType, ok := common.ChannelType2APIType(constant.ChannelTypeOpenCode)

	require.True(t, ok)
	// Stored channels have the number: 64, as upstream numbers it, is NovelAI here.
	assert.Equal(t, 65, constant.ChannelTypeOpenCode)
	assert.Equal(t, constant.APITypeOpenCode, apiType)
	assert.Equal(t, "OpenCode", constant.GetChannelTypeName(constant.ChannelTypeOpenCode))
	assert.Equal(t, "https://opencode.ai/inference/openai", constant.GetChannelBaseURL(constant.ChannelTypeOpenCode))
	assert.Equal(t, "opencode", channelOwnerName(constant.ChannelTypeOpenCode))
	assert.Equal(t, []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
	}, common.GetEndpointTypesByChannelType(constant.ChannelTypeOpenCode, "deepseek-v4.1-flash"))
	assert.Equal(t, []constant.EndpointType{
		constant.EndpointTypeOpenAIResponse,
	}, common.GetEndpointTypesByChannelType(constant.ChannelTypeOpenCode, "o3-pro"))
	assert.Equal(t, []constant.EndpointType{
		constant.EndpointTypeImageGeneration,
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
	}, common.GetEndpointTypesByChannelType(constant.ChannelTypeOpenCode, "gpt-image-2.5-sunburst"))
}

func TestResponsesCompactChannelSupport(t *testing.T) {
	tests := []struct {
		name        string
		channelType int
		apiType     int
		want        bool
	}{
		{name: "OpenAI", channelType: constant.ChannelTypeOpenAI, apiType: constant.APITypeOpenAI, want: true},
		{name: "Azure", channelType: constant.ChannelTypeAzure, apiType: constant.APITypeOpenAI, want: true},
		{name: "Codex", channelType: constant.ChannelTypeCodex, apiType: constant.APITypeCodex, want: true},
		{name: "Advanced Custom", channelType: constant.ChannelTypeAdvancedCustom, apiType: constant.APITypeAdvancedCustom, want: true},
		{name: "Sub2API", channelType: constant.ChannelTypeSub2API, apiType: constant.APITypeSub2API, want: true},
		{name: "New API", channelType: constant.ChannelTypeNewAPI, apiType: constant.APITypeNewAPI, want: true},
		{name: "OpenCode", channelType: constant.ChannelTypeOpenCode, apiType: constant.APITypeOpenCode, want: false},
		{name: "Anthropic", channelType: constant.ChannelTypeAnthropic, apiType: constant.APITypeAnthropic, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, common.SupportsResponsesCompact(test.channelType, test.apiType))
		})
	}
}

func TestMultiprotocolGatewayEndpointTypes(t *testing.T) {
	want := []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
		constant.EndpointTypeOpenAIResponseCompact,
		constant.EndpointTypeAnthropic,
		constant.EndpointTypeGemini,
		constant.EndpointTypeOpenAIAlphaSearch,
	}

	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeNewAPI, "gpt-5"))
	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeSub2API, "gpt-5"))
}

func TestCopyChannelRejectsInvalidLegacyProxySettings(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	settingBytes, err := common.Marshal(dto.ChannelSettings{
		Proxy: "socks5://proxy.example/legacy-path",
	})
	require.NoError(t, err)
	setting := string(settingBytes)
	origin := &model.Channel{
		Type:    constant.ChannelTypeOpenAI,
		Name:    "legacy proxy channel",
		Key:     "test-key",
		Models:  "gpt-test",
		Group:   "default",
		Setting: &setting,
	}
	require.NoError(t, db.Create(origin).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprintf("%d", origin.Id)}}
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/copy", nil)

	CopyChannel(ctx)

	assert.Contains(t, recorder.Body.String(), "invalid channel settings")
	var channelCount int64
	require.NoError(t, db.Model(&model.Channel{}).Count(&channelCount).Error)
	assert.Equal(t, int64(1), channelCount)
}

func TestDeleteChannelResetsProxyCacheWhenPreReadFails(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}))
	service.ResetProxyClientCache()
	t.Cleanup(service.ResetProxyClientCache)

	proxyURL := "http://proxy.example:8080"
	beforeDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: "999999"}}
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/999999", nil)

	DeleteChannel(ctx)

	assert.Contains(t, recorder.Body.String(), `"success":true`)
	afterDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)
	assert.NotSame(t, beforeDelete, afterDelete)
}

func TestDeleteChannelBatchReportsAndAuditsActualDeletedCount(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}))
	channel := &model.Channel{Name: "existing", Key: "test-key"}
	require.NoError(t, db.Create(channel).Error)

	requestBody, err := common.Marshal(ChannelBatch{Ids: []int{channel.Id, 999999}})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/batch", bytes.NewReader(requestBody))
	ctx.Request.Header.Set("Content-Type", "application/json")

	DeleteChannelBatch(ctx)

	var response struct {
		Success bool  `json:"success"`
		Data    int64 `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.Equal(t, int64(1), response.Data)

	var auditLog model.AuditLog
	require.NoError(t, db.Order("id desc").First(&auditLog).Error)
	var auditData struct {
		Operation struct {
			Params map[string]any `json:"params"`
		} `json:"op"`
	}
	encodedAudit, err := common.Marshal(auditLog.Other)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(encodedAudit, &auditData))
	assert.Equal(t, float64(1), auditData.Operation.Params["count"])
}

// Nobody can fetch the result of a task whose channel was deleted. It was
// marked failed, but the user got nothing back. A channel this server's cache
// does not know, or a database that does not answer, ends no task.
func TestMidjourneyTasksOfADeletedChannelAreRefunded(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	service.InitHttpClient()
	require.NoError(t, db.AutoMigrate(&model.Midjourney{}, &model.Token{}, &model.Log{}))
	originalCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() { common.MemoryCacheEnabled = originalCache })
	user := model.User{Username: "painter", Status: common.UserStatusEnabled, Group: "default", Quota: 1000, UsedQuota: 700}
	require.NoError(t, db.Create(&user).Error)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) }))
	t.Cleanup(upstream.Close)
	added := &model.Channel{Type: constant.ChannelTypeMidjourney, Name: "not cached yet", Key: "k", Status: common.ChannelStatusEnabled, BaseURL: &upstream.URL}
	require.NoError(t, db.Create(added).Error)
	tasks := []model.Midjourney{
		{UserId: user.Id, MjId: "gone", ChannelId: 4711, Status: "IN_PROGRESS", Progress: "10%", Quota: 700},
		{UserId: user.Id, MjId: "running", ChannelId: added.Id, Status: "IN_PROGRESS", Progress: "10%", Quota: 50, SubmitTime: time.Now().Add(-30 * time.Minute).UnixMilli()},
		// Its request may still be charging for it.
		{UserId: user.Id, MjId: "submitted just now", ChannelId: 4711, Progress: "0%", Quota: 90, SubmitTime: time.Now().UnixMilli()},
	}
	require.NoError(t, db.Create(&tasks).Error)

	failReads := true
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_channels", func(tx *gorm.DB) {
		if _, channel := tx.Statement.Model.(*model.Channel); channel && failReads {
			_ = tx.AddError(errors.New("invalid connection"))
		}
	}))
	state := func() (balance int, unfinished []string) {
		require.NoError(t, db.Model(&model.User{}).Where("id = ?", user.Id).Pluck("quota", &balance).Error)
		require.NoError(t, db.Model(&model.Midjourney{}).Where("progress <> ?", "100%").Order("mj_id").Pluck("mj_id", &unfinished).Error)
		return balance, unfinished
	}
	runMidjourneyTaskUpdateOnce(context.Background(), nil)
	balance, unfinished := state()
	assert.Equal(t, 1000, balance)
	assert.Equal(t, []string{"gone", "running", "submitted just now"}, unfinished)

	// A refund that does not go through leaves the task for the next pass.
	failReads = false
	failRefunds := true
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:fail_users", func(tx *gorm.DB) {
		if _, user := tx.Statement.Model.(*model.User); user && failRefunds {
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		}
	}))
	runMidjourneyTaskUpdateOnce(context.Background(), nil)
	balance, unfinished = state()
	assert.Equal(t, 1000, balance)
	assert.Equal(t, []string{"gone", "running", "submitted just now"}, unfinished)

	failRefunds = false
	for range 2 {
		runMidjourneyTaskUpdateOnce(context.Background(), nil)
		balance, unfinished = state()
		assert.Equal(t, 1700, balance)
		assert.Equal(t, []string{"running", "submitted just now"}, unfinished)
	}
	var refunds []model.Log
	require.NoError(t, db.Where("type = ?", model.LogTypeRefund).Find(&refunds).Error)
	require.Len(t, refunds, 1)
	assert.Equal(t, 700, refunds[0].Quota)

	// The upstream took the money and named no task: nobody can ask for it.
	require.NoError(t, db.Create(&model.Midjourney{UserId: user.Id, ChannelId: added.Id, Progress: "0%", Quota: 40}).Error)
	runMidjourneyTaskUpdateOnce(context.Background(), nil)
	balance, _ = state()
	assert.Equal(t, 1740, balance)
}

// The upstream answers each key of a multi-key channel only for the tasks that
// this key submitted. All keys in one header are not even a valid request.
func TestMidjourneyTasksArePolledWithTheKeyThatSubmittedThem(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	service.InitHttpClient()
	require.NoError(t, db.AutoMigrate(&model.Midjourney{}, &model.Token{}, &model.Log{}))
	user := model.User{Username: "painter", Status: common.UserStatusEnabled, Group: "default", Quota: 1000}
	require.NoError(t, db.Create(&user).Error)
	knownTo := map[string][]string{"key-a": {"of a"}, "key-b": {"of b", "before the update"}, "key-c": {"of a removed key"}}
	var queries []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var query struct {
			IDs []string `json:"ids"`
		}
		assert.NoError(t, common.DecodeJson(r.Body, &query))
		key := r.Header.Get("mj-api-secret")
		queries = append(queries, key+": "+strings.Join(query.IDs, ", "))
		if key == "key-blocked" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		answer := []taskdto.MidjourneyDto{}
		for _, id := range query.IDs {
			if slices.Contains(knownTo[key], id) {
				answer = append(answer, taskdto.MidjourneyDto{MjId: id, Status: "SUCCESS", Progress: "100%", SubmitTime: time.Now().UnixMilli()})
			}
		}
		body, err := common.Marshal(answer)
		assert.NoError(t, err)
		_, _ = w.Write(body)
	}))
	t.Cleanup(upstream.Close)
	channel := &model.Channel{
		Type: constant.ChannelTypeMidjourney, Name: "multi", Key: "key-a\nkey-blocked\nkey-b\nkey-c", Status: common.ChannelStatusEnabled, BaseURL: &upstream.URL,
		ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 4},
	}
	require.NoError(t, db.Create(channel).Error)
	recently, longAgo := time.Now().Add(-30*time.Minute).UnixMilli(), time.Now().Add(-2*time.Hour).UnixMilli()
	for i, task := range []model.Midjourney{
		{MjId: "of a", ChannelKey: "key-a", SubmitTime: recently},
		{MjId: "of b", ChannelKey: "key-b", SubmitTime: recently},
		{MjId: "before the update", SubmitTime: recently},
		{MjId: "of a removed key", ChannelKey: "key-removed", SubmitTime: recently},
		{MjId: "lost", ChannelKey: "key-a", SubmitTime: longAgo},
		{MjId: "lost before the update", SubmitTime: longAgo},
		{MjId: "not known yet", ChannelKey: "key-a", SubmitTime: recently},
		{MjId: "of the blocked key", ChannelKey: "key-blocked", SubmitTime: longAgo},
	} {
		task.UserId, task.ChannelId, task.Status, task.Progress, task.Quota = user.Id, channel.Id, "IN_PROGRESS", "10%", 1<<i
		require.NoError(t, db.Create(&task).Error)
	}

	runMidjourneyTaskUpdateOnce(context.Background(), nil)

	// A task without a key of the channel is looked for until one finds it.
	assert.Equal(t, []string{
		"key-a: of a, lost, not known yet, before the update, of a removed key, lost before the update",
		"key-blocked: of the blocked key, before the update, of a removed key, lost before the update",
		"key-b: of b, before the update, of a removed key, lost before the update",
		"key-c: of a removed key, lost before the update",
	}, queries)
	var stored []model.Midjourney
	require.NoError(t, db.Order("id").Find(&stored).Error)
	states := make(map[string]string)
	for _, task := range stored {
		states[task.MjId] = strings.TrimSpace(task.Status + " " + task.FailReason)
	}
	const timedOut = "FAILURE Upstream task timed out (over 1 hour)"
	assert.Equal(t, map[string]string{
		"of a": "SUCCESS", "of b": "SUCCESS", "before the update": "SUCCESS", "of a removed key": "SUCCESS",
		"lost": timedOut, "lost before the update": timedOut,
		"not known yet": "IN_PROGRESS", "of the blocked key": "IN_PROGRESS",
	}, states)
	var balance int
	require.NoError(t, db.Model(&model.User{}).Where("id = ?", user.Id).Pluck("quota", &balance).Error)
	assert.Equal(t, 1000+1<<4+1<<5, balance, "the two lost tasks are refunded")
	assert.Equal(t, "key-a", stored[0].ChannelKey, "the poll keeps the key")

	for name, list := range map[string]gin.HandlerFunc{"all": GetAllMidjourney, "own": GetUserMidjourney} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Set("id", user.Id)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/mj/?p=1&page_size=20", nil)
		list(ctx)
		assert.Contains(t, recorder.Body.String(), "lost before the update", name)
		assert.NotContains(t, recorder.Body.String(), "key-", name)
	}
}

func TestSettleTestQuotaUsesTieredBilling(t *testing.T) {
	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:   "tiered_expr",
			ExprString:    `param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`,
			ExprHash:      billingexpr.ExprHashString(`param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`),
			GroupRatio:    1,
			EstimatedTier: "stream",
			QuotaPerUnit:  common.QuotaPerUnit,
			ExprVersion:   1,
		},
		BillingRequestInput: &billingexpr.RequestInput{
			Body: []byte(`{"stream":true}`),
		},
	}

	quota, result := settleTestQuota(info, types.PriceData{
		ModelRatio:      1,
		CompletionRatio: 2,
	}, &dto.Usage{
		PromptTokens: 1000,
	})

	require.Equal(t, 1500, quota)
	require.NotNil(t, result)
	require.Equal(t, "stream", result.MatchedTier)
}

func TestBuildTestLogOtherInjectsTieredInfo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode: "tiered_expr",
			ExprString:  `tier("base", p * 2)`,
		},
		ChannelMeta: &relaycommon.ChannelMeta{},
	}
	priceData := types.PriceData{
		GroupRatioInfo: types.GroupRatioInfo{GroupRatio: 1},
	}
	usage := &dto.Usage{
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 12,
		},
	}

	requestRules := []billingexpr.RequestRuleTrace{{
		Cond:       `param("service_tier") == "fast"`,
		Multiplier: 2,
		Matched:    true,
	}}
	other := buildTestLogOther(ctx, info, priceData, usage, &billingexpr.TieredResult{
		MatchedTier:  "base",
		RequestRules: requestRules,
	})

	fields := other.Snapshot()
	require.Equal(t, "tiered_expr", fields["billing_mode"])
	require.Equal(t, "base", fields["matched_tier"])
	require.Equal(t, requestRules, fields["request_rules"])
	require.NotEmpty(t, fields["expr_b64"])
}

func TestResolveChannelTestUserIDUsesRequestUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Set("id", 2)

	userID, err := resolveChannelTestUserID(ctx)

	require.NoError(t, err)
	require.Equal(t, 2, userID)
}

func TestSelectChannelsForAutomaticTestPassiveRecoveryOnlyUsesAutoDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, channelTestTaskPayload{Mode: operation_setting.ChannelTestModePassiveRecovery})

	require.Len(t, selected, 1)
	require.Equal(t, 2, selected[0].Id)
}

func TestSelectChannelsForAutomaticTestScheduledSkipsManualDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, channelTestTaskPayload{Mode: operation_setting.ChannelTestModeScheduledAll})

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 2, selected[1].Id)
}

func TestSelectChannelsForAutomaticTestAutoBanOnlyUsesEligibleChannels(t *testing.T) {
	autoBanEnabled := 1
	autoBanDisabled := 0
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled, AutoBan: &autoBanEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled, AutoBan: &autoBanDisabled},
		{Id: 3, Status: common.ChannelStatusAutoDisabled, AutoBan: &autoBanEnabled},
		{Id: 4, Status: common.ChannelStatusManuallyDisabled, AutoBan: &autoBanEnabled},
		{Id: 5, Status: common.ChannelStatusEnabled},
	}

	selected := selectChannelsForAutomaticTest(channels, channelTestTaskPayload{Mode: operation_setting.ChannelTestModeAutoBanOnly})

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 3, selected[1].Id)
}

func TestRunChannelTestWorkersHonorsConfiguredConcurrency(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	release := make(chan struct{})
	var active atomic.Int32
	var maxActive atomic.Int32
	progress := make([]int, 0, len(channels)+1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			context.Background(),
			channels,
			2,
			func(_ context.Context, _ *model.Channel) channelTestSummary {
				current := active.Add(1)
				defer active.Add(-1)
				for {
					observed := maxActive.Load()
					if current <= observed || maxActive.CompareAndSwap(observed, current) {
						break
					}
				}
				started <- struct{}{}
				<-release
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	select {
	case <-started:
		t.Fatal("started more channel tests than the configured concurrency")
	default:
	}
	close(release)

	summary := <-summaryResult

	assert.Equal(t, int32(2), maxActive.Load())
	assert.Equal(t, channelTestSummary{Tested: 4, Succeeded: 4}, summary)
	assert.Equal(t, []int{0, 1, 2, 3, 4}, progress)
}

func TestRunChannelTestWorkersStopsAfterCancellation(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	ctx, cancel := context.WithCancel(context.Background())
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	progress := make([]int, 0, 1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			ctx,
			channels,
			2,
			func(ctx context.Context, _ *model.Channel) channelTestSummary {
				started <- struct{}{}
				<-ctx.Done()
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	cancel()

	summary := <-summaryResult

	select {
	case <-started:
		t.Fatal("started another channel test after cancellation")
	default:
	}
	assert.Equal(t, channelTestSummary{Tested: 2, Succeeded: 2}, summary)
	assert.Equal(t, []int{0}, progress)
}

func TestTestAllChannelsRejectsExistingActiveTask(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))

	existing, err := model.CreateSystemTask(model.SystemTaskTypeChannelTest, nil, nil)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/test", nil)

	TestAllChannels(ctx)

	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Contains(t, recorder.Body.String(), existing.TaskID)
	require.Contains(t, recorder.Body.String(), "A channel test task is already running or queued")
}

func TestRunChannelTestWorkersCountsAPanickingTestAsFailed(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
	}
	var summary channelTestSummary
	require.NotPanics(t, func() {
		summary = runChannelTestWorkers(context.Background(), channels, 1, func(_ context.Context, channel *model.Channel) channelTestSummary {
			if channel.Id == 2 {
				panic("adaptor bug")
			}
			return channelTestSummary{Tested: 1, Succeeded: 1}
		}, nil)
	})

	assert.Equal(t, channelTestSummary{Tested: 2, Succeeded: 1, Failed: 1}, summary)
}

// One upstream that takes the request and stays silent, before its answer or in
// the middle of it, is a failed test and does not hold up the other channels.
func TestChannelTestsGoOnPastASilentUpstream(t *testing.T) {
	db, user, _, _ := setupChannelTestGolden(t)
	originalTimeout, originalThreshold := channelTestMinTimeout, common.ChannelDisableThreshold
	originalAutoDisable, originalInterval := common.AutomaticDisableChannelEnabled, common.RequestInterval
	channelTestMinTimeout, common.ChannelDisableThreshold = 300*time.Millisecond, -10
	common.AutomaticDisableChannelEnabled, common.RequestInterval = false, 0
	t.Cleanup(func() {
		channelTestMinTimeout, common.ChannelDisableThreshold = originalTimeout, originalThreshold
		common.AutomaticDisableChannelEnabled, common.RequestInterval = originalAutoDisable, originalInterval
	})
	silent := func(sendFirst string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if sendFirst != "" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(sendFirst))
				_ = http.NewResponseController(w).Flush()
			}
			<-r.Context().Done()
		}))
		t.Cleanup(func() {
			server.CloseClientConnections() // Close waits for them
			server.Close()
		})
		return server.URL
	}
	const chatReply = `{"id":"1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	answering, _ := newChannelTestUpstream(t, http.StatusOK, "application/json", chatReply)
	var channels []*model.Channel
	for _, baseURL := range []string{silent(""), silent(`{"id":"1",`), answering} {
		channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Name: "c", Key: "k", Status: common.ChannelStatusEnabled, BaseURL: &baseURL, Models: "golden-chat", Group: "default"}
		require.NoError(t, db.Create(channel).Error)
		channels = append(channels, channel)
	}

	done := make(chan channelTestSummary, 1)
	go func() { done <- performChannelTests(context.Background(), channels, user.Id, true, 1, nil) }()
	select {
	case summary := <-done:
		assert.Equal(t, channelTestSummary{Tested: 3, Succeeded: 1, Failed: 2}, summary)
	case <-time.After(30 * time.Second):
		t.Fatal("the tests wait for the silent upstream")
	}
}

// A test that stops before its request, because the channel's type has no test
// or because the lookup of the test user failed on a stalled database, says
// nothing about the channel and must not disable it, however long it took.
func TestHealthCheckIgnoresTestsThatNeverReachTheChannel(t *testing.T) {
	originalAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = originalAutoDisable })

	autoBan := 1
	channel := &model.Channel{Id: 1, Type: constant.ChannelTypeMidjourney, Status: common.ChannelStatusEnabled, AutoBan: &autoBan}
	var summary channelTestSummary
	require.NotPanics(t, func() {
		summary = testChannelForHealthCheck(context.Background(), channel, 1, true, -1)
	})

	assert.Equal(t, channelTestSummary{}, summary)
	summary = applyChannelHealthCheck(channel, testResult{localErr: errors.New("record not found")}, 60_000, true, 20_000)
	assert.Equal(t, channelTestSummary{Tested: 1, Failed: 1}, summary)
}

// A NovelAI channel test, manual or automatic, reads the account with the
// channel key (GET /user/subscription), which spends no Anlas, and never
// generates. A rejected key fails with NovelAI's 401, which the automatic
// disable rules act on.
func TestNovelAIChannelTestReadsTheAccountInsteadOfGenerating(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	originalAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = originalAutoDisable })
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer pst-valid" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"statusCode":401,"message":"Invalid accessToken."}`))
			return
		}
		_, _ = w.Write([]byte(`{"tier":3,"active":true,"trainingStepsLeft":{"fixedTrainingStepsLeft":10000,"purchasedTrainingSteps":0}}`))
	}))
	t.Cleanup(server.Close)
	user := model.User{Username: "novelai-tester", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, db.Create(&user).Error)

	for _, tc := range []struct {
		key        string
		wantStatus int
	}{
		{key: "pst-valid"},
		{key: "pst-revoked", wantStatus: http.StatusUnauthorized},
	} {
		t.Run(tc.key, func(t *testing.T) {
			paths = nil
			channel := &model.Channel{Type: constant.ChannelTypeNovelAI, Key: tc.key, Name: "novelai", Status: common.ChannelStatusEnabled,
				Group: "default", Models: "nai-diffusion-4-5-full", BaseURL: common.GetPointer(server.URL)}
			require.NoError(t, db.Create(channel).Error)

			result := testChannel(context.Background(), channel, user.Id, "", "", false)

			require.NotNil(t, result.context, "the test reached the channel")
			assert.Equal(t, []string{"GET /user/subscription"}, paths)
			stored, err := model.GetChannelById(channel.Id, true)
			require.NoError(t, err)
			// The console keeps what the test read, or why it failed.
			reading := stored.GetNovelAIAccount().Keys["0"]
			if tc.wantStatus == 0 {
				require.NoError(t, result.localErr)
				assert.Nil(t, result.newAPIError)
				assert.Equal(t, model.NovelAIReadingByTest, reading.Source)
				assert.Equal(t, int64(model.NovelAIOpusTier), reading.Tier)
				assert.Equal(t, 10000.0, stored.Balance)
				return
			}
			require.NotNil(t, result.newAPIError)
			assert.Equal(t, tc.wantStatus, result.newAPIError.StatusCode)
			assert.Equal(t, "NovelAI account answered HTTP 401: Invalid accessToken.", result.localErr.Error())
			assert.True(t, service.ShouldDisableChannel(result.newAPIError))
			assert.Zero(t, reading.ReadAt)
			assert.Equal(t, "NovelAI account answered HTTP 401: Invalid accessToken.", reading.Error)
		})
	}

	t.Run("a multi-key channel keeps the reading at the tested key's index", func(t *testing.T) {
		channel := &model.Channel{Type: constant.ChannelTypeNovelAI, Key: "pst-revoked\npst-valid", Name: "novelai-pool", Status: common.ChannelStatusEnabled,
			Group: "default", Models: "nai-diffusion-4-5-full", BaseURL: common.GetPointer(server.URL),
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled}}}
		require.NoError(t, db.Create(channel).Error)

		result := testChannel(context.Background(), channel, user.Id, "", "", false)

		require.NoError(t, result.localErr)
		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		readings := stored.GetNovelAIAccount().Keys
		require.Len(t, readings, 1)
		assert.Equal(t, model.NovelAIReadingByTest, readings["1"].Source)
	})

	// The console shows the failure of a test it runs in its own language.
	t.Run("the console receives the failure as a translatable message", func(t *testing.T) {
		channel := &model.Channel{Type: constant.ChannelTypeNovelAI, Key: "pst-revoked", Name: "novelai", Status: common.ChannelStatusEnabled,
			Group: "default", Models: "nai-diffusion-4-5-full", BaseURL: common.GetPointer(server.URL)}
		require.NoError(t, db.Create(channel).Error)
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Set("id", user.Id)
		ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprint(channel.Id)}}
		ctx.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/channel/test/%d", channel.Id), nil)

		TestChannel(ctx)

		var response struct {
			Success       bool           `json:"success"`
			Message       string         `json:"message"`
			MessageKey    string         `json:"message_key"`
			MessageParams map[string]any `json:"message_params"`
			ErrorCode     string         `json:"error_code"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		assert.False(t, response.Success)
		assert.Equal(t, "NovelAI account answered HTTP 401: Invalid accessToken.", response.Message)
		assert.Equal(t, "NovelAI account answered HTTP {{status}}: {{message}}", response.MessageKey)
		assert.Equal(t, map[string]any{"status": float64(http.StatusUnauthorized), "message": "Invalid accessToken."}, response.MessageParams)
		assert.Equal(t, "bad_response_status_code", response.ErrorCode)
	})
}

// A forwarder in front of NovelAI answers chat with the image as Markdown
// base64, 541,232 characters here, often without usage. Channel tests of it
// logged "0 / 206,049": the test prompt was never estimated and the base64 was
// counted as completion text. A forwarder that counts characters in a streamed
// usage chunk logged "0 / 541,232". The fake mirrors the forwarder used to
// reproduce the report: the model name picks the usage shape.
func TestChannelTestCountsInlineImagesAsImages(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	models := []string{"nai-md-nousage", "nai-md-zerousage", "nai-md-lencount", "nai-md-usage"}
	originalRatios := ratio_setting.ModelRatio2JSONString()
	ratios, err := common.Marshal(map[string]float64{models[0]: 1, models[1]: 1, models[2]: 1, models[3]: 1})
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(string(ratios)))
	originalLogConsume, originalCountToken, originalTimeout := common.LogConsumeEnabled, constant.CountToken, constant.StreamingTimeout
	common.LogConsumeEnabled, constant.CountToken, constant.StreamingTimeout = true, true, 30
	t.Cleanup(func() {
		common.LogConsumeEnabled, constant.CountToken, constant.StreamingTimeout = originalLogConsume, originalCountToken, originalTimeout
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(originalRatios))
	})

	rng := rand.New(rand.NewPCG(1, 2))
	payload := make([]byte, 405_900)
	for i := range payload {
		payload[i] = byte(rng.UintN(256))
	}
	content := "![image](data:image/png;base64," + base64.StdEncoding.EncodeToString(payload) + ")"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := common.DecodeJson(r.Body, &request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var usage map[string]int
		switch request.Model {
		case "nai-md-zerousage":
			usage = map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
		case "nai-md-lencount":
			usage = map[string]int{"prompt_tokens": 0, "completion_tokens": len(content), "total_tokens": len(content)}
		case "nai-md-usage":
			usage = map[string]int{"prompt_tokens": 12, "completion_tokens": 1, "total_tokens": 13}
		}
		if !request.Stream {
			response := map[string]any{"id": "chatcmpl-x", "object": "chat.completion", "created": 1, "model": request.Model,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}}}
			if usage != nil {
				response["usage"] = usage
			}
			body, _ := common.Marshal(response)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
		events := []map[string]any{
			{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}}}},
			{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}}}},
			{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
		}
		if usage != nil {
			events = append(events, map[string]any{"choices": []any{}, "usage": usage})
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range events {
			event["id"], event["object"], event["created"], event["model"] = "chatcmpl-x", "chat.completion.chunk", 1, request.Model
			body, _ := common.Marshal(event)
			_, _ = w.Write([]byte("data: " + string(body) + "\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(server.Close)

	user := model.User{Username: "forwarder-tester", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, db.Create(&user).Error)
	channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Key: "sk-test", Name: "nai-forwarder", Status: common.ChannelStatusEnabled,
		Group: "default", Models: strings.Join(models, ","), BaseURL: common.GetPointer(server.URL)}
	require.NoError(t, db.Create(channel).Error)

	// What a relay reserves for the test request ("hi").
	estimateContext, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(estimateContext, constant.ContextKeyOriginalModel, models[0])
	promptEstimate, err := service.CountRequestToken(estimateContext, buildTestRequest(models[0], "", channel, false).GetTokenCountMeta(),
		&relaycommon.RelayInfo{RelayFormat: relaytypes.RelayFormatOpenAI})
	require.NoError(t, err)
	require.Positive(t, promptEstimate)

	for _, tc := range []struct {
		model          string
		stream         bool
		wantPrompt     int
		wantCompletion int
	}{
		// No usage, or only zeros: was "0 / 206,049".
		{model: "nai-md-nousage", wantPrompt: promptEstimate, wantCompletion: service.InlineImageCompletionTokens},
		{model: "nai-md-nousage", stream: true, wantPrompt: promptEstimate, wantCompletion: service.InlineImageCompletionTokens},
		{model: "nai-md-zerousage", wantPrompt: promptEstimate, wantCompletion: service.InlineImageCompletionTokens},
		{model: "nai-md-zerousage", stream: true, wantPrompt: promptEstimate, wantCompletion: service.InlineImageCompletionTokens},
		// Upstream's own completion count is kept; its missing prompt was "0".
		{model: "nai-md-lencount", wantPrompt: promptEstimate, wantCompletion: len(content)},
		{model: "nai-md-lencount", stream: true, wantPrompt: promptEstimate, wantCompletion: len(content)},
		// Complete upstream usage is kept as it is.
		{model: "nai-md-usage", wantPrompt: 12, wantCompletion: 1},
		{model: "nai-md-usage", stream: true, wantPrompt: 12, wantCompletion: 1},
	} {
		t.Run(fmt.Sprintf("%s stream=%v", tc.model, tc.stream), func(t *testing.T) {
			result := testChannel(context.Background(), channel, user.Id, tc.model, "", tc.stream)

			require.NoError(t, result.localErr)
			var log model.Log
			require.NoError(t, db.Order("id desc").First(&log).Error)
			assert.Equal(t, tc.model, log.ModelName)
			assert.Equal(t, tc.stream, log.IsStream)
			assert.Equal(t, tc.wantPrompt, log.PromptTokens)
			assert.Equal(t, tc.wantCompletion, log.CompletionTokens)
		})
	}
}

// channelTestUpstreamRequest is what a fake upstream received from a channel
// test: the auth, content and accept headers it was sent, and its body.
type channelTestUpstreamRequest struct {
	Method string
	Path   string
	Query  string
	Header map[string]string
	Body   string
}

// newChannelTestUpstream starts a fake upstream that answers every request
// with status, contentType and reply, and reports each request it received.
func newChannelTestUpstream(t *testing.T, status int, contentType, reply string) (string, chan channelTestUpstreamRequest) {
	t.Helper()
	requests := make(chan channelTestUpstreamRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		header := map[string]string{}
		for _, name := range []string{"Accept", "Anthropic-Version", "Authorization", "Content-Type", "X-Api-Key", "X-Goog-Api-Key"} {
			if value := r.Header.Get(name); value != "" {
				header[name] = value
			}
		}
		requests <- channelTestUpstreamRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: header, Body: string(body)}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(server.Close)
	return server.URL, requests
}

// setupChannelTestGolden prepares what a channel test reads: the database
// with the consume log, a user in group default with group ratio 1, model
// ratio 2.5 and completion ratio 4 for the golden models, consume logs on and
// the quota_data export off. It captures the server log (SysLog) and the error log
// (SysError).
func setupChannelTestGolden(t *testing.T) (db *gorm.DB, user model.User, serverLog, errorLog *bytes.Buffer) {
	t.Helper()
	db = setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	require.NoError(t, i18n.Init())
	originalRatios, originalCompletionRatios := ratio_setting.ModelRatio2JSONString(), ratio_setting.CompletionRatio2JSONString()
	originalGroupRatios := ratio_setting.GroupRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"golden-chat":2.5,"golden-responses":2.5,"golden-messages":2.5,"golden-gemini":2.5}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"golden-chat":4,"golden-responses":4,"golden-messages":4,"golden-gemini":4}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))
	originalLogConsume, originalDataExport := common.LogConsumeEnabled, common.DataExportEnabled
	originalCountToken, originalTimeout := constant.CountToken, constant.StreamingTimeout
	common.LogConsumeEnabled, common.DataExportEnabled = true, false
	constant.CountToken, constant.StreamingTimeout = true, 30

	serverLog, errorLog = &bytes.Buffer{}, &bytes.Buffer{}
	common.LogWriterMu.Lock()
	previousWriter, previousErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = serverLog, errorLog
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter, gin.DefaultErrorWriter = previousWriter, previousErrorWriter
		common.LogWriterMu.Unlock()
		common.LogConsumeEnabled, common.DataExportEnabled = originalLogConsume, originalDataExport
		constant.CountToken, constant.StreamingTimeout = originalCountToken, originalTimeout
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(originalRatios))
		require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(originalCompletionRatios))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalGroupRatios))
	})

	user = model.User{Username: "golden-tester", Status: common.UserStatusEnabled, Group: "default"}
	require.NoError(t, db.Create(&user).Error)
	return db, user, serverLog, errorLog
}

// TestTestChannelGolden pins what a channel test sends and records for each
// protocol, with and without a stream: the upstream request, the consume log
// row and its other field (timings aside), and the two server log lines. A
// refactoring of testChannel must leave every value unchanged.
func TestTestChannelGolden(t *testing.T) {
	db, user, serverLog, errorLog := setupChannelTestGolden(t)

	const (
		chatReply      = `{"id":"chatcmpl-golden","object":"chat.completion","created":1,"model":"golden-chat","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
		chatChunks     = "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n" + "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
		chatUsageChunk = "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n"
		chatDone       = "data: [DONE]\n\n"

		responsesReply  = `{"id":"resp_golden","object":"response","created_at":1,"status":"completed","model":"golden-responses","output":[{"type":"message","id":"msg_golden","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}`
		responsesStream = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_golden\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"golden-responses\",\"output\":[]}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_golden\",\"output_index\":0,\"content_index\":0,\"delta\":\"hello\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":" + responsesReply + "}\n\n"

		messagesReply = `{"id":"msg_golden","type":"message","role":"assistant","model":"golden-messages","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":7,"output_tokens":3}}`
		messagesStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_golden\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"golden-messages\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
		messagesDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":3}}\n\n"
		messagesStop  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

		geminiReply = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":10},"modelVersion":"golden-gemini"}`

		chatBody         = `{"model":"golden-chat","messages":[{"role":"user","content":"hi"}],"stream":false,"max_tokens":16}`
		chatStreamBody   = `{"model":"golden-chat","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":16}`
		mappedBody       = `{"model":"golden-chat-upstream","messages":[{"role":"user","content":"hi"}],"stream":false,"max_tokens":16}`
		mappedStreamBody = `{"model":"golden-chat-upstream","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":16}`
		geminiBody       = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":3000}}`
		mapping          = `{"golden-chat":"golden-chat-upstream"}`
	)
	bearer := map[string]string{"Authorization": "Bearer sk-golden", "Content-Type": "application/json"}
	bearerStream := map[string]string{"Accept": "text/event-stream", "Authorization": "Bearer sk-golden", "Content-Type": "application/json"}
	anthropic := map[string]string{"Anthropic-Version": "2023-06-01", "Content-Type": "application/json", "X-Api-Key": "sk-golden"}
	anthropicStream := map[string]string{"Accept": "text/event-stream", "Anthropic-Version": "2023-06-01", "Content-Type": "application/json", "X-Api-Key": "sk-golden"}
	gemini := map[string]string{"Content-Type": "application/json", "X-Goog-Api-Key": "sk-golden"}
	geminiStream := map[string]string{"Accept": "text/event-stream", "Content-Type": "application/json", "X-Goog-Api-Key": "sk-golden"}
	// A mapped upstream answers with its own model name.
	mappedReply := strings.ReplaceAll(chatReply, `"model":"golden-chat"`, `"model":"golden-chat-upstream"`)
	mappedChunks := strings.ReplaceAll(chatChunks, `"model":"golden-chat"`, `"model":"golden-chat-upstream"`)
	mappedUsageChunk := strings.ReplaceAll(chatUsageChunk, `"model":"golden-chat"`, `"model":"golden-chat-upstream"`)
	mappedResponseModel := map[string]any{"requested_model": "golden-chat", "returned_model": "golden-chat-upstream", "upstream_model": "golden-chat-upstream"}
	streamDone := map[string]any{"end_reason": "done", "response_status": "completed", "status": "ok"}
	streamEOF := map[string]any{"end_reason": "eof", "response_status": "completed", "status": "ok"}

	for _, tc := range []struct {
		name          string
		channelType   int
		endpoint      string
		model         string
		modelMapping  string
		stream        bool
		reply         string
		wantRequest   channelTestUpstreamRequest
		upstreamModel string // the model of the "testing channel" line
		wantBody      string // the client-format body new-api wrote, as logged
		conversion    string // other.request_conversion
		requestPath   string // other.request_path
		wantOther     map[string]any
	}{
		{
			name: "auto chat", channelType: constant.ChannelTypeOpenAI, model: "golden-chat", reply: chatReply,
			wantRequest:   channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Header: bearer, Body: chatBody},
			upstreamModel: "golden-chat", wantBody: chatReply,
			conversion: "OpenAI Compatible", requestPath: "/v1/chat/completions",
		},
		{
			// new-api drops the usage chunk the client did not ask for.
			name: "auto chat stream", channelType: constant.ChannelTypeOpenAI, model: "golden-chat", stream: true, reply: chatChunks + chatUsageChunk + chatDone,
			wantRequest:   channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Header: bearerStream, Body: chatStreamBody},
			upstreamModel: "golden-chat", wantBody: chatChunks + chatDone,
			conversion: "OpenAI Compatible", requestPath: "/v1/chat/completions", wantOther: map[string]any{"stream_status": streamDone},
		},
		{
			// The upstream and the "testing channel" line get the mapped
			// model, the client body keeps the upstream's, and the consume log
			// and billing keep the channel test's model.
			name: "openai with model mapping", channelType: constant.ChannelTypeOpenAI, endpoint: "openai", model: "golden-chat", modelMapping: mapping, reply: mappedReply,
			wantRequest:   channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Header: bearer, Body: mappedBody},
			upstreamModel: "golden-chat-upstream", wantBody: mappedReply,
			conversion: "OpenAI Compatible", requestPath: "/v1/chat/completions",
			wantOther: map[string]any{"is_model_mapped": true, "upstream_model_name": "golden-chat-upstream", "response_model": mappedResponseModel},
		},
		{
			name: "openai with model mapping stream", channelType: constant.ChannelTypeOpenAI, endpoint: "openai", model: "golden-chat", modelMapping: mapping,
			stream: true, reply: mappedChunks + mappedUsageChunk + chatDone,
			wantRequest:   channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Header: bearerStream, Body: mappedStreamBody},
			upstreamModel: "golden-chat-upstream", wantBody: mappedChunks + chatDone,
			conversion: "OpenAI Compatible", requestPath: "/v1/chat/completions",
			wantOther: map[string]any{"is_model_mapped": true, "upstream_model_name": "golden-chat-upstream", "response_model": mappedResponseModel, "stream_status": streamDone},
		},
		{
			name: "openai-response", channelType: constant.ChannelTypeOpenAI, endpoint: "openai-response", model: "golden-responses", reply: responsesReply,
			wantRequest: channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/responses", Header: bearer,
				Body: `{"model":"golden-responses","input":[{"role":"user","content":"hi"}],"stream":false}`},
			upstreamModel: "golden-responses", wantBody: responsesReply,
			conversion: "OpenAI Responses", requestPath: "/v1/responses",
		},
		{
			name: "openai-response stream", channelType: constant.ChannelTypeOpenAI, endpoint: "openai-response", model: "golden-responses", stream: true, reply: responsesStream,
			wantRequest: channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/responses", Header: bearerStream,
				Body: `{"model":"golden-responses","input":[{"role":"user","content":"hi"}],"stream":true}`},
			upstreamModel: "golden-responses", wantBody: responsesStream,
			conversion: "OpenAI Responses", requestPath: "/v1/responses", wantOther: map[string]any{"stream_status": streamDone},
		},
		{
			name: "anthropic", channelType: constant.ChannelTypeAnthropic, endpoint: "anthropic", model: "golden-messages", reply: messagesReply,
			wantRequest: channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/messages", Header: anthropic,
				Body: `{"model":"golden-messages","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"stream":false}`},
			upstreamModel: "golden-messages", wantBody: messagesReply,
			conversion: "Claude Messages", requestPath: "/v1/messages", wantOther: map[string]any{"claude": true},
		},
		{
			// new-api adds the input tokens of message_start to message_delta.
			name: "anthropic stream", channelType: constant.ChannelTypeAnthropic, endpoint: "anthropic", model: "golden-messages", stream: true,
			reply: messagesStart + messagesDelta + messagesStop,
			wantRequest: channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1/messages", Header: anthropicStream,
				Body: `{"model":"golden-messages","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"stream":true}`},
			upstreamModel: "golden-messages",
			wantBody:      messagesStart + strings.Replace(messagesDelta, `{"output_tokens":3}`, `{"output_tokens":3,"input_tokens":7}`, 1) + messagesStop,
			conversion:    "Claude Messages", requestPath: "/v1/messages", wantOther: map[string]any{"claude": true, "stream_status": streamEOF},
		},
		{
			// other.request_path keeps the literal {model} of the default
			// Gemini endpoint; the upstream gets the model.
			name: "gemini", channelType: constant.ChannelTypeGemini, endpoint: "gemini", model: "golden-gemini", reply: geminiReply,
			wantRequest:   channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1beta/models/golden-gemini:generateContent", Header: gemini, Body: geminiBody},
			upstreamModel: "golden-gemini", wantBody: geminiReply,
			conversion: "Google Gemini", requestPath: "/v1beta/models/{model}:generateContent",
		},
		{
			name: "gemini stream", channelType: constant.ChannelTypeGemini, endpoint: "gemini", model: "golden-gemini", stream: true, reply: "data: " + geminiReply + "\n\n",
			wantRequest: channelTestUpstreamRequest{Method: http.MethodPost, Path: "/v1beta/models/golden-gemini:streamGenerateContent", Query: "alt=sse",
				Header: geminiStream, Body: geminiBody},
			upstreamModel: "golden-gemini", wantBody: "data: " + geminiReply + "\n\n",
			conversion: "Google Gemini", requestPath: "/v1beta/models/{model}:streamGenerateContent", wantOther: map[string]any{"stream_status": streamEOF},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverLog.Reset()
			errorLog.Reset()
			contentType := "application/json"
			if tc.stream {
				contentType = "text/event-stream"
			}
			baseURL, requests := newChannelTestUpstream(t, http.StatusOK, contentType, tc.reply)
			channel := &model.Channel{Type: tc.channelType, Key: "sk-golden", Name: "golden", Status: common.ChannelStatusEnabled,
				Group: "default", Models: tc.model, BaseURL: common.GetPointer(baseURL)}
			if tc.modelMapping != "" {
				channel.ModelMapping = common.GetPointer(tc.modelMapping)
			}
			require.NoError(t, db.Create(channel).Error)

			result := testChannel(context.Background(), channel, user.Id, tc.model, tc.endpoint, tc.stream)

			require.NoError(t, result.localErr)
			assert.Nil(t, result.newAPIError)
			require.NotNil(t, result.context)

			require.Len(t, requests, 1, "one upstream request")
			sent := <-requests
			assert.JSONEq(t, tc.wantRequest.Body, sent.Body)
			sent.Body = tc.wantRequest.Body
			assert.Equal(t, tc.wantRequest, sent)

			var row model.Log
			require.NoError(t, db.Order("id desc").First(&row).Error)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(row.Other, &other))
			assert.NotEmpty(t, row.RequestId)
			row.Id, row.CreatedAt, row.UseTime, row.RequestId, row.Other = 0, 0, 0, "", ""
			// Quota: (7 + 3 × 4) × 2.5 = 47.5, rounded half away from zero.
			assert.Equal(t, model.Log{UserId: user.Id, Type: model.LogTypeConsume, Content: "Model test", Username: "golden-tester",
				TokenName: "Model test", ModelName: tc.model, Quota: 48, PromptTokens: 7, CompletionTokens: 3,
				IsStream: tc.stream, ChannelId: channel.Id, Group: "default"}, row)

			// Timings: frt is -1000 ms without a stream (no first response) and
			// the time of the first upstream line with one; the elapsed time of
			// the request policy event varies.
			frt, ok := other["frt"].(float64)
			require.True(t, ok, "other.frt")
			if tc.stream {
				assert.GreaterOrEqual(t, frt, 0.0)
			} else {
				assert.Equal(t, -1000.0, frt)
			}
			delete(other, "frt")
			adminInfo, ok := other["admin_info"].(map[string]any)
			require.True(t, ok, "other.admin_info")
			policyEvents, ok := adminInfo["request_policy"].([]any)
			require.True(t, ok, "other.admin_info.request_policy")
			for _, event := range policyEvents {
				fields, ok := event.(map[string]any)
				require.True(t, ok, "request policy event")
				assert.GreaterOrEqual(t, fields["elapsed_ms"], 0.0)
				delete(fields, "elapsed_ms")
			}
			wantOther := map[string]any{
				"admin_info": map[string]any{
					"request_policy": []any{map[string]any{"attempt": 0.0, "channel_id": float64(channel.Id),
						"decision": map[string]any{"action": "success", "reason": "request_completed", "source": "upstream"}}},
					"use_channel": nil,
				},
				"cache_ratio": 1.0, "cache_tokens": 0.0, "completion_ratio": 4.0, "content_parts": []any{map[string]any{"key": "Model test"}},
				"group_ratio": 1.0, "model_price": -1.0, "model_ratio": 2.5, "user_group_ratio": -1.0,
				"request_conversion": []any{tc.conversion}, "request_path": tc.requestPath, "is_channel_test": true,
			}
			maps.Copy(wantOther, tc.wantOther)
			assert.Equal(t, wantOther, other)

			logged := serverLog.String()
			assert.Contains(t, logged, fmt.Sprintf("testing channel %d with model %s , info RelayInfo{", channel.Id, tc.upstreamModel))
			assert.Contains(t, logged, fmt.Sprintf("testing channel #%d, response: \n%s \n", channel.Id, tc.wantBody))
			assert.NotContains(t, logged, "sk-golden")
			assert.Empty(t, errorLog.String())
		})
	}
}

// TestTestChannelFailures pins how a channel test fails: what it returns, what
// it sent upstream, that it records no consume log, and what it logs.
func TestTestChannelFailures(t *testing.T) {
	db, user, serverLog, errorLog := setupChannelTestGolden(t)

	const (
		badRequest = `{"error":{"message":"golden bad request","type":"invalid_request_error","code":"golden_invalid"}}`
		chatReply  = `{"id":"chatcmpl-golden","object":"chat.completion","created":1,"model":"golden-chat","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	)
	for _, tc := range []struct {
		name         string
		channelType  int
		channelInfo  model.ChannelInfo
		model        string
		userID       int // 0 means the golden user
		status       int
		reply        string
		wantRequests int
		unsupported  bool
		wantErr      string
		wantCode     relaytypes.ErrorCode
		wantStatus   int
		wantErrorLog string // %d is the channel id
	}{
		{
			// The upstream's status, error code and body reach the result.
			name: "upstream 400 with a JSON error", channelType: constant.ChannelTypeOpenAI, model: "golden-chat",
			status: http.StatusBadRequest, reply: badRequest, wantRequests: 1,
			wantErr:  "bad response status code 400, message: golden bad request, body: " + badRequest,
			wantCode: "golden_invalid", wantStatus: http.StatusBadRequest,
			wantErrorLog: "channel test bad response: channel_id=%d name=golden type=1 model=golden-chat endpoint_type= status=400 " +
				"err=bad response status code 400, message: golden bad request, body: " + badRequest,
		},
		{
			name: "200 with an error member", channelType: constant.ChannelTypeOpenAI, model: "golden-chat",
			status: http.StatusOK, reply: `{"error":{"message":"golden failure"}}`, wantRequests: 1,
			wantErr: "upstream error: golden failure", wantCode: relaytypes.ErrorCodeBadResponseBody, wantStatus: http.StatusInternalServerError,
		},
		{
			name: "unpriced model", channelType: constant.ChannelTypeOpenAI, model: "golden-unpriced",
			status: http.StatusOK, reply: chatReply,
			wantErr: "golden-unpriced", wantCode: relaytypes.ErrorCodeModelPriceError, wantStatus: http.StatusBadRequest,
		},
		{
			name: "unsupported channel type", channelType: constant.ChannelTypeSunoAPI, model: "golden-chat",
			status: http.StatusOK, reply: chatReply, unsupported: true,
			wantErr: "SunoAPI channel test is not supported",
		},
		{
			// The test user's lookup fails before the channel is selected.
			name: "unknown user", channelType: constant.ChannelTypeOpenAI, model: "golden-chat", userID: user.Id + 1000,
			status: http.StatusOK, reply: chatReply, wantRequests: 0,
			wantErr: "record not found",
		},
		{
			// Selecting the channel fails: the error is both results.
			name: "every key of a multi-key channel disabled", channelType: constant.ChannelTypeOpenAI, model: "golden-chat",
			channelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling,
				MultiKeyStatusList: map[int]int{0: common.ChannelStatusAutoDisabled, 1: common.ChannelStatusManuallyDisabled}},
			status: http.StatusOK, reply: chatReply, wantRequests: 0,
			wantErr: "no enabled keys", wantCode: relaytypes.ErrorCodeChannelNoAvailableKey, wantStatus: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverLog.Reset()
			errorLog.Reset()
			baseURL, requests := newChannelTestUpstream(t, tc.status, "application/json", tc.reply)
			channel := &model.Channel{Type: tc.channelType, Key: "sk-golden", Name: "golden", Status: common.ChannelStatusEnabled,
				Group: "default", Models: tc.model, BaseURL: common.GetPointer(baseURL), ChannelInfo: tc.channelInfo}
			if tc.channelInfo.IsMultiKey {
				channel.Key = "sk-golden-first\nsk-golden-second"
			}
			require.NoError(t, db.Create(channel).Error)
			var logsBefore int64
			require.NoError(t, db.Model(&model.Log{}).Count(&logsBefore).Error)
			userID := tc.userID
			if userID == 0 {
				userID = user.Id
			}

			result := testChannel(context.Background(), channel, userID, tc.model, "", false)

			require.ErrorContains(t, result.localErr, tc.wantErr)
			assert.Equal(t, tc.unsupported, result.unsupported)
			assert.Len(t, requests, tc.wantRequests)
			if tc.wantCode == "" {
				assert.Nil(t, result.newAPIError)
			} else {
				require.NotNil(t, result.newAPIError)
				assert.Equal(t, tc.wantCode, result.newAPIError.GetErrorCode())
				assert.Equal(t, tc.wantStatus, result.newAPIError.StatusCode)
			}
			if tc.channelInfo.IsMultiKey {
				assert.Same(t, result.newAPIError, result.localErr, "the selection error is both results")
			}
			var logsAfter int64
			require.NoError(t, db.Model(&model.Log{}).Count(&logsAfter).Error)
			assert.Equal(t, logsBefore, logsAfter, "no consume log")

			assert.NotContains(t, serverLog.String(), "testing channel #")
			assert.NotContains(t, serverLog.String()+errorLog.String(), "sk-golden")
			if tc.wantErrorLog == "" {
				assert.Empty(t, errorLog.String())
				return
			}
			assert.Contains(t, errorLog.String(), fmt.Sprintf(tc.wantErrorLog, channel.Id))
		})
	}
}

// TestChannelProbeExecutor sends fingerprint probes through a channel right
// after a channel test on the same fake upstream. The upstream receives the
// probe's own request, the probe's consume log row is the test's plus
// other.fingerprint_probe, its answer is parsed as every executor parses one,
// it writes none of the channel test's log lines and leaves the channel as it
// was, and neither the channel's key nor the probe's or answer's text reaches
// the logs (nor the key the answer). A failed probe records no consume log.
func TestChannelProbeExecutor(t *testing.T) {
	db, user, serverLog, errorLog := setupChannelTestGolden(t)
	// A probe runs as the first root user.
	require.NoError(t, db.Model(&user).Update("role", common.RoleRootUser).Error)
	originalAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = originalAutoDisable })

	const (
		key      = "sk-probe-golden-key"
		marker   = "probe-marker-5b1e"
		question = "probe-question-3f7a"

		chatReply      = `{"id":"chatcmpl-golden","object":"chat.completion","created":1,"model":"golden-chat","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
		chatChunks     = "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n" + "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
		chatUsageChunk = "data: {\"id\":\"chatcmpl-golden\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"golden-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3,\"total_tokens\":10}}\n\n"

		responsesReply = `{"id":"resp_golden","object":"response","created_at":1,"status":"completed","model":"golden-responses","output":[{"type":"message","id":"msg_golden","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}`

		messagesReply = `{"id":"msg_golden","type":"message","role":"assistant","model":"golden-messages","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":7,"output_tokens":3}}`
		messagesStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_golden\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"golden-messages\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":3}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

		geminiReply = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":10},"modelVersion":"golden-gemini"}`
	)
	responsesStream := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_golden\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"golden-responses\",\"output\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_golden\",\"output_index\":0,\"content_index\":0,\"delta\":\"hello\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":" + responsesReply + "}\n\n"

	// The fake upstream answers every request with the current reply and
	// headers that are kept (one echoing the key) and one that is not, and
	// keeps the path and body of the last request. A reply with
	// declaredLength announces more bytes than it sends, then the connection
	// closes.
	type upstreamReply struct {
		status         int
		contentType    string
		body           string
		declaredLength int
	}
	var reply atomic.Pointer[upstreamReply]
	var requests atomic.Int32
	var lastRequest atomic.Pointer[string]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		received := r.URL.Path + " " + string(body)
		lastRequest.Store(&received)
		current := reply.Load()
		w.Header().Set("Content-Type", current.contentType)
		w.Header().Set("X-Request-Id", "req-golden")
		w.Header().Set("Via", "1.1 "+key)
		w.Header().Set("X-Upstream-Account", "acct-golden")
		if current.declaredLength > 0 {
			w.Header().Set("Content-Length", strconv.Itoa(current.declaredLength))
		}
		w.WriteHeader(current.status)
		_, _ = w.Write([]byte(current.body))
	}))
	t.Cleanup(server.Close)
	newChannel := func(t *testing.T, channelType int, modelName string) *model.Channel {
		t.Helper()
		autoBan := 1
		channel := &model.Channel{Type: channelType, Key: key, Name: "golden-probe", Status: common.ChannelStatusEnabled,
			Group: "default", Models: modelName, BaseURL: common.GetPointer(server.URL), AutoBan: &autoBan}
		require.NoError(t, db.Create(channel).Error)
		return channel
	}
	// A channel test sends "hi" with 16 max tokens; a probe sends text with 17.
	probeRequest := func(protocol fingerprint.Protocol, modelName, text string, stream bool) fingerprint.ProbeRequest {
		return fingerprint.ProbeRequest{Protocol: protocol, Model: modelName, MaxTokens: 17, Stream: stream,
			Messages: []fingerprint.ProbeMessage{{Role: fingerprint.RoleUser, Content: text}}}
	}
	countLogs := func(t *testing.T) int64 {
		t.Helper()
		var count int64
		require.NoError(t, db.Model(&model.Log{}).Count(&count).Error)
		return count
	}
	// lastLog is the newest consume log row without its identity and timings,
	// and its other field.
	lastLog := func(t *testing.T) (model.Log, map[string]any) {
		t.Helper()
		var row model.Log
		require.NoError(t, db.Order("id desc").First(&row).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(row.Other, &other))
		delete(other, "frt")
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok, "other.admin_info")
		policyEvents, ok := adminInfo["request_policy"].([]any)
		require.True(t, ok, "other.admin_info.request_policy")
		for _, event := range policyEvents {
			fields, ok := event.(map[string]any)
			require.True(t, ok, "request policy event")
			delete(fields, "elapsed_ms")
		}
		row.Id, row.CreatedAt, row.UseTime, row.RequestId, row.Other = 0, 0, 0, "", ""
		return row, other
	}
	seven, three, zero := 7, 3, 0
	reported := fingerprint.ProbeUsage{Input: &seven, Output: &three}
	// new-api's Gemini answer states the cached and thinking tokens.
	reportedGemini := fingerprint.ProbeUsage{Input: &seven, Output: &three, Cached: &zero, Reasoning: &zero}
	keptHeaders := map[string]string{"via": "1.1 ***", "x-request-id": "req-golden"}
	// What the upstream receives from a probe besides its text: the model and
	// the probe's max tokens in the protocol's field.
	sentByProtocol := map[fingerprint.Protocol][]string{
		fingerprint.ProtocolOpenAIChat:      {"/v1/chat/completions ", `"model":"golden-chat"`, `"max_completion_tokens":17`},
		fingerprint.ProtocolOpenAIResponses: {"/v1/responses ", `"model":"golden-responses"`, `"max_output_tokens":17`},
		fingerprint.ProtocolAnthropic:       {"/v1/messages ", `"model":"golden-messages"`, `"max_tokens":17`},
		fingerprint.ProtocolGemini:          {"/v1beta/models/golden-gemini:", `"maxOutputTokens":17`},
	}

	for _, tc := range []struct {
		name        string
		channelType int
		endpoint    string // of the channel test
		protocol    fingerprint.Protocol
		model       string
		stream      bool
		reply       string
		wantUsage   fingerprint.ProbeUsage
		wantZeroed  bool
		probeOther  map[string]any // where the probe's other differs from the test's, besides fingerprint_probe
	}{
		{name: "chat", channelType: constant.ChannelTypeOpenAI, endpoint: "openai", protocol: fingerprint.ProtocolOpenAIChat,
			model: "golden-chat", reply: chatReply, wantUsage: reported},
		{name: "chat stream", channelType: constant.ChannelTypeOpenAI, endpoint: "openai", protocol: fingerprint.ProtocolOpenAIChat,
			model: "golden-chat", stream: true, reply: chatChunks + chatUsageChunk + "data: [DONE]\n\n", wantUsage: reported},
		{name: "responses", channelType: constant.ChannelTypeOpenAI, endpoint: "openai-response", protocol: fingerprint.ProtocolOpenAIResponses,
			model: "golden-responses", reply: responsesReply, wantUsage: reported},
		{name: "responses stream", channelType: constant.ChannelTypeOpenAI, endpoint: "openai-response", protocol: fingerprint.ProtocolOpenAIResponses,
			model: "golden-responses", stream: true, reply: responsesStream, wantUsage: reported},
		{name: "anthropic", channelType: constant.ChannelTypeAnthropic, endpoint: "anthropic", protocol: fingerprint.ProtocolAnthropic,
			model: "golden-messages", reply: messagesReply, wantUsage: reported},
		{name: "anthropic stream", channelType: constant.ChannelTypeAnthropic, endpoint: "anthropic", protocol: fingerprint.ProtocolAnthropic,
			model: "golden-messages", stream: true, reply: messagesStart, wantUsage: reported},
		{
			// new-api answers 0/0 when the upstream omits usage: missing, not zero.
			name: "anthropic 0/0 usage", channelType: constant.ChannelTypeAnthropic, endpoint: "anthropic", protocol: fingerprint.ProtocolAnthropic,
			model: "golden-messages", reply: strings.Replace(messagesReply, `"input_tokens":7,"output_tokens":3`, `"input_tokens":0,"output_tokens":0`, 1),
			wantZeroed: true,
		},
		{
			// The test's request path keeps the literal {model} of the
			// default Gemini endpoint.
			name: "gemini", channelType: constant.ChannelTypeGemini, endpoint: "gemini", protocol: fingerprint.ProtocolGemini,
			model: "golden-gemini", reply: geminiReply, wantUsage: reportedGemini,
			probeOther: map[string]any{"request_path": "/v1beta/models/golden-gemini:generateContent"},
		},
		{
			name: "gemini stream", channelType: constant.ChannelTypeGemini, endpoint: "gemini", protocol: fingerprint.ProtocolGemini,
			model: "golden-gemini", stream: true, reply: "data: " + geminiReply + "\n\n", wantUsage: reportedGemini,
			probeOther: map[string]any{"request_path": "/v1beta/models/golden-gemini:streamGenerateContent"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The answer is the marker, which the channel test logs.
			contentType := "application/json"
			if tc.stream {
				contentType = "text/event-stream"
			}
			reply.Store(&upstreamReply{status: http.StatusOK, contentType: contentType, body: strings.ReplaceAll(tc.reply, "hello", marker)})
			channel := newChannel(t, tc.channelType, tc.model)
			require.NoError(t, testChannel(context.Background(), channel, user.Id, tc.model, tc.endpoint, tc.stream).localErr)
			testRow, testOther := lastLog(t)
			serverLog.Reset()
			errorLog.Reset()
			before := requests.Load()

			executor, err := newChannelProbeExecutor(channel.Id)
			require.NoError(t, err)
			out, err := executor.Do(context.Background(), probeRequest(tc.protocol, tc.model, question, tc.stream))

			require.NoError(t, err)
			assert.Equal(t, before+1, requests.Load(), "one upstream request")
			sent := *lastRequest.Load()
			for _, want := range append(sentByProtocol[tc.protocol], question) {
				assert.Contains(t, sent, want, "the probe's own request")
			}
			assert.Equal(t, http.StatusOK, out.Status)
			assert.True(t, out.RequestSent)
			assert.Nil(t, out.Error)
			assert.Equal(t, marker, out.Text)
			assert.Equal(t, fingerprint.FinishStop, out.FinishReason)
			assert.Equal(t, tc.wantUsage, out.Usage)
			assert.Equal(t, tc.wantZeroed, out.UsageZeroed)
			assert.Equal(t, keptHeaders, out.Headers)
			assert.Positive(t, out.Latency)
			if tc.stream {
				assert.Positive(t, out.TTFT)
				assert.LessOrEqual(t, out.TTFT, out.Latency)
			} else {
				assert.Zero(t, out.TTFT)
			}
			assert.NotContains(t, string(out.Body), key)

			probeRow, probeOther := lastLog(t)
			assert.Equal(t, testRow, probeRow, "the probe's log row is the test's")
			wantOther := maps.Clone(testOther)
			wantOther["fingerprint_probe"] = true
			maps.Copy(wantOther, tc.probeOther)
			assert.Equal(t, wantOther, probeOther)

			// The shared pipeline's lines (the consume log record, the end of
			// a stream) carry neither text nor key; the channel test's own
			// lines are left out.
			logged := serverLog.String() + errorLog.String()
			assert.NotContains(t, logged, "testing channel")
			assert.NotContains(t, logged, marker)
			assert.NotContains(t, logged, question)
			assert.NotContains(t, logged, key)
			assert.Empty(t, errorLog.String())
		})
	}

	t.Run("upstream error", func(t *testing.T) {
		// The upstream echoes the key and the probe's text: the answer keeps
		// the text and drops the key, nothing is logged, and the channel is
		// neither disabled nor timed although auto-ban is on.
		reply.Store(&upstreamReply{status: http.StatusUnauthorized, contentType: "application/json",
			body: `{"error":{"message":"Incorrect API key provided: ` + key + ` for ` + marker + `","type":"invalid_request_error","code":"invalid_api_key"}}`})
		channel := newChannel(t, constant.ChannelTypeOpenAI, "golden-chat")
		var logsBefore int64
		require.NoError(t, db.Model(&model.Log{}).Count(&logsBefore).Error)
		serverLog.Reset()
		errorLog.Reset()

		executor, err := newChannelProbeExecutor(channel.Id)
		require.NoError(t, err)
		out, err := executor.Do(context.Background(), probeRequest(fingerprint.ProtocolOpenAIChat, "golden-chat", marker, false))

		require.NoError(t, err, "an upstream answer is not a Go error")
		assert.Equal(t, http.StatusUnauthorized, out.Status)
		assert.True(t, out.RequestSent)
		assert.Equal(t, &fingerprint.UpstreamError{Status: http.StatusUnauthorized, Type: "invalid_request_error", Code: "invalid_api_key",
			Message: "Incorrect API key provided: *** for " + marker}, out.Error)
		assert.Equal(t, keptHeaders, out.Headers)
		assert.NotContains(t, string(out.Body), key)
		assert.Contains(t, string(out.Body), marker)
		var logsAfter int64
		require.NoError(t, db.Model(&model.Log{}).Count(&logsAfter).Error)
		assert.Equal(t, logsBefore, logsAfter, "no consume log")
		assert.Empty(t, serverLog.String()+errorLog.String(), "the probe logs nothing")
		// No channel test caller ran: neither the response time nor the
		// status changed.
		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
		assert.Zero(t, stored.ResponseTime)
	})

	t.Run("failed answers record nothing", func(t *testing.T) {
		// A probe whose answer is unusable returns an error, still reports
		// that the request was sent, and records no consume log, as a channel
		// test records none.
		// Without a type, new-api's relay passes the error member on as an
		// answer; the channel test's check rejects it.
		upstreamError := `{"error":{"message":"` + key + ` ` + marker + `"}}`
		for _, tc := range []struct {
			name          string
			reply         upstreamReply
			stream        bool
			wantErr       error // matched with errors.Is; nil: any error
			wantStatus    int
			wantTruncated bool
		}{
			{name: "error member in a 200 answer", reply: upstreamReply{status: http.StatusOK, contentType: "application/json", body: upstreamError},
				wantErr: fingerprint.ErrIncompleteResponse, wantStatus: http.StatusOK},
			{name: "local failure after the request was written", reply: upstreamReply{status: http.StatusOK, contentType: "application/json", body: "not json"}},
			{name: "upstream error over the size limit", reply: upstreamReply{status: http.StatusBadGateway, contentType: "application/json",
				body: `{"error":{"message":"` + strings.Repeat("x", fingerprint.MaxResponseBody) + `"}}`},
				wantErr: fingerprint.ErrResponseTooLarge, wantStatus: http.StatusBadGateway, wantTruncated: true},
			{name: "upstream error cut short", reply: upstreamReply{status: http.StatusBadGateway, contentType: "application/json",
				body: upstreamError[:len(upstreamError)/2], declaredLength: len(upstreamError)},
				wantErr: io.ErrUnexpectedEOF, wantStatus: http.StatusBadGateway},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reply.Store(&tc.reply)
				channel := newChannel(t, constant.ChannelTypeOpenAI, "golden-chat")
				logsBefore := countLogs(t)
				serverLog.Reset()
				errorLog.Reset()

				executor, err := newChannelProbeExecutor(channel.Id)
				require.NoError(t, err)
				out, err := executor.Do(context.Background(), probeRequest(fingerprint.ProtocolOpenAIChat, "golden-chat", question, tc.stream))

				require.Error(t, err)
				if tc.wantErr != nil {
					assert.ErrorIs(t, err, tc.wantErr)
				}
				assert.NotContains(t, err.Error(), key)
				assert.Equal(t, tc.wantStatus, out.Status)
				assert.True(t, out.RequestSent)
				assert.Equal(t, tc.wantTruncated, out.Truncated)
				if out.Error != nil {
					assert.NotContains(t, out.Error.Message, key)
				}
				assert.NotContains(t, string(out.Body), key)
				assert.Equal(t, logsBefore, countLogs(t), "no consume log")
				logged := serverLog.String() + errorLog.String()
				assert.NotContains(t, logged, key)
				assert.NotContains(t, logged, marker)
				assert.NotContains(t, logged, question)
			})
		}
	})

	t.Run("panic in the relay", func(t *testing.T) {
		// A panic is recovered; its value, which can carry probe text, is not
		// logged, only its type and the stack.
		channel := newChannel(t, constant.ChannelTypeOpenAI, "golden-chat")
		serverLog.Reset()
		errorLog.Reset()
		executor := &channelProbeExecutor{channelID: channel.Id, exchange: func(*gin.Context, *model.Channel, relaytypes.RelayFormat,
			dto.Request, string, bool) (channelExchange, testResult) {
			panic("adaptor bug near " + marker)
		}}

		out, err := executor.Do(context.Background(), probeRequest(fingerprint.ProtocolOpenAIChat, "golden-chat", marker, false))

		require.EqualError(t, err, "fingerprint: channel probe failed")
		assert.Equal(t, fingerprint.ProbeResponse{}, out)
		logged := errorLog.String()
		assert.Equal(t, 1, strings.Count(logged, fmt.Sprintf("fingerprint channel probe of channel #%d recovered from a panic (string)\n", channel.Id)))
		assert.Contains(t, logged, "runtime/debug.Stack", "the stack")
		assert.NotContains(t, serverLog.String()+logged, marker)
	})

	t.Run("channels a probe refuses", func(t *testing.T) {
		before := requests.Load()
		_, err := newChannelProbeExecutor(0)
		assert.EqualError(t, err, "Channel 0 cannot be probed")
		for _, channelType := range []int{constant.ChannelTypeSunoAPI, constant.ChannelTypeNovelAI} {
			executor, err := newChannelProbeExecutor(newChannel(t, channelType, "golden-chat").Id)
			require.NoError(t, err)
			_, err = executor.Do(context.Background(), probeRequest(fingerprint.ProtocolOpenAIChat, "golden-chat", "hi", false))
			assert.ErrorContains(t, err, "cannot be probed", "channel type %d", channelType)
		}
		executor, err := newChannelProbeExecutor(999999)
		require.NoError(t, err)
		_, err = executor.Do(context.Background(), probeRequest(fingerprint.ProtocolOpenAIChat, "golden-chat", "hi", false))
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		assert.Equal(t, before, requests.Load(), "nothing sent")
	})
}

func TestChannelModerationProbe(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	var requests atomic.Int32
	var lastAuthorization, lastProbeHeader atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		lastAuthorization.Store(r.Header.Get("Authorization"))
		lastProbeHeader.Store(r.Header.Get("X-Probe"))
		if r.URL.Path != "/v1/moderations" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") == "Bearer sk-probe-revoked" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: sk-probe-revoked","type":"invalid_request_error","code":"invalid_api_key"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"modr-1","model":"omni-moderation-2024-09-26","results":[{"flagged":false,"categories":{"sexual":false},"category_scores":{"sexual":0.001},"category_applied_input_types":{"sexual":["text"]}}]}`))
	}))
	t.Cleanup(server.Close)

	newChannel := func(t *testing.T, channel model.Channel) *model.Channel {
		t.Helper()
		if channel.Type == 0 {
			channel.Type = constant.ChannelTypeOpenAI
		}
		channel.Name = t.Name()
		channel.BaseURL = common.GetPointer(server.URL)
		channel.Status = common.ChannelStatusEnabled
		require.NoError(t, db.Create(&channel).Error)
		return &channel
	}
	probe := func(t *testing.T, id string) (bool, string, relayProbeAnswer) {
		t.Helper()
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Params = gin.Params{{Key: "id", Value: id}}
		ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/"+id+"/moderation_test", nil)
		TestChannelModeration(ctx)
		var response struct {
			Success bool             `json:"success"`
			Message string           `json:"message"`
			Data    relayProbeAnswer `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
		assert.NotContains(t, recorder.Body.String(), "sk-probe")
		assert.NotContains(t, recorder.Body.String(), server.URL)
		return response.Success, response.Message, response.Data
	}

	t.Run("ok", func(t *testing.T) {
		channel := newChannel(t, model.Channel{Key: "sk-probe-ok", HeaderOverride: common.GetPointer(`{"X-Probe":"{api_key}-h"}`)})
		success, _, answer := probe(t, strconv.Itoa(channel.Id))
		require.True(t, success)
		assert.True(t, answer.OK)
		assert.Equal(t, http.StatusOK, answer.Status)
		assert.Equal(t, "omni-moderation-2024-09-26", answer.Model)
		assert.False(t, answer.Flagged)
		assert.Empty(t, answer.ErrorClass)
		assert.GreaterOrEqual(t, answer.LatencyMs, int64(0))
		assert.Equal(t, "Bearer sk-probe-ok", lastAuthorization.Load())
		assert.Equal(t, "sk-probe-ok-h", lastProbeHeader.Load())
	})
	t.Run("revoked key is masked", func(t *testing.T) {
		channel := newChannel(t, model.Channel{Key: "sk-probe-revoked"})
		success, _, answer := probe(t, strconv.Itoa(channel.Id))
		require.True(t, success)
		assert.False(t, answer.OK)
		assert.Equal(t, http.StatusUnauthorized, answer.Status)
		assert.Equal(t, relaycommon.ModerationErrorClassHTTP401, answer.ErrorClass)
		assert.Equal(t, "Incorrect API key provided: ***", answer.ErrorMessage)
	})
	t.Run("multi-key uses the first enabled key without polling", func(t *testing.T) {
		channel := newChannel(t, model.Channel{Key: "sk-probe-disabled\nsk-probe-second\nsk-probe-third", ChannelInfo: model.ChannelInfo{
			IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModePolling,
			MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled}, MultiKeyPollingIndex: 2,
		}})
		success, _, answer := probe(t, strconv.Itoa(channel.Id))
		require.True(t, success)
		assert.True(t, answer.OK)
		assert.Equal(t, "Bearer sk-probe-second", lastAuthorization.Load())
		stored, err := model.GetChannelById(channel.Id, true)
		require.NoError(t, err)
		assert.Equal(t, 2, stored.ChannelInfo.MultiKeyPollingIndex)
	})
	t.Run("invalid proxy sends nothing", func(t *testing.T) {
		channel := newChannel(t, model.Channel{Key: "sk-probe-ok", Setting: common.GetPointer(`{"proxy":"ftp://proxy.example"}`)})
		before := requests.Load()
		success, _, answer := probe(t, strconv.Itoa(channel.Id))
		require.True(t, success)
		assert.Equal(t, relaycommon.ModerationErrorClassNetwork, answer.ErrorClass)
		assert.Zero(t, answer.Status)
		assert.Equal(t, before, requests.Load())
	})
	for _, channelType := range []int{constant.ChannelTypeAzure, constant.ChannelTypeAnthropic} {
		t.Run(fmt.Sprintf("type %d", channelType), func(t *testing.T) {
			channel := newChannel(t, model.Channel{Type: channelType, Key: "sk-probe-ok"})
			success, message, _ := probe(t, strconv.Itoa(channel.Id))
			assert.False(t, success)
			assert.Equal(t, "Content moderation is only available on OpenAI channels", message)
		})
	}
	t.Run("no enabled key", func(t *testing.T) {
		channel := newChannel(t, model.Channel{Key: "sk-probe-off", ChannelInfo: model.ChannelInfo{
			IsMultiKey: true, MultiKeySize: 1, MultiKeyStatusList: map[int]int{0: common.ChannelStatusAutoDisabled},
		}})
		success, message, _ := probe(t, strconv.Itoa(channel.Id))
		assert.False(t, success)
		assert.Equal(t, "The channel has no enabled key", message)
	})
	for id, want := range map[string]string{"x": "Invalid channel ID", "0": "Invalid channel ID", "999999": "Channel does not exist"} {
		t.Run("id "+id, func(t *testing.T) {
			success, message, _ := probe(t, id)
			assert.False(t, success)
			assert.Equal(t, want, message)
		})
	}

	var rows int64
	require.NoError(t, db.Model(&model.Log{}).Count(&rows).Error)
	assert.Zero(t, rows)
}

// relayProbeAnswer is the data of the moderation probe's answer, as the web
// reads it.
type relayProbeAnswer struct {
	OK           bool   `json:"ok"`
	Status       int    `json:"status"`
	LatencyMs    int64  `json:"latency_ms"`
	Model        string `json:"model"`
	Flagged      bool   `json:"flagged"`
	ErrorClass   string `json:"error_class"`
	ErrorMessage string `json:"error_message"`
}

// newProbeUpstream starts a fake upstream that answers every request with
// status and reply, and counts the requests.
func newProbeUpstream(t *testing.T, status int, reply string) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(server.Close)
	return server.URL, &hits
}

// setupPerfProbeTest prepares what a probe reads besides channels: the
// channel test fixture, the perf_metrics table, prices for the given models,
// automatic channel disabling on, and an empty cooldown with a clock the test
// moves.
//
// The groups the tests record in are their own: perf samples stay in this
// process's memory, which the model square tests read later.
func setupPerfProbeTest(t *testing.T, models ...string) (db *gorm.DB, user model.User, clock *time.Time) {
	t.Helper()
	db, user, _, _ = setupChannelTestGolden(t)
	require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
	ratios := map[string]float64{"golden-chat": 2.5, "golden-responses": 2.5, "golden-messages": 2.5, "golden-gemini": 2.5}
	for _, name := range models {
		ratios[name] = 1
	}
	encoded, err := common.Marshal(ratios)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(string(encoded)))
	originalAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	// A probe tests channels in parallel, and the fixture's log buffers take
	// one writer at a time.
	common.LogWriterMu.Lock()
	serverLog, errorLog := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = io.Discard, io.Discard
	common.LogWriterMu.Unlock()
	start := time.Now()
	clock = &start
	previousNow := perfProbeNow
	perfProbeNow = func() time.Time { return *clock }
	perfProbeMu.Lock()
	clear(perfProbeFinished)
	perfProbeMu.Unlock()
	previousClearLater := channelTestClearLater
	resetChannelTestClears := func() {
		channelTestClearMu.Lock()
		channelTestClearedAt, channelTestClearPending = time.Time{}, false
		scheduledChannelTestClears = nil
		channelTestClearMu.Unlock()
	}
	resetChannelTestClears()
	channelTestClearLater = func(wait time.Duration, run func()) {
		scheduledChannelTestClears = append(scheduledChannelTestClears, scheduledClear{wait: wait, run: run})
	}
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter, gin.DefaultErrorWriter = serverLog, errorLog
		common.LogWriterMu.Unlock()
		common.AutomaticDisableChannelEnabled = originalAutoDisable
		perfProbeNow = previousNow
		perfProbeMu.Lock()
		clear(perfProbeFinished)
		perfProbeMu.Unlock()
		channelTestClearLater = previousClearLater
		resetChannelTestClears()
	})
	return db, user, clock
}

// scheduledClear is a summary cache clear a channel-page test put off.
type scheduledClear struct {
	wait time.Duration
	run  func()
}

// scheduledChannelTestClears are the clears put off since setupPerfProbeTest,
// in order; they run when the test runs them.
var scheduledChannelTestClears []scheduledClear

// addProbeChannel stores an enabled OpenAI channel on baseURL with the given
// priority (nil leaves it unset) and an ability for modelName in each group;
// disabledGroups get a disabled ability.
func addProbeChannel(t *testing.T, db *gorm.DB, name, baseURL, modelName string, priority *int64, groups []string, disabledGroups ...string) *model.Channel {
	t.Helper()
	channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Key: "sk-probe", Name: name, Status: common.ChannelStatusEnabled,
		Group: "default", Models: modelName, BaseURL: common.GetPointer(baseURL), Priority: priority}
	require.NoError(t, db.Create(channel).Error)
	for _, group := range groups {
		require.NoError(t, db.Create(&model.Ability{Group: group, Model: modelName, ChannelId: channel.Id, Enabled: true, Priority: priority}).Error)
	}
	for _, group := range disabledGroups {
		require.NoError(t, db.Create(&model.Ability{Group: group, Model: modelName, ChannelId: channel.Id, Enabled: false, Priority: priority}).Error)
	}
	return channel
}

type perfProbeAnswer struct {
	Success    bool          `json:"success"`
	Message    string        `json:"message"`
	MessageKey string        `json:"message_key"`
	Data       perfProbeData `json:"data"`
	status     int
	retryAfter string
}

// probePerfModel calls the probe handler as userID with body.
func probePerfModel(t *testing.T, userID int, body string) perfProbeAnswer {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", userID)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/perf-metrics/probe", strings.NewReader(body))
	ProbePerfMetricsModel(ctx)
	var answer perfProbeAnswer
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer), recorder.Body.String())
	answer.status, answer.retryAfter = recorder.Code, recorder.Header().Get("Retry-After")
	return answer
}

// perfGroupRates is the success rate of each group with samples of
// modelName, as the model square's detail reads it.
func perfGroupRates(t *testing.T, modelName string) map[string]float64 {
	t.Helper()
	// Two hours, so samples of the hour that just ended still count.
	result, err := perfmetrics.Query(perfmetrics.QueryParams{Model: modelName, Hours: 2})
	require.NoError(t, err)
	rates := map[string]float64{}
	for _, group := range result.Groups {
		rates[group.Group] = group.SuccessRate
	}
	return rates
}

// TestProbePerfMetricsModel: the one-click check tests the enabled channels
// with an enabled ability for the model, by priority and then id, at most
// perfProbeMaxChannels; it records upstream successes and failures once per
// enabled group (an upstream's rejection of the request as a success), and no
// test that failed before sending; it leaves channel status and response time alone, bills and logs
// like a channel test, clears the summary cache, and refuses another check of
// the model for perfProbeCooldown.
func TestProbePerfMetricsModel(t *testing.T) {
	db, user, clock := setupPerfProbeTest(t, "probe-mix", "probe-many", "probe-none", "probe-mapped")
	const chatReply = `{"id":"chatcmpl-probe","object":"chat.completion","created":1,"model":"probe-mix","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	okURL, okHits := newProbeUpstream(t, http.StatusOK, chatReply)
	deniedURL, deniedHits := newProbeUpstream(t, http.StatusUnauthorized, `{"error":{"message":"invalid api key","type":"invalid_request_error","code":"invalid_api_key"}}`)
	rejectURL, _ := newProbeUpstream(t, http.StatusBadRequest, `{"error":{"message":"golden bad request","type":"invalid_request_error","code":"golden_invalid"}}`)

	t.Run("invalid requests", func(t *testing.T) {
		for _, body := range []string{"", "not json", `{"model":""}`, `{"model":"` + strings.Repeat("模", perfProbeModelRunes+1) + `"}`} {
			answer := probePerfModel(t, user.Id, body)
			assert.Equal(t, http.StatusBadRequest, answer.status, body)
			assert.Equal(t, "Invalid parameters", answer.MessageKey, body)
		}
		answer := probePerfModel(t, user.Id, `{"model":"`+strings.Repeat("模", perfProbeModelRunes)+`"}`)
		assert.Equal(t, http.StatusOK, answer.status)
		assert.Equal(t, "No enabled channel serves this model", answer.MessageKey)
	})

	t.Run("no enabled channel", func(t *testing.T) {
		disabled := addProbeChannel(t, db, "disabled", okURL, "probe-none", nil, []string{"probe-default"})
		require.NoError(t, db.Model(disabled).Update("status", common.ChannelStatusAutoDisabled).Error)
		addProbeChannel(t, db, "ability-off", okURL, "probe-none", nil, nil, "probe-default")
		answer := probePerfModel(t, user.Id, `{"model":"probe-none"}`)
		assert.Equal(t, http.StatusOK, answer.status)
		assert.False(t, answer.Success)
		assert.Equal(t, "No enabled channel serves this model", answer.MessageKey)
		assert.Zero(t, okHits.Load())
	})

	t.Run("tests, records and refuses a repeat", func(t *testing.T) {
		high, mid := int64(10), int64(5)
		unsupported := addProbeChannel(t, db, "suno", okURL, "probe-mix", &high, []string{"probe-default"})
		require.NoError(t, db.Model(unsupported).Update("type", constant.ChannelTypeSunoAPI).Error)
		healthy := addProbeChannel(t, db, "healthy", okURL, "probe-mix", &mid, []string{"probe-default", "probe-vip"}, "probe-svip")
		denied := addProbeChannel(t, db, "denied", deniedURL, "probe-mix", &mid, []string{"probe-default"})
		rejecting := addProbeChannel(t, db, "rejecting", rejectURL, "probe-mix", nil, []string{"probe-default"})
		disabled := addProbeChannel(t, db, "disabled", okURL, "probe-mix", &high, []string{"probe-default"})
		require.NoError(t, db.Model(disabled).Update("status", common.ChannelStatusAutoDisabled).Error)
		addProbeChannel(t, db, "ability-off", okURL, "probe-mix", &high, nil, "probe-default")

		// A summary kept from before the check.
		before, err := perfmetrics.QuerySummaryAllCached(6, nil, "probe-mix")
		require.NoError(t, err)
		require.NotContains(t, before.RecentSuccessSeries, "probe-mix")
		var logsBefore int64
		require.NoError(t, db.Model(&model.Log{}).Count(&logsBefore).Error)

		answer := probePerfModel(t, user.Id, `{"model":"probe-mix"}`)

		require.Equal(t, http.StatusOK, answer.status)
		require.True(t, answer.Success, answer.Message)
		assert.Equal(t, "probe-mix", answer.Data.Model)
		assert.Zero(t, answer.Data.SkippedChannels)
		require.Len(t, answer.Data.Results, 4)
		results := answer.Data.Results
		assert.Equal(t, []int{unsupported.Id, healthy.Id, denied.Id, rejecting.Id},
			[]int{results[0].ChannelID, results[1].ChannelID, results[2].ChannelID, results[3].ChannelID})
		assert.Equal(t, perfProbeResult{ChannelID: unsupported.Id, ChannelName: "suno", LatencyMs: results[0].LatencyMs,
			Message: "SunoAPI channel test is not supported"}, results[0])
		assert.Equal(t, perfProbeResult{ChannelID: healthy.Id, ChannelName: "healthy", Success: true, LatencyMs: results[1].LatencyMs, Recorded: true, CountsAsSuccess: true}, results[1])
		assert.False(t, results[2].Success)
		assert.True(t, results[2].Recorded, "an upstream credential failure is a sample")
		assert.False(t, results[2].CountsAsSuccess)
		assert.Contains(t, results[2].Message, "invalid api key")
		// The test itself still reports the upstream's 400 as failed.
		assert.False(t, results[3].Success)
		assert.True(t, results[3].Recorded, "an upstream's rejection of the request is a successful call")
		assert.True(t, results[3].CountsAsSuccess, "the result says how the status counts it")
		assert.Contains(t, results[3].Message, "golden bad request")
		assert.Equal(t, int64(1), deniedHits.Load())

		// One sample per enabled group of each recorded channel.
		rates := perfGroupRates(t, "probe-mix")
		assert.Len(t, rates, 2)
		assert.InDelta(t, 66.67, rates["probe-default"], 0.01, "the credential failure among three")
		assert.Equal(t, 100.0, rates["probe-vip"])
		after, err := perfmetrics.QuerySummaryAllCached(6, nil, "probe-mix")
		require.NoError(t, err)
		require.Contains(t, after.RecentSuccessSeries, "probe-mix", "the summary kept before the check was dropped")
		// Taken over all its bars: the samples may fall in two buckets.
		summaries := lo.KeyBy(after.Models, func(m perfmetrics.ModelSummary) string { return m.ModelName })
		assert.Equal(t, 75.0, summaries["probe-mix"].SuccessRate)

		// Channels keep their status and response time; the success is
		// billed and logged as a channel test.
		for _, channel := range []*model.Channel{unsupported, healthy, denied, rejecting} {
			stored, err := model.GetChannelById(channel.Id, true)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, stored.Status, channel.Name)
			assert.Zero(t, stored.ResponseTime, channel.Name)
		}
		var logsAfter int64
		require.NoError(t, db.Model(&model.Log{}).Count(&logsAfter).Error)
		assert.Equal(t, logsBefore+1, logsAfter)
		var row model.Log
		require.NoError(t, db.Order("id desc").First(&row).Error)
		assert.Equal(t, "Model test", row.TokenName)
		assert.Equal(t, healthy.Id, row.ChannelId)

		// A repeat within the cooldown is refused, then allowed.
		hits := okHits.Load()
		refused := probePerfModel(t, user.Id, `{"model":"probe-mix"}`)
		assert.Equal(t, http.StatusTooManyRequests, refused.status)
		assert.Equal(t, "10", refused.retryAfter)
		assert.Equal(t, "This model was just checked. Try again in a few seconds", refused.MessageKey)
		*clock = clock.Add(perfProbeCooldown - 500*time.Millisecond)
		refused = probePerfModel(t, user.Id, `{"model":"probe-mix"}`)
		assert.Equal(t, http.StatusTooManyRequests, refused.status)
		assert.Equal(t, "1", refused.retryAfter)
		assert.Equal(t, hits, okHits.Load())
		*clock = clock.Add(500 * time.Millisecond)
		again := probePerfModel(t, user.Id, `{"model":"probe-mix"}`)
		assert.Equal(t, http.StatusOK, again.status)
		assert.Equal(t, hits+1, okHits.Load())
	})

	t.Run("classifies an upstream answer after the channel's status code mapping, as the relay does", func(t *testing.T) {
		badRequestURL, _ := newProbeUpstream(t, http.StatusBadRequest, `{"error":{"message":"golden bad request","type":"golden_error","code":"golden_invalid"}}`)
		outageURL, _ := newProbeUpstream(t, http.StatusInternalServerError, `{"error":{"message":"golden outage","type":"golden_error","code":"golden_outage"}}`)
		high, low := int64(2), int64(1)
		retried := addProbeChannel(t, db, "400-as-503", badRequestURL, "probe-mapped", &high, []string{"probe-default"})
		require.NoError(t, db.Model(retried).Update("status_code_mapping", `{"400":"503"}`).Error)
		hidden := addProbeChannel(t, db, "500-as-400", outageURL, "probe-mapped", &low, []string{"probe-default"})
		require.NoError(t, db.Model(hidden).Update("status_code_mapping", `{"500":"400"}`).Error)

		answer := probePerfModel(t, user.Id, `{"model":"probe-mapped"}`)

		require.Equal(t, http.StatusOK, answer.status)
		require.Len(t, answer.Data.Results, 2)
		assert.Equal(t, retried.Id, answer.Data.Results[0].ChannelID)
		assert.True(t, answer.Data.Results[0].Recorded, "a 400 the channel maps to 503 is a failure")
		assert.False(t, answer.Data.Results[0].CountsAsSuccess)
		assert.Equal(t, hidden.Id, answer.Data.Results[1].ChannelID)
		assert.True(t, answer.Data.Results[1].Recorded, "a 500 the channel maps to 400 is a rejection, a successful call")
		assert.True(t, answer.Data.Results[1].CountsAsSuccess)
		assert.Equal(t, map[string]float64{"probe-default": 50}, perfGroupRates(t, "probe-mapped"))
	})

	t.Run("tests at most ten channels and shares a probe under way", func(t *testing.T) {
		var channels []*model.Channel
		for i := range perfProbeMaxChannels + 2 {
			priority := int64(i)
			channels = append(channels, addProbeChannel(t, db, fmt.Sprintf("many-%02d", i), okURL, "probe-many", &priority, []string{"probe-default"}))
		}
		hits := okHits.Load()
		answers := make([]perfProbeAnswer, 2)
		var calls sync.WaitGroup
		for i := range answers {
			calls.Go(func() { answers[i] = probePerfModel(t, user.Id, `{"model":"probe-many"}`) })
		}
		calls.Wait()

		assert.Equal(t, hits+perfProbeMaxChannels, okHits.Load(), "one probe ran")
		for _, answer := range answers {
			if answer.status == http.StatusTooManyRequests {
				// It came after the probe had ended.
				assert.Equal(t, "This model was just checked. Try again in a few seconds", answer.MessageKey)
				continue
			}
			require.Equal(t, http.StatusOK, answer.status)
			assert.Equal(t, 2, answer.Data.SkippedChannels)
			require.Len(t, answer.Data.Results, perfProbeMaxChannels)
			for i, result := range answer.Data.Results {
				assert.Equal(t, channels[len(channels)-1-i].Id, result.ChannelID)
				assert.True(t, result.Success)
				assert.True(t, result.Recorded)
			}
		}
		assert.Equal(t, map[string]float64{"probe-default": 100}, perfGroupRates(t, "probe-many"))
	})
}

// TestProbePerfMetricsModelLocalFailuresAndDeadline: a test that fails before
// sending its request (here an unpriced model) is reported and not
// recorded, and a test still running at the deadline is reported as timed out
// and not recorded.
func TestProbePerfMetricsModelLocalFailuresAndDeadline(t *testing.T) {
	db, user, _ := setupPerfProbeTest(t, "probe-slow")
	okURL, okHits := newProbeUpstream(t, http.StatusOK, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	addProbeChannel(t, db, "unpriced", okURL, "probe-unpriced", nil, []string{"probe-default"})

	answer := probePerfModel(t, user.Id, `{"model":"probe-unpriced"}`)
	require.Equal(t, http.StatusOK, answer.status)
	require.Len(t, answer.Data.Results, 1)
	assert.False(t, answer.Data.Results[0].Success)
	assert.False(t, answer.Data.Results[0].Recorded)
	assert.Contains(t, answer.Data.Results[0].Message, "probe-unpriced")
	assert.Zero(t, okHits.Load())
	assert.Empty(t, perfGroupRates(t, "probe-unpriced"))

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	previousTimeout := perfProbeTimeout
	perfProbeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { perfProbeTimeout = previousTimeout })
	stuck := addProbeChannel(t, db, "stuck", slow.URL, "probe-slow", nil, []string{"probe-default"})

	answer = probePerfModel(t, user.Id, `{"model":"probe-slow"}`)
	require.Equal(t, http.StatusOK, answer.status)
	assert.Equal(t, []perfProbeResult{{ChannelID: stuck.Id, ChannelName: "stuck", Message: "Timed out", MessageKey: "Timed out"}}, answer.Data.Results)
	assert.Empty(t, perfGroupRates(t, "probe-slow"))
}

// TestProbePerfMetricsModelTestsByPriority: the probe starts its tests in
// channel order, perfProbeParallel at a time, so the channels with the
// highest priority are tested first and the ones a deadline leaves untested
// are the last.
func TestProbePerfMetricsModelTestsByPriority(t *testing.T) {
	db, user, _ := setupPerfProbeTest(t, "probe-order")
	const chatReply = `{"id":"chatcmpl-order","object":"chat.completion","created":1,"model":"probe-order","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	arrived := make(chan string, perfProbeMaxChannels)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		arrived <- r.Header.Get("Authorization")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chatReply))
	}))
	t.Cleanup(upstream.Close)
	const channelCount = 2 * perfProbeParallel
	for i := range channelCount {
		priority := int64(i)
		channel := addProbeChannel(t, db, fmt.Sprintf("order-%d", i), upstream.URL, "probe-order", &priority, []string{"probe-default"})
		require.NoError(t, db.Model(channel).Update("key", fmt.Sprintf("sk-order-%d", i)).Error)
	}
	// The keys of the channels with these priorities, as sent upstream.
	keysOf := func(priorities ...int) []string {
		keys := make([]string, 0, len(priorities))
		for _, priority := range priorities {
			keys = append(keys, fmt.Sprintf("Bearer sk-order-%d", priority))
		}
		return keys
	}
	nextArrivals := func(count int) []string {
		t.Helper()
		keys := make([]string, 0, count)
		for range count {
			select {
			case key := <-arrived:
				keys = append(keys, key)
			case <-time.After(10 * time.Second):
				require.FailNow(t, "the probe sent fewer tests than expected", "got %v", keys)
			}
		}
		return keys
	}

	answered := make(chan perfProbeAnswer, 1)
	go func() { answered <- probePerfModel(t, user.Id, `{"model":"probe-order"}`) }()

	assert.ElementsMatch(t, keysOf(5, 4, 3), nextArrivals(perfProbeParallel), "the highest priorities go first")
	close(release)
	assert.ElementsMatch(t, keysOf(2, 1, 0), nextArrivals(perfProbeParallel))
	answer := <-answered
	require.Equal(t, http.StatusOK, answer.status)
	require.Len(t, answer.Data.Results, channelCount)
	for _, result := range answer.Data.Results {
		assert.True(t, result.Success, result.ChannelName)
	}
}

// TestProbePerfMetricsModelAnswersWhileRecordingWaitsForTheDatabase: a test
// whose recording waits for a busy database delays neither the probe's
// answer at the deadline nor the report of its result; it reads as not
// recorded, and nothing is recorded once the probe has answered.
func TestProbePerfMetricsModelAnswersWhileRecordingWaitsForTheDatabase(t *testing.T) {
	db, user, _ := setupPerfProbeTest(t, "probe-busy-db")
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// The only database connection is taken by the upstream before it
	// answers, so the test's recording waits for it.
	sqlDB.SetMaxOpenConns(1)
	held := make(chan *gorm.DB, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		held <- db.Begin()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key","type":"invalid_request_error","code":"invalid_api_key"}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := addProbeChannel(t, db, "busy-db", upstream.URL, "probe-busy-db", nil, []string{"probe-default"})
	previousTimeout := perfProbeTimeout
	perfProbeTimeout = time.Second
	t.Cleanup(func() { perfProbeTimeout = previousTimeout })

	answered := make(chan perfProbeAnswer, 1)
	go func() { answered <- probePerfModel(t, user.Id, `{"model":"probe-busy-db"}`) }()
	var tx *gorm.DB
	select {
	case tx = <-held:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the probe sent no test")
	}
	var answer perfProbeAnswer
	select {
	case answer = <-answered:
	case <-time.After(10 * time.Second):
		tx.Rollback()
		require.FailNow(t, "the probe did not answer while a recording waited for the database")
	}
	require.NoError(t, tx.Rollback().Error)

	require.Equal(t, http.StatusOK, answer.status)
	require.Len(t, answer.Data.Results, 1)
	result := answer.Data.Results[0]
	assert.Equal(t, channel.Id, result.ChannelID)
	assert.False(t, result.Success)
	assert.Contains(t, result.Message, "invalid api key")
	assert.False(t, result.Recorded)
	assert.Empty(t, perfGroupRates(t, "probe-busy-db"))
}

// TestChannelTestsFeedTheModelStatus: the channel page's test and the
// scheduled test record their result in the model square's status when the
// channel is enabled, and only then; the page's test clears this node's
// summary cache.
func TestChannelTestsFeedTheModelStatus(t *testing.T) {
	db, user, clock := setupPerfProbeTest(t, "feed-manual", "feed-manual-off", "feed-health", "feed-health-off", "feed-burst", "feed-burst-other", "feed-later")
	const chatReply = `{"id":"chatcmpl-feed","object":"chat.completion","created":1,"model":"feed","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`
	okURL, _ := newProbeUpstream(t, http.StatusOK, chatReply)
	testOnPage := func(channel *model.Channel, modelName string) {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Set("id", user.Id)
		ctx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(channel.Id)}}
		ctx.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/channel/test/%d?model=%s", channel.Id, modelName), nil)
		TestChannel(ctx)
		assert.Contains(t, recorder.Body.String(), `"success":true`)
	}

	manual := addProbeChannel(t, db, "manual", okURL, "feed-manual", nil, []string{"feed-default", "feed-vip"})
	before, err := perfmetrics.QuerySummaryAllCached(6, nil, "feed-manual")
	require.NoError(t, err)
	require.NotContains(t, before.RecentSuccessSeries, "feed-manual")
	testOnPage(manual, "feed-manual")
	assert.Equal(t, map[string]float64{"feed-default": 100, "feed-vip": 100}, perfGroupRates(t, "feed-manual"))
	after, err := perfmetrics.QuerySummaryAllCached(6, nil, "feed-manual")
	require.NoError(t, err)
	assert.Contains(t, after.RecentSuccessSeries, "feed-manual", "the summary kept before the test was dropped")

	// Tests within channelTestClearInterval of that clear (the page's batch
	// test) leave the cache to one clear when the interval ends.
	summaryOf := func(names ...string) perfmetrics.SummaryAllResult {
		t.Helper()
		summary, err := perfmetrics.QuerySummaryAllCached(6, nil, names...)
		require.NoError(t, err)
		return summary
	}
	burst := addProbeChannel(t, db, "burst", okURL, "feed-burst", nil, []string{"feed-default"})
	burstOther := addProbeChannel(t, db, "burst-other", okURL, "feed-burst-other", nil, []string{"feed-default"})
	cached := summaryOf("feed-burst", "feed-burst-other")
	require.Empty(t, cached.RecentSuccessSeries)
	*clock = clock.Add(time.Second)
	testOnPage(burst, "feed-burst")
	testOnPage(burstOther, "feed-burst-other")
	assert.Equal(t, cached, summaryOf("feed-burst", "feed-burst-other"), "still answered from the cache")
	require.Len(t, scheduledChannelTestClears, 1, "one clear for both tests")
	assert.Equal(t, channelTestClearInterval-time.Second, scheduledChannelTestClears[0].wait)
	scheduledChannelTestClears[0].run()
	shown := summaryOf("feed-burst", "feed-burst-other")
	assert.Contains(t, shown.RecentSuccessSeries, "feed-burst")
	assert.Contains(t, shown.RecentSuccessSeries, "feed-burst-other")
	// Once the interval has passed, a test clears at once again.
	later := addProbeChannel(t, db, "later", okURL, "feed-later", nil, []string{"feed-default"})
	require.Empty(t, summaryOf("feed-later").RecentSuccessSeries)
	*clock = clock.Add(channelTestClearInterval)
	testOnPage(later, "feed-later")
	assert.Contains(t, summaryOf("feed-later").RecentSuccessSeries, "feed-later")
	assert.Len(t, scheduledChannelTestClears, 1)

	manualOff := addProbeChannel(t, db, "manual-off", okURL, "feed-manual-off", nil, []string{"feed-default"})
	require.NoError(t, db.Model(manualOff).Update("status", common.ChannelStatusAutoDisabled).Error)
	manualOff.Status = common.ChannelStatusAutoDisabled
	testOnPage(manualOff, "feed-manual-off")
	assert.Empty(t, perfGroupRates(t, "feed-manual-off"))

	health := addProbeChannel(t, db, "health", okURL, "feed-health", nil, []string{"feed-default"})
	summary := testChannelForHealthCheck(context.Background(), health, user.Id, true, 1_000_000)
	assert.Equal(t, channelTestSummary{Tested: 1, Succeeded: 1}, summary)
	assert.Equal(t, map[string]float64{"feed-default": 100}, perfGroupRates(t, "feed-health"))

	healthOff := addProbeChannel(t, db, "health-off", okURL, "feed-health-off", nil, []string{"feed-default"})
	healthOff.Status = common.ChannelStatusAutoDisabled
	require.NoError(t, db.Model(healthOff).Update("status", common.ChannelStatusAutoDisabled).Error)
	testChannelForHealthCheck(context.Background(), healthOff, user.Id, true, 1_000_000)
	assert.Empty(t, perfGroupRates(t, "feed-health-off"))
}

func TestChannelTestSchedulesCarryIndependentStartTimes(t *testing.T) {
	settings := &operation_setting.MonitorSetting{
		AutoTestChannelEnabled: true, AutoTestChannelMinutes: 5,
		ChannelRecoveryMinutes: 2, ChannelTestMode: operation_setting.ChannelTestModeScheduledAll,
	}
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}
	// A legacy row has no payload or recorded start. After a long round
	// recovery is already due when its lease is released.
	latest := &model.SystemTask{CreatedAt: 1000, UpdatedAt: 1120}
	for _, step := range []struct {
		now, started int64
		want         []*model.Channel
	}{
		{1120, 1130, channels[1:2]},
		{1240, 0, nil}, // queued for ten seconds, so the next start is 1250
		{1250, 1250, channels[1:2]},
		{1300, 1300, channels[:1]},
		{1370, 1370, channels[1:2]},
		{1600, 1600, channels[:2]}, // coalesce overdue work, no catch-up loop
	} {
		payload, due := nextChannelTest(settings, latest, step.now)
		require.Equal(t, step.want != nil, due, "at %d", step.now)
		if !due {
			continue
		}
		assert.Equal(t, step.want, selectChannelsForAutomaticTest(channels, payload), "at %d", step.now)
		encoded, err := common.Marshal(payload)
		require.NoError(t, err)
		result, err := common.Marshal(channelTestSummary{StartedAt: step.started})
		require.NoError(t, err)
		latest = &model.SystemTask{CreatedAt: step.now, UpdatedAt: step.started + 30, Payload: string(encoded), Result: string(result)}
	}

	settings.ChannelTestMode = operation_setting.ChannelTestModePassiveRecovery
	passive, due := nextChannelTest(settings, nil, 2000)
	require.True(t, due)
	assert.Equal(t, channels[1:2], selectChannelsForAutomaticTest(channels, passive))
	settings.ChannelTestMode = operation_setting.ChannelTestModeAutoBanOnly
	filtered, due := nextChannelTest(settings, latest, 1720)
	require.True(t, due)
	assert.Empty(t, selectChannelsForAutomaticTest(channels, filtered))
}

func TestChannelMonitorOptionsAndLegacyRunner(t *testing.T) {
	t.Setenv("CHANNEL_TEST_ENABLED", "true")
	t.Setenv("CHANNEL_TEST_FREQUENCY", "10")
	current := config.GlobalConfig.Get("monitor_setting").(*operation_setting.MonitorSetting)
	previous, options := *current, common.OptionMap
	t.Cleanup(func() {
		*current, common.OptionMap = previous, options
	})
	*current = operation_setting.MonitorSetting{
		AutoTestChannelMinutes: 5, ChannelRecoveryMinutes: 2,
		ChannelTestMode: operation_setting.ChannelTestModeAutoBanOnly, ChannelTestConcurrency: 10,
	}
	common.OptionMap = map[string]string{"monitor_setting.auto_test_channel_minutes": "5"}
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("role", common.RoleRootUser)
	GetOptions(ctx)
	var response struct {
		Data    []model.Option                            `json:"data"`
		Monitor operation_setting.EffectiveMonitorSetting `json:"channel_monitor"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Contains(t, response.Data, model.Option{Key: "monitor_setting.auto_test_channel_minutes", Value: "5"})
	assert.True(t, response.Monitor.AutoTestChannelEnabled)
	assert.Equal(t, "CHANNEL_TEST_ENABLED", response.Monitor.EnabledBy)
	assert.Equal(t, "CHANNEL_TEST_FREQUENCY", response.Monitor.IntervalBy)
	assert.Equal(t, 10.0, response.Monitor.AutoTestChannelMinutes)
	assert.Equal(t, 2.0, response.Monitor.ChannelRecoveryMinutes)
	assert.Equal(t, "auto_ban_only", response.Monitor.ChannelTestMode)

	payload, due := (channelTestHandler{}).NextRun(&model.SystemTask{CreatedAt: 1000}, 1120)
	require.True(t, due)
	encoded, err := common.Marshal(payload)
	require.NoError(t, err)
	var legacy struct {
		Mode string `json:"mode"`
	}
	require.NoError(t, common.Unmarshal(encoded, &legacy))
	assert.Equal(t, "passive_recovery", legacy.Mode)
}

func TestChannelTestModelSelection(t *testing.T) {
	channel := &model.Channel{Models: "default-model,other-model"}
	assert.Equal(t, "default-model", resolveChannelTestModel(channel, ""))
	channel.TestModel = new(" configured-model ")
	assert.Equal(t, "configured-model", resolveChannelTestModel(channel, ""))
	assert.Equal(t, "manual", resolveChannelTestModel(channel, "manual"))
	assert.Equal(t, "gpt-4o-mini", resolveChannelTestModel(&model.Channel{}, ""))
}

func TestChannelRecoveryDatabaseMatrix(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env + " to run this database")
			}
			db := modelManagementDB(t, dialect.kind, os.Getenv(dialect.env))
			disable, enable := common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled
			t.Cleanup(func() {
				common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled = disable, enable
			})
			common.AutomaticDisableChannelEnabled, common.AutomaticEnableChannelEnabled = true, true
			channel := &model.Channel{Name: "probe", Type: 1, Status: common.ChannelStatusAutoDisabled, Models: "probe-a,probe-b", Group: "default", Key: "fixture-key"}
			require.NoError(t, channel.Insert())
			result := testResult{model: "mapped-a"}
			slow := applyChannelHealthCheck(channel, result, 49000, false, 20000)
			assert.Equal(t, 1, slow.Failed)
			assert.Equal(t, []channelRecoveryFailure{{
				ChannelID: channel.Id, Model: "mapped-a", Reason: "slow", ElapsedMS: 49000, ThresholdMS: 20000,
			}}, slow.RecoveryFailures)
			local := applyChannelHealthCheck(channel, testResult{localErr: fmt.Errorf("missing user")}, 1, false, 20000)
			assert.Equal(t, 1, local.Failed)
			assert.Zero(t, local.Succeeded)
			common.AutomaticEnableChannelEnabled = false
			off := applyChannelHealthCheck(channel, result, 1, false, 20000)
			require.Len(t, off.RecoveryFailures, 1)
			assert.Equal(t, "disabled", off.RecoveryFailures[0].Reason)
			common.AutomaticEnableChannelEnabled = true
			var current model.Channel
			require.NoError(t, db.First(&current, channel.Id).Error)
			assert.Equal(t, common.ChannelStatusAutoDisabled, current.Status)
			ok := applyChannelHealthCheck(channel, result, 20000, false, 20000)
			assert.Equal(t, 1, ok.Enabled)
			assert.Empty(t, ok.RecoveryFailures)
			require.NoError(t, db.First(&current, channel.Id).Error)
			assert.Equal(t, common.ChannelStatusEnabled, current.Status)
			// Simulate the operator disabling it while the last probe was in flight.
			require.NoError(t, db.Model(&current).Update("status", common.ChannelStatusManuallyDisabled).Error)
			stale := applyChannelHealthCheck(channel, result, 2000, false, 20000)
			assert.Zero(t, stale.Enabled)
			require.Len(t, stale.RecoveryFailures, 1)
			assert.Equal(t, "unchanged", stale.RecoveryFailures[0].Reason)
			require.NoError(t, db.First(&current, channel.Id).Error)
			assert.Equal(t, common.ChannelStatusManuallyDisabled, current.Status)
		})
	}
}

func TestChannelRecoveryTaskRecordsActualProbe(t *testing.T) {
	t.Setenv("TEST_CHANNEL_SQL_DSN", "")
	setupChannelCreateTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))
	fetch := system_setting.GetFetchSetting()
	previousFetch, previousRatios := *fetch, ratio_setting.ModelRatio2JSONString()
	t.Cleanup(func() {
		*fetch = previousFetch
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(previousRatios))
	})
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	service.InitHttpClient()
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"gpt-4o-mini":1,"probe":1}`))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model string `json:"model"`
		}
		assert.NoError(t, common.DecodeJson(r.Body, &request))
		assert.Equal(t, "gpt-4o-mini", request.Model)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(524)
		_, _ = w.Write([]byte(`{"error":{"message":"private upstream details"}}`))
	}))
	t.Cleanup(upstream.Close)
	channel := model.Channel{
		Name: "recovery", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusAutoDisabled,
		Key: "fixture-key", BaseURL: &upstream.URL, Group: "default", Models: "probe,other",
		ModelMapping: new(`{"probe":"gpt-4o-mini"}`),
	}
	require.NoError(t, channel.Insert())
	handler := channelTestHandler{}
	task, err := model.CreateSystemTask(handler.Type(), channelTestTaskPayload{Mode: operation_setting.ChannelTestModePassiveRecovery, Recover: true}, nil)
	require.NoError(t, err)
	claimed, ok, err := model.ClaimSystemTask(task.ID, task.Type, "worker", common.GetTimestamp()+60)
	require.NoError(t, err)
	require.True(t, ok)
	handler.Run(t.Context(), claimed, "worker")
	stored, err := model.GetSystemTaskByTaskID(task.TaskID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, model.SystemTaskStatusSucceeded, stored.Status, stored.Error)
	var result channelTestSummary
	require.NoError(t, common.UnmarshalJsonStr(stored.Result, &result))
	assert.NotZero(t, result.StartedAt)
	assert.Equal(t, 1, result.Failed)
	require.Len(t, result.RecoveryFailures, 1)
	failure := result.RecoveryFailures[0]
	assert.Equal(t, channel.Id, failure.ChannelID)
	assert.Equal(t, "gpt-4o-mini", failure.Model)
	assert.Equal(t, "upstream", failure.Reason)
	assert.Equal(t, 524, failure.StatusCode)
	assert.NotContains(t, stored.Result, "private upstream details")
	assert.NotContains(t, stored.Result, channel.Key)
}
