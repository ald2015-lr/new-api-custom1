package controller

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/geminifreekey"
	"github.com/QuantumNous/new-api/pkg/wsmanager"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupChannelCreateTest(t *testing.T) int {
	t.Helper()
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousMaster, previousCache, previousRedis, previousSQLite := common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled, common.SQLitePath
	model.WaitForChannelReloads()
	t.Cleanup(func() {
		model.WaitForChannelReloads()
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousType, previousLogType)
		common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled, common.SQLitePath = previousMaster, previousCache, previousRedis, previousSQLite
	})
	t.Setenv("SQL_DSN", os.Getenv("TEST_CHANNEL_SQL_DSN"))
	t.Setenv("LOG_SQL_DSN", "")
	common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled = false, false, false
	common.SQLitePath = filepath.Join(t.TempDir(), "channel.db")
	require.NoError(t, model.InitDB())
	database := model.DB
	sqlDB, err := database.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	model.LOG_DB = database
	common.SetLogDatabaseType(common.MainDatabaseType())
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}, &model.Log{}, &model.AuditLog{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	root := &model.User{Username: "channel-create-review-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled}
	require.NoError(t, database.Create(root).Error)
	t.Cleanup(func() { require.NoError(t, database.Unscoped().Delete(root).Error) })
	versionQuery := "SELECT VERSION()"
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, database.Raw(versionQuery).Scan(&version).Error)
	t.Logf("database=%s version=%s", common.MainDatabaseType(), version)
	return root.Id
}

func TestAddChannelReturnsCreatedIDs(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	const firstKey, secondKey = "sk-create-id-first", "sk-create-id-second"
	const vertexArray = `["", {"project_id":"one"}, " \n ", " {\"project_id\":\"two\"} ", {"project_id":"one"}, null, 42]`
	vertexKeys := []string{`{"project_id":"one"}`, `{"project_id":"two"}`, `{"project_id":"one"}`, "null", "42"}
	const vertexSingle = `{
  "project_id": "single",
  "type": "service_account"
}`
	batchKeys := make([]string, 51)
	batchIndices := make([]int, len(batchKeys))
	for i := range batchKeys {
		batchKeys[i] = fmt.Sprintf("sk-create-id-%02d", i)
		batchIndices[i] = i + 1
	}
	for _, tc := range []struct {
		name             string
		mode             string
		key              string
		channelType      int
		settings         string
		wantKeys         []string
		wantInputIndices []int
	}{
		{name: "single", mode: "single", key: firstKey, wantKeys: []string{firstKey}, wantInputIndices: []int{0}},
		{name: "batch duplicate keys", mode: "batch", key: "\n" + firstKey + "\n\n" + firstKey + "\n" + secondKey, wantKeys: []string{firstKey, firstKey, secondKey}, wantInputIndices: []int{1, 3, 4}},
		{name: "batch one channel", mode: "batch", key: firstKey + "\n", wantKeys: []string{firstKey}, wantInputIndices: []int{0}},
		{name: "batch preserves whitespace", mode: "batch", key: "\n \n" + firstKey, wantKeys: []string{" ", firstKey}, wantInputIndices: []int{1, 2}},
		{name: "multi to single", mode: "multi_to_single", key: "\n " + firstKey + " \n\n" + secondKey + "\n", wantKeys: []string{firstKey + "\n" + secondKey}, wantInputIndices: []int{1, 3}},
		{name: "multi preserves trimmed blank", mode: "multi_to_single", key: firstKey + "\n \n" + secondKey, wantKeys: []string{firstKey + "\n\n" + secondKey}, wantInputIndices: []int{0, 1, 2}},
		{name: "multi whitespace only", mode: "multi_to_single", key: " ", wantKeys: []string{}, wantInputIndices: []int{}},
		{name: "multiple chunks", mode: "batch", key: "\n" + strings.Join(batchKeys, "\n"), wantKeys: batchKeys, wantInputIndices: batchIndices},
		{name: "empty batch", mode: "batch", key: "\n", wantKeys: []string{}, wantInputIndices: []int{}},
		{name: "vertex array", mode: "batch", key: vertexArray, channelType: constant.ChannelTypeVertexAi, wantKeys: vertexKeys, wantInputIndices: []int{1, 3, 4, 5, 6}},
		{name: "vertex multi", mode: "multi_to_single", key: vertexArray, channelType: constant.ChannelTypeVertexAi, wantKeys: []string{strings.Join(vertexKeys, "\n")}, wantInputIndices: []int{1, 3, 4, 5, 6}},
		{name: "single multiline json", mode: "single", key: vertexSingle, channelType: constant.ChannelTypeVertexAi, wantKeys: []string{vertexSingle}, wantInputIndices: []int{0}},
		{name: "vertex api key batch", mode: "batch", key: "\n" + firstKey + "\n\n" + secondKey, channelType: constant.ChannelTypeVertexAi, settings: `{"vertex_key_type":"api_key"}`, wantKeys: []string{firstKey, secondKey}, wantInputIndices: []int{1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "created-id-" + tc.name
			existing := &model.Channel{Name: name, Type: 1, Key: firstKey, Models: "test-model", Group: "default"}
			require.NoError(t, existing.Insert())
			t.Cleanup(func() {
				var ids []int
				require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error)
				_, err := model.BatchDeleteChannels(ids)
				require.NoError(t, err)
			})
			channel := &model.Channel{Name: name, Type: tc.channelType, Key: tc.key, Models: "test-model", Group: "default", OtherSettings: tc.settings}
			if channel.Type == 0 {
				channel.Type = constant.ChannelTypeOpenAI
			}
			if channel.Type == constant.ChannelTypeVertexAi {
				channel.Other = `{"default":"us-central1"}`
			}
			request, err := common.Marshal(AddChannelRequest{Mode: tc.mode, Channel: channel})
			require.NoError(t, err)
			response := postAddChannel(t, rootID, common.RoleRootUser, string(request))
			require.Equal(t, http.StatusOK, response.Code)
			var result struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
				Data    struct {
					ID      *int  `json:"id"`
					IDs     []int `json:"ids"`
					Results []struct {
						InputIndex int `json:"input_index"`
						ChannelID  int `json:"channel_id"`
					} `json:"results"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
			require.True(t, result.Success, response.Body.String())
			assert.Empty(t, result.Message)
			require.NotNil(t, result.Data.IDs, "empty creations must return an array, not null")
			require.Len(t, result.Data.IDs, len(tc.wantKeys))
			assert.NotContains(t, result.Data.IDs, existing.Id)
			var created []model.Channel
			require.NoError(t, model.DB.Where("name = ? AND id <> ?", name, existing.Id).Order("id").Find(&created).Error)
			require.Len(t, created, len(tc.wantKeys))
			for i, channel := range created {
				assert.Positive(t, result.Data.IDs[i])
				assert.Equal(t, channel.Id, result.Data.IDs[i])
				assert.Equal(t, tc.wantKeys[i], channel.Key)
				assert.Equal(t, tc.mode == "multi_to_single", channel.ChannelInfo.IsMultiKey)
			}
			require.NotNil(t, result.Data.Results, "empty creations must return an empty results array")
			require.Len(t, result.Data.Results, len(tc.wantInputIndices))
			results := make([]map[string]int, 0, len(tc.wantInputIndices))
			for i, inputIndex := range tc.wantInputIndices {
				channelIndex := i
				if tc.mode == "multi_to_single" {
					channelIndex = 0
				}
				assert.Equal(t, inputIndex, result.Data.Results[i].InputIndex)
				assert.Equal(t, created[channelIndex].Id, result.Data.Results[i].ChannelID)
				results = append(results, map[string]int{"input_index": inputIndex, "channel_id": created[channelIndex].Id})
			}
			if tc.mode == "multi_to_single" && len(created) == 1 {
				assert.Equal(t, len(tc.wantInputIndices), created[0].ChannelInfo.MultiKeySize)
			}
			data := map[string]any{"ids": result.Data.IDs, "results": results}
			if len(created) == 1 {
				require.NotNil(t, result.Data.ID)
				assert.Equal(t, created[0].Id, *result.Data.ID)
				data["id"] = created[0].Id
			} else {
				assert.Nil(t, result.Data.ID)
			}
			expected, err := common.Marshal(map[string]any{"success": true, "message": "", "data": data})
			require.NoError(t, err)
			assert.JSONEq(t, string(expected), response.Body.String(), "the response must contain only IDs, not channel credentials")
		})
	}
}

func TestAddChannelBatchNamesCarryOnlyTheirOwnKeyPrefix(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	request, err := common.Marshal(AddChannelRequest{Mode: "batch", BatchAddSetKeyPrefix2Name: true, Channel: &model.Channel{
		Name: "prefixed", Type: 1, Key: "sk-first-key\nsk-second-key\nshort", Models: "test-model", Group: "default",
	}})
	require.NoError(t, err)
	response := postAddChannel(t, rootID, common.RoleRootUser, string(request))
	require.Equal(t, http.StatusOK, response.Code)
	var names []string
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("name LIKE ?", "prefixed%").Order("id").Pluck("name", &names).Error)
	assert.Equal(t, []string{"prefixed sk-first", "prefixed sk-secon", "prefixed short"}, names)
}

func TestAddChannelInvalidVertexBatchDoesNotReturnResults(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	for _, mode := range []string{"batch", "multi_to_single"} {
		for _, key := range []string{"[]", `["", "  "]`, "[{"} {
			t.Run(mode+"/"+key, func(t *testing.T) {
				request, err := common.Marshal(AddChannelRequest{Mode: mode, Channel: &model.Channel{
					Name: "invalid-vertex-array", Type: constant.ChannelTypeVertexAi, Key: key,
					Models: "test-model", Group: "default", Other: `{"default":"us-central1"}`,
				}})
				require.NoError(t, err)
				response := postAddChannel(t, rootID, common.RoleRootUser, string(request))
				assert.Equal(t, http.StatusOK, response.Code)
				var result map[string]any
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
				assert.Equal(t, false, result["success"])
				assert.NotEmpty(t, result["message"])
				assert.NotContains(t, result, "data")
				var count int64
				require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", "invalid-vertex-array").Count(&count).Error)
				assert.Zero(t, count)
			})
		}
	}
}

func TestAddChannelRollbackDoesNotReturnIDs(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	// Force a real database error in the second chunk, after the first 50 rows
	// received IDs. This constraint exists only in the isolated test database.
	column := `"key"`
	if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		column = "`key`(191)"
	}
	const indexName = "channel_create_test_unique_key"
	require.NoError(t, model.DB.Exec("CREATE UNIQUE INDEX "+indexName+" ON channels ("+column+")").Error)
	t.Cleanup(func() { require.NoError(t, model.DB.Migrator().DropIndex(&model.Channel{}, indexName)) })
	keys := make([]string, 51)
	for i := range keys[:50] {
		keys[i] = fmt.Sprintf("sk-create-rollback-%02d", i)
	}
	keys[50] = keys[0]
	request, err := common.Marshal(AddChannelRequest{Mode: "batch", Channel: &model.Channel{
		Name: "created-id-rollback", Type: 1, Key: strings.Join(keys, "\n"), Models: "test-model", Group: "default",
	}})
	require.NoError(t, err)
	response := postAddChannel(t, rootID, common.RoleRootUser, string(request))
	assert.Equal(t, http.StatusOK, response.Code)
	var result map[string]any
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	assert.Equal(t, false, result["success"])
	assert.NotEmpty(t, result["message"])
	assert.NotContains(t, result, "data")
	var channels, abilities int64
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", "created-id-rollback").Count(&channels).Error)
	require.NoError(t, model.DB.Model(&model.Ability{}).Count(&abilities).Error)
	assert.Zero(t, channels)
	assert.Zero(t, abilities)
}

func TestAddChannelPanicRollsBackWithoutSuccess(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	database := model.DB
	channelCreates := 0
	const callback = "test:channel-create-panic"
	require.NoError(t, database.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" {
			channelCreates++
			if channelCreates == 2 {
				panic("second channel chunk failed")
			}
		}
	}))
	t.Cleanup(func() { require.NoError(t, database.Callback().Create().Remove(callback)) })
	keys := make([]string, 51)
	for i := range keys {
		keys[i] = fmt.Sprintf("sk-create-panic-%02d", i)
	}
	request, err := common.Marshal(AddChannelRequest{Mode: "batch", Channel: &model.Channel{
		Name: "created-id-panic", Type: 1, Key: strings.Join(keys, "\n"), Models: "test-model", Group: "default",
	}})
	require.NoError(t, err)
	require.PanicsWithValue(t, "second channel chunk failed", func() {
		postAddChannel(t, rootID, common.RoleRootUser, string(request))
	}, "a rolled-back transaction must not reach the success response")
	assert.Equal(t, 2, channelCreates)
	var channels, abilities int64
	require.NoError(t, database.Model(&model.Channel{}).Where("name = ?", "created-id-panic").Count(&channels).Error)
	require.NoError(t, database.Model(&model.Ability{}).Count(&abilities).Error)
	assert.Zero(t, channels)
	assert.Zero(t, abilities)
}

// Adding a Gemini channel in free key mode (single, batch or multi to single),
// copying one or editing a channel to turn the mode on activates the free key
// limiter, so that selection from the database passes such a channel over
// from the next request on; so does the startup check of a stored one. Other
// channels leave it inactive.
func TestGeminiFreeKeyChannelSavesActivateTheLimiter(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	const on = `{"gemini_free_key_enabled":true}`
	freshLimiter := func(t *testing.T) *geminifreekey.Limiter {
		t.Helper()
		limiter := geminifreekey.New(nil)
		previous := geminifreekey.SetDefault(limiter)
		t.Cleanup(func() { geminifreekey.SetDefault(previous) })
		return limiter
	}
	removeNamed := func(t *testing.T, name string) {
		t.Helper()
		t.Cleanup(func() {
			var ids []int
			require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", name).Pluck("id", &ids).Error)
			_, err := model.BatchDeleteChannels(ids)
			require.NoError(t, err)
		})
	}
	stored := func(t *testing.T, name, settings string) *model.Channel {
		t.Helper()
		removeNamed(t, name)
		channel := &model.Channel{Name: name, Type: constant.ChannelTypeGemini, Key: "gfk-stored-key", Status: common.ChannelStatusEnabled, Models: "gemini-2.5-flash", Group: "default", OtherSettings: settings}
		require.NoError(t, model.DB.Create(channel).Error)
		return channel
	}
	send := func(t *testing.T, handler gin.HandlerFunc, method string, params gin.Params, body string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Set("id", rootID)
		context.Set("role", common.RoleRootUser)
		context.Params = params
		context.Request = httptest.NewRequest(method, "/api/channel/", strings.NewReader(body))
		context.Request.Header.Set("Content-Type", "application/json")
		handler(context)
		require.Equal(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Body.String(), `"success":true`)
	}

	for _, mode := range []string{"single", "batch", "multi_to_single"} {
		t.Run("add "+mode, func(t *testing.T) {
			name := "gfk-save-" + mode
			removeNamed(t, name)
			limiter := freshLimiter(t)
			add := func(channelType int, settings string) {
				t.Helper()
				request, err := common.Marshal(AddChannelRequest{Mode: mode, Channel: &model.Channel{Name: name, Type: channelType, Key: "gfk-save-key-1\ngfk-save-key-2", Models: "gemini-2.5-flash", Group: "default", OtherSettings: settings}})
				require.NoError(t, err)
				send(t, AddChannel, http.MethodPost, nil, string(request))
			}
			add(constant.ChannelTypeGemini, "")
			add(constant.ChannelTypeGemini, `{"gemini_free_key_enabled":false}`)
			add(constant.ChannelTypeOpenAI, on)
			assert.False(t, limiter.Active(), "no channel in free key mode")
			add(constant.ChannelTypeGemini, on)
			assert.True(t, limiter.Active())
		})
	}

	t.Run("copy", func(t *testing.T) {
		origin := stored(t, "gfk-save-copy", on)
		removeNamed(t, origin.Name+"_copy")
		limiter := freshLimiter(t)
		send(t, CopyChannel, http.MethodPost, gin.Params{{Key: "id", Value: fmt.Sprintf("%d", origin.Id)}}, "")
		assert.True(t, limiter.Active())
	})

	t.Run("edit", func(t *testing.T) {
		channel := stored(t, "gfk-save-edit", "")
		limiter := freshLimiter(t)
		edit := func(settings string) {
			t.Helper()
			body, err := common.Marshal(map[string]any{"id": channel.Id, "type": channel.Type, "name": channel.Name, "models": channel.Models, "group": channel.Group, "settings": settings})
			require.NoError(t, err)
			send(t, UpdateChannel, http.MethodPut, nil, string(body))
		}
		edit(`{"gemini_free_key_reveal_tier_errors":true}`)
		assert.False(t, limiter.Active(), "the mode is still off")
		edit(on)
		assert.True(t, limiter.Active())
	})

	t.Run("startup", func(t *testing.T) {
		stored(t, "gfk-save-startup-off", `{"gemini_free_key_enabled":false}`)
		limiter := freshLimiter(t)
		model.InitGeminiFreeKeyLimiter()
		assert.False(t, limiter.Active(), "no stored channel in free key mode")
		stored(t, "gfk-save-startup-on", on)
		model.InitGeminiFreeKeyLimiter()
		assert.True(t, limiter.Active())
	})
}

// Changing a content moderation or safety identifier setting of a channel is
// named in the update's audit as content_moderation; other edits are not.
func TestUpdateChannelAuditsContentModerationChanges(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	channel := &model.Channel{Name: "moderation-audit", Type: constant.ChannelTypeOpenAI, Key: "sk-audit", Status: common.ChannelStatusEnabled,
		Models: "gpt-4o", Group: "default", OtherSettings: `{"moderation_enabled":true}`}
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() {
		_, err := model.BatchDeleteChannels([]int{channel.Id})
		require.NoError(t, err)
	})
	edit := func(t *testing.T, target *model.Channel, fields map[string]any) []string {
		t.Helper()
		body := map[string]any{"id": target.Id, "type": target.Type, "name": target.Name, "models": target.Models, "group": target.Group}
		maps.Copy(body, fields)
		request, err := common.Marshal(body)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Set("id", rootID)
		ctx.Set("role", common.RoleRootUser)
		ctx.Request = httptest.NewRequest(http.MethodPut, "/api/channel/", bytes.NewReader(request))
		ctx.Request.Header.Set("Content-Type", "application/json")
		UpdateChannel(ctx)
		require.Contains(t, recorder.Body.String(), `"success":true`)

		var audit model.AuditLog
		require.NoError(t, model.DB.Order("id desc").First(&audit).Error)
		var other struct {
			Op struct {
				Params struct {
					ChangedFields []string `json:"changed_fields"`
				} `json:"params"`
			} `json:"op"`
		}
		encoded, err := common.Marshal(audit.Other)
		require.NoError(t, err)
		require.NoError(t, common.Unmarshal(encoded, &other))
		return other.Op.Params.ChangedFields
	}

	assert.Equal(t, []string{"content_moderation"}, edit(t, channel, map[string]any{"settings": `{"moderation_enabled":true,"moderation_fail_open":true}`}))
	assert.Equal(t, []string{"content_moderation"}, edit(t, channel, map[string]any{"settings": `{"moderation_enabled":true,"moderation_fail_open":true,"send_safety_identifier":true}`}))
	assert.Equal(t, []string{"models"}, edit(t, channel, map[string]any{"models": "gpt-4o,gpt-4o-mini", "settings": `{"moderation_enabled":true,"moderation_fail_open":true,"send_safety_identifier":true,"allow_service_tier":true}`}))
	assert.Empty(t, edit(t, channel, map[string]any{"models": "gpt-4o,gpt-4o-mini"}))

	// A stored value that no longer parses must not be rewritten by the
	// audit: the update (a key rotation here) stays as saved.
	unparseable := &model.Channel{Name: "moderation-audit-unparseable", Type: constant.ChannelTypeOpenAI, Key: "sk-old", Status: common.ChannelStatusManuallyDisabled,
		Models: "m-old", Group: "default", OtherSettings: `{"moderation_enabled":"1"}`}
	require.NoError(t, model.DB.Create(unparseable).Error)
	t.Cleanup(func() {
		_, err := model.BatchDeleteChannels([]int{unparseable.Id})
		require.NoError(t, err)
	})
	assert.Equal(t, []string{"models", "key", "content_moderation"},
		edit(t, unparseable, map[string]any{"models": "m-new", "key": "sk-new", "settings": `{"moderation_enabled":true}`}))
	var stored model.Channel
	require.NoError(t, model.DB.First(&stored, unparseable.Id).Error)
	assert.Equal(t, "m-new", stored.Models)
	assert.Equal(t, "sk-new", stored.Key)
	assert.JSONEq(t, `{"moderation_enabled":true}`, stored.OtherSettings)
}

// An edit form that was open while the upstream was checked for new models does
// not put the old results back, and settings it leaves out stay as stored.
func TestUpdateChannelKeepsUpstreamCheckResults(t *testing.T) {
	rootID := setupChannelCreateTest(t)
	const routes = `"advanced_custom":{"advanced_routes":[{"incoming_path":"/v1/models","upstream_path":"/v1/models","converter":"none"}]}`
	const results = `"upstream_model_update_last_check_time":200,"upstream_model_update_last_detected_models":["m-new"],"upstream_model_update_last_removed_models":["m-1"]`
	const checked = `{"upstream_model_update_check_enabled":true,` + results + `,` + routes + `}`
	for _, tc := range []struct {
		name, settings, want string
	}{
		{name: "settings left out", want: checked},
		{
			name: "an older form changed another setting",
			settings: `{"upstream_model_update_check_enabled":true,"upstream_model_update_ignored_models":["m-x"],` +
				`"upstream_model_update_last_check_time":100,"upstream_model_update_last_detected_models":["m-old"],` + routes + `}`,
			want: `{"upstream_model_update_check_enabled":true,"upstream_model_update_ignored_models":["m-x"],` + results + `,` + routes + `}`,
		},
		{
			name:     "the check is turned off",
			settings: `{"upstream_model_update_check_enabled":false,"upstream_model_update_last_detected_models":[],` + routes + `}`,
			want:     `{"upstream_model_update_check_enabled":false,"upstream_model_update_last_detected_models":[],` + routes + `}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := &model.Channel{Name: "check-results", Type: constant.ChannelTypeAdvancedCustom, Key: "sk-1", Status: common.ChannelStatusEnabled,
				Models: "m-1", Group: "default", BaseURL: common.GetPointer("https://upstream.example"), OtherSettings: checked}
			require.NoError(t, model.DB.Create(channel).Error)
			t.Cleanup(func() {
				_, err := model.BatchDeleteChannels([]int{channel.Id})
				require.NoError(t, err)
			})
			body := gin.H{"id": channel.Id, "type": channel.Type, "base_url": channel.BaseURL, "remark": "edited"}
			if tc.settings != "" {
				body["settings"] = tc.settings
			}
			answer := channelRequest(t, rootID, UpdateChannel, body, nil)
			require.Equal(t, true, answer["success"], answer)

			var stored model.Channel
			require.NoError(t, model.DB.First(&stored, channel.Id).Error)
			assert.Equal(t, "edited", *stored.Remark)
			assert.JSONEq(t, tc.want, stored.OtherSettings)
		})
	}

	t.Run("a stored value that is refused today does not stop another edit", func(t *testing.T) {
		const refused = `{"moderation_max_chars":-1}`
		require.Error(t, (&model.Channel{OtherSettings: refused}).ValidateSettings())
		channel := &model.Channel{Name: "check-results-old", Type: constant.ChannelTypeOpenAI, Key: "sk-1", Status: common.ChannelStatusEnabled,
			Models: "m-1", Group: "default", OtherSettings: refused}
		require.NoError(t, model.DB.Create(channel).Error)
		t.Cleanup(func() {
			_, err := model.BatchDeleteChannels([]int{channel.Id})
			require.NoError(t, err)
		})
		answer := channelRequest(t, rootID, UpdateChannel, gin.H{"id": channel.Id, "type": channel.Type, "remark": "edited"}, nil)
		require.Equal(t, true, answer["success"], answer)
		var stored model.Channel
		require.NoError(t, model.DB.First(&stored, channel.Id).Error)
		assert.Equal(t, "edited", *stored.Remark)
		assert.JSONEq(t, refused, stored.OtherSettings)
	})
}

// channelRequest sends one console request to handler and returns its answer.
func channelRequest(t *testing.T, rootID int, handler gin.HandlerFunc, body any, header http.Header, params ...gin.Param) map[string]any {
	t.Helper()
	encoded, err := common.Marshal(body)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", rootID)
	ctx.Set("role", common.RoleRootUser)
	ctx.Params = params
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/", bytes.NewReader(encoded))
	maps.Copy(ctx.Request.Header, header)
	ctx.Request.Header.Set("Content-Type", "application/json")
	handler(ctx)
	var answer map[string]any
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer), recorder.Body.String())
	return answer
}

// The answer to a save says what the database holds: a statement that fails
// leaves nothing half saved, nothing changed in memory, and an error behind.
func TestChannelSaveAnswersMatchTheDatabase(t *testing.T) {
	if os.Getenv("TEST_CHANNEL_SQL_DSN") != "" {
		t.Skip("the failing statements are SQLite triggers")
	}
	rootID := setupChannelCreateTest(t)
	common.MemoryCacheEnabled = true

	type state struct {
		Name, Models string
		Priority     int64
		Status       int
		Abilities    []model.Ability
	}
	read := func(t *testing.T, id int) state {
		t.Helper()
		var channel model.Channel
		require.NoError(t, model.DB.First(&channel, id).Error)
		stored := state{Name: channel.Name, Models: channel.Models, Priority: channel.GetPriority(), Status: channel.Status}
		require.NoError(t, model.DB.Order("model").Find(&stored.Abilities, "channel_id = ?", id).Error)
		return stored
	}
	failOn := func(t *testing.T, event string) (repair func()) {
		t.Helper()
		require.NoError(t, model.DB.Exec("CREATE TRIGGER test_fault BEFORE "+event+" BEGIN SELECT RAISE(ABORT, 'disk full'); END").Error)
		repaired := false
		repair = func() {
			if !repaired {
				require.NoError(t, model.DB.Exec("DROP TRIGGER test_fault").Error)
			}
			repaired = true
		}
		t.Cleanup(repair)
		return repair
	}
	edit := func(channel *model.Channel, fields map[string]any) map[string]any {
		body := map[string]any{"id": channel.Id, "type": channel.Type, "name": channel.Name, "models": channel.Models, "group": channel.Group}
		maps.Copy(body, fields)
		return body
	}
	for name, run := range map[string]func(t *testing.T, channel *model.Channel, before state){
		"a status switch that fails can be clicked again": func(t *testing.T, channel *model.Channel, before state) {
			id := gin.Param{Key: "id", Value: fmt.Sprint(channel.Id)}
			off := gin.H{"status": common.ChannelStatusManuallyDisabled}
			repair := failOn(t, "UPDATE OF status ON channels")
			answer := channelRequest(t, rootID, UpdateChannelStatus, off, nil, id)
			assert.Equal(t, false, answer["success"], answer)
			assert.NotEmpty(t, answer["message"])
			assert.Equal(t, before, read(t, channel.Id))
			cached, err := model.CacheGetChannel(channel.Id)
			require.NoError(t, err)
			assert.Equal(t, common.ChannelStatusEnabled, cached.Status, "memory must not run ahead of the database")

			repair()
			answer = channelRequest(t, rootID, UpdateChannelStatus, off, nil, id)
			assert.Equal(t, true, answer["success"], answer)
			after := read(t, channel.Id)
			assert.Equal(t, common.ChannelStatusManuallyDisabled, after.Status)
			for _, ability := range after.Abilities {
				assert.False(t, ability.Enabled)
			}
		},
		"an edit whose abilities cannot be written changes nothing": func(t *testing.T, channel *model.Channel, before state) {
			failOn(t, "INSERT ON abilities")
			answer := channelRequest(t, rootID, UpdateChannel, edit(channel, map[string]any{"name": "renamed", "models": "m-1,m-2,m-3"}), nil)
			assert.Equal(t, false, answer["success"], answer)
			assert.Equal(t, before, read(t, channel.Id))
		},
		"a failed read after the edit does not delete the abilities": func(t *testing.T, channel *model.Channel, before state) {
			// The connection breaks right after the row is written.
			var written, failed atomic.Bool
			const callback = "test:broken_reread"
			require.NoError(t, model.DB.Callback().Update().After("gorm:update").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "channels" && tx.RowsAffected > 0 {
					written.Store(true)
				}
			}))
			require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "channels" && written.Load() && failed.CompareAndSwap(false, true) {
					_ = tx.AddError(fmt.Errorf("test: connection broken"))
				}
			}))
			t.Cleanup(func() {
				model.WaitForChannelReloads()
				require.NoError(t, model.DB.Callback().Update().Remove(callback))
				require.NoError(t, model.DB.Callback().Query().Remove(callback))
			})
			channelRequest(t, rootID, UpdateChannel, gin.H{"id": channel.Id, "priority": 7}, nil)
			model.WaitForChannelReloads()
			after := read(t, channel.Id)
			assert.Len(t, after.Abilities, len(before.Abilities))
			for _, ability := range after.Abilities {
				require.NotNil(t, ability.Priority)
				assert.Equal(t, after.Priority, *ability.Priority)
			}
		},
		"a tag edit that fails says so": func(t *testing.T, channel *model.Channel, before state) {
			failOn(t, "INSERT ON abilities")
			answer := channelRequest(t, rootID, EditTagChannels, gin.H{"tag": "tag-a", "models": "m-9"}, nil)
			assert.Equal(t, false, answer["success"], answer)
			assert.Equal(t, before, read(t, channel.Id))
		},
		"a repair that fails keeps the abilities": func(t *testing.T, channel *model.Channel, before state) {
			failOn(t, "INSERT ON abilities")
			channelRequest(t, rootID, FixChannelsAbilities, nil, nil)
			assert.Equal(t, before, read(t, channel.Id))
		},
		"a channel somebody else deleted is said to be gone": func(t *testing.T, channel *model.Channel, _ state) {
			require.NoError(t, channel.Delete())
			id := gin.Param{Key: "id", Value: fmt.Sprint(channel.Id)}
			for name, answer := range map[string]map[string]any{
				"read":   channelRequest(t, rootID, GetChannel, nil, nil, id),
				"edit":   channelRequest(t, rootID, UpdateChannel, edit(channel, nil), nil),
				"status": channelRequest(t, rootID, UpdateChannelStatus, gin.H{"status": common.ChannelStatusManuallyDisabled}, nil, id),
				"copy":   channelRequest(t, rootID, CopyChannel, nil, nil, id),
			} {
				assert.Equal(t, false, answer["success"], name)
				assert.Equal(t, "Channel does not exist", answer["message"], name)
			}
		},
		"an override rule that cannot be read is refused": func(t *testing.T, channel *model.Channel, before state) {
			const override = `{"operations":[{"path":"temperature","mode":"set","value":0},{"path":"top_p","value":1}]}`
			for name, answer := range map[string]map[string]any{
				"add":      channelRequest(t, rootID, AddChannel, gin.H{"mode": "single", "channel": gin.H{"name": "bad-override", "type": 1, "key": "sk-x", "models": "m-1", "group": "default", "param_override": override}}, nil),
				"edit":     channelRequest(t, rootID, UpdateChannel, edit(channel, gin.H{"param_override": override}), nil),
				"tag edit": channelRequest(t, rootID, EditTagChannels, gin.H{"tag": "tag-a", "param_override": override}, nil),
			} {
				assert.Equal(t, false, answer["success"], name)
				assert.Equal(t, "Invalid parameter override: operation 2: mode is required", answer["message"], name)
			}
			assert.Equal(t, before, read(t, channel.Id))
			var added int64
			require.NoError(t, model.DB.Model(&model.Channel{}).Where("name = ?", "bad-override").Count(&added).Error)
			assert.Zero(t, added)
		},
		"an empty new tag takes the tag off": func(t *testing.T, channel *model.Channel, before state) {
			answer := channelRequest(t, rootID, EditTagChannels, gin.H{"tag": "tag-a", "new_tag": ""}, nil)
			assert.Equal(t, true, answer["success"], answer)
			tagged, err := model.GetChannelsByTag("tag-a", false, false)
			require.NoError(t, err)
			assert.Empty(t, tagged)
			tags, err := model.CountAllTags()
			require.NoError(t, err)
			assert.Zero(t, tags, "the list by tag has no row for an empty tag")
			after := read(t, channel.Id)
			for i := range after.Abilities {
				require.NotNil(t, after.Abilities[i].Tag)
				assert.Empty(t, *after.Abilities[i].Tag)
				after.Abilities[i].Tag = before.Abilities[i].Tag
			}
			assert.Equal(t, before, after, "nothing else changes")
		},
		"names too long for the database are refused": func(t *testing.T, channel *model.Channel, before state) {
			for want, fields := range map[string]map[string]any{
				"Model name is too long":     {"models": "m-1," + strings.Repeat("m", model.AbilityModelMaxLength+1)},
				"Group name is too long":     {"group": strings.Repeat("g", 65)},
				"The group list is too long": {"group": strings.Repeat(strings.Repeat("g", 60)+",", 20) + "default"},
			} {
				answer := channelRequest(t, rootID, UpdateChannel, edit(channel, fields), nil)
				assert.Equal(t, false, answer["success"], want)
				assert.Contains(t, answer["message"], want)
				assert.Equal(t, before, read(t, channel.Id))
			}
		},
		"adding or copying again under the same name adds nothing": func(t *testing.T, channel *model.Channel, _ state) {
			for name, send := range map[string]func(header http.Header) map[string]any{
				"add": func(header http.Header) map[string]any {
					return channelRequest(t, rootID, AddChannel, AddChannelRequest{Mode: "single", Channel: &model.Channel{
						Name: "added-once", Type: 1, Key: "sk-added-once", Models: "m-1", Group: "default",
					}}, header)
				},
				"copy": func(header http.Header) map[string]any {
					return channelRequest(t, rootID, CopyChannel, nil, header, gin.Param{Key: "id", Value: fmt.Sprint(channel.Id)})
				},
			} {
				header := http.Header{"X-Save-Id": {"8e2f7a52-" + name}}
				count := func() (channels int64) {
					require.NoError(t, model.DB.Model(&model.Channel{}).Count(&channels).Error)
					return channels
				}
				before := count()
				saveID := gin.Param{Key: "save_id", Value: header.Get("X-Save-Id")}
				first := channelRequest(t, rootID, GetChannelSave, nil, nil, saveID)
				assert.Equal(t, map[string]any{"saved": false, "withdrawn": false, "running": false, "channel_ids": nil}, first["data"])
				assert.Equal(t, true, send(header)["success"])
				again := send(header)
				assert.Equal(t, true, again["success"], again)
				assert.Equal(t, true, again["data"].(map[string]any)["already_added"])
				assert.Equal(t, before+1, count(), name)
				for _, ask := range []gin.HandlerFunc{GetChannelSave, WithdrawChannelSave} {
					found := channelRequest(t, rootID, ask, nil, nil, saveID)
					assert.Equal(t, true, found["data"].(map[string]any)["saved"])
				}
				assert.Equal(t, true, send(http.Header{})["success"], "a request without a name always adds")
				assert.Equal(t, before+2, count(), name)

				// The console gave up on an add that only arrives now.
				late := http.Header{"X-Save-Id": {"8e2f7a52-late-" + name}}
				withdrawn := channelRequest(t, rootID, WithdrawChannelSave, nil, nil, gin.Param{Key: "save_id", Value: late.Get("X-Save-Id")})
				assert.Equal(t, map[string]any{"saved": false, "withdrawn": true, "running": false, "channel_ids": nil}, withdrawn["data"])
				refused := send(late)
				assert.Equal(t, false, refused["success"], refused)
				assert.Equal(t, true, refused["save_withdrawn"], refused)
				assert.Equal(t, before+2, count(), name)
			}
		},
		"a key is deleted by its number only while the list is the one it was chosen from": func(t *testing.T, _ *model.Channel, _ state) {
			channel := &model.Channel{Name: "keys", Type: constant.ChannelTypeOpenAI, Key: "a\nb\nc\nd", Status: common.ChannelStatusEnabled, Models: "m-1", Group: "default",
				ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 4}}
			require.NoError(t, channel.Insert())
			t.Cleanup(func() { require.NoError(t, channel.Delete()) })
			keys := func() string {
				stored, err := model.GetChannelById(channel.Id, true)
				require.NoError(t, err)
				return stored.Key
			}
			second := gin.H{"channel_id": channel.Id, "action": "delete_key", "key_index": 1, "key_count": 4}
			assert.Equal(t, true, channelRequest(t, rootID, ManageMultiKeys, second, nil)["success"])
			require.Equal(t, "a\nc\nd", keys())
			for _, action := range []string{"delete_key", "disable_key", "enable_key"} {
				second["action"] = action
				answer := channelRequest(t, rootID, ManageMultiKeys, second, nil)
				assert.Equal(t, false, answer["success"], action)
				assert.Contains(t, answer["message"], "The keys of this channel have changed")
			}
			require.Equal(t, "a\nc\nd", keys())
			delete(second, "key_count")
			second["action"] = "delete_key"
			assert.Equal(t, true, channelRequest(t, rootID, ManageMultiKeys, second, nil)["success"], "a client that does not know the count")
			require.Equal(t, "a\nd", keys())
		},
		"a change stored for only some channels is on record and ends their sessions": func(t *testing.T, _ *model.Channel, _ state) {
			tag := "tag-partial"
			channels := []model.Channel{
				{Name: "first", Type: constant.ChannelTypeOpenAI, Key: "sk-first", Status: common.ChannelStatusEnabled, Models: "m-1", Group: "default", Tag: &tag},
				{Name: "second", Type: constant.ChannelTypeOpenAI, Key: "sk-second", Status: common.ChannelStatusEnabled, Models: "m-1", Group: "default", Tag: &tag},
			}
			require.NoError(t, model.BatchInsertChannels(channels))
			both := []int{channels[0].Id, channels[1].Id}
			t.Cleanup(func() {
				_, err := model.BatchDeleteChannels(both)
				require.NoError(t, err)
			})
			for i, tc := range []struct {
				name, action, event string
				handler             gin.HandlerFunc
				body                gin.H
				closes              bool
			}{
				{"tag edit", "channel.tag_edit", "UPDATE OF priority ON channels", EditTagChannels, gin.H{"tag": tag, "priority": 9}, false},
				{"tag of a selection", "channel.tag_batch_set", "UPDATE OF tag ON channels", BatchSetChannelTag, gin.H{"ids": both, "tag": tag}, false},
				{"disable by tag", "channel.tag_disable", "UPDATE OF status ON channels", DisableTagChannels, gin.H{"tag": tag}, true},
				{"enable by tag", "channel.tag_enable", "UPDATE OF status ON channels", EnableTagChannels, gin.H{"tag": tag}, false},
				{"delete", "channel.delete_batch", "DELETE ON channels", DeleteChannelBatch, gin.H{"ids": both}, true},
			} {
				if tc.action == "channel.tag_enable" {
					_, err := model.ChangeChannelStatuses(both, common.ChannelStatusManuallyDisabled, "test")
					require.NoError(t, err)
				}
				var closed []int
				for _, id := range both {
					t.Cleanup(wsmanager.Register(id, "test", func(string) { closed = append(closed, id) }))
				}
				require.NoError(t, model.DB.Exec(fmt.Sprintf("CREATE TRIGGER test_partial_%d BEFORE %s WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'disk full'); END", i, tc.event, both[1])).Error)
				require.NoError(t, model.DB.Exec("DELETE FROM audit_logs").Error)
				answer := channelRequest(t, rootID, tc.handler, tc.body, nil)
				require.NoError(t, model.DB.Exec(fmt.Sprintf("DROP TRIGGER test_partial_%d", i)).Error)

				assert.Equal(t, false, answer["success"], tc.name)
				assert.Contains(t, answer["message"], fmt.Sprintf("#%d: ", both[1]), tc.name)
				assert.NotContains(t, answer["message"], fmt.Sprintf("#%d", both[0]), tc.name)
				assert.EqualValues(t, 1, answer["data"], tc.name)
				var audits []model.AuditLog
				require.NoError(t, model.DB.Find(&audits).Error)
				if assert.Len(t, audits, 1, tc.name) {
					encoded, err := common.Marshal(audits[0])
					require.NoError(t, err)
					assert.Contains(t, string(encoded), tc.action)
					assert.Contains(t, string(encoded), `"count":1`)
				}
				want := []int(nil)
				if tc.closes {
					want = []int{both[0]}
				}
				assert.Equal(t, want, closed, tc.name)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			tag := "tag-a"
			channel := &model.Channel{Name: "save-answers", Type: constant.ChannelTypeOpenAI, Key: "sk-save", Status: common.ChannelStatusEnabled,
				Models: "m-1,m-2", Group: "default,vip", Tag: &tag}
			require.NoError(t, channel.Insert())
			model.InitChannelCache()
			// The tests change what a reload uses: none is under way then.
			model.WaitForChannelReloads()
			t.Cleanup(model.WaitForChannelReloads)
			run(t, channel, read(t, channel.Id))
			t.Cleanup(func() {
				_, err := model.BatchDeleteChannels([]int{channel.Id})
				require.NoError(t, err)
			})
		})
	}
}
