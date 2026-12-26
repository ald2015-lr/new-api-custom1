package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type flowQuotaResponse struct {
	Success bool                  `json:"success"`
	Message string                `json:"message"`
	Data    []model.FlowQuotaData `json:"data"`
}

func setupFlowControllerTestDB(t *testing.T) {
	t.Helper()
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.QuotaData{}, &model.CasbinRule{}, &model.AuthzRole{}))
	// The node and token dimensions follow ops:read: root, and admins unless
	// root turned it off (admin 7 here).
	initManageUserAuthz(t, db)
	require.NoError(t, authz.SetUserPermissions(7, authz.PermissionsMap{authz.ResourceOps: {authz.ActionRead: false}}))
	require.NoError(t, model.DB.Create(&model.Channel{Id: 1, Name: "east"}).Error)
	require.NoError(t, model.DB.Create(&model.Token{Id: 11, UserId: 1, Key: "sk-primary", Name: "primary"}).Error)
	require.NoError(t, model.DB.Create(&model.Token{Id: 22, UserId: 2, Key: "sk-backup", Name: "backup"}).Error)
	require.NoError(t, model.DB.Create(&model.QuotaData{
		UserID:    1,
		Username:  "alice",
		NodeName:  "node-a",
		TokenID:   11,
		UseGroup:  "default",
		ChannelID: 1,
		ModelName: "gpt-a",
		CreatedAt: 1100,
		Count:     2,
		Quota:     100,
		TokenUsed: 40,
	}).Error)
	require.NoError(t, model.DB.Create(&model.QuotaData{
		UserID:    2,
		Username:  "bob",
		NodeName:  "node-b",
		TokenID:   22,
		UseGroup:  "vip",
		ChannelID: 1,
		ModelName: "gpt-b",
		CreatedAt: 1200,
		Count:     1,
		Quota:     70,
		TokenUsed: 30,
	}).Error)
}

func decodeFlowQuotaResponse(t *testing.T, recorder *httptest.ResponseRecorder) flowQuotaResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, recorder.Code)
	var payload flowQuotaResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Success, payload.Message)
	return payload
}

func TestGetAllFlowQuotaDatesUsesAdminDimensions(t *testing.T) {
	setupFlowControllerTestDB(t)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", 7)
	ctx.Set("role", common.RoleAdminUser)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/data/flow?start_timestamp=1000&end_timestamp=2000&username=bob", nil)

	GetAllFlowQuotaDates(ctx)

	payload := decodeFlowQuotaResponse(t, recorder)
	require.Len(t, payload.Data, 1)
	require.Equal(t, "bob", payload.Data[0].Username)
	require.Equal(t, "vip", payload.Data[0].UseGroup)
	require.Equal(t, "east", payload.Data[0].ChannelName)
	require.Empty(t, payload.Data[0].TokenName)
	require.Empty(t, payload.Data[0].NodeName)
}

func TestGetAllFlowQuotaDatesUsesRootDimensions(t *testing.T) {
	setupFlowControllerTestDB(t)

	for _, viewer := range []struct{ id, role int }{{1, common.RoleRootUser}, {8, common.RoleAdminUser}} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Set("id", viewer.id)
		ctx.Set("role", viewer.role)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/data/flow?start_timestamp=1000&end_timestamp=2000&username=alice", nil)

		GetAllFlowQuotaDates(ctx)

		payload := decodeFlowQuotaResponse(t, recorder)
		require.Len(t, payload.Data, 1)
		require.Equal(t, "alice", payload.Data[0].Username)
		require.Equal(t, "node-a", payload.Data[0].NodeName, "role %d", viewer.role)
		require.Equal(t, "primary", payload.Data[0].TokenName)
		require.Equal(t, "default", payload.Data[0].UseGroup)
		require.Equal(t, "east", payload.Data[0].ChannelName)
	}
}

func TestGetUserFlowQuotaDatesRestrictsToAuthenticatedUser(t *testing.T) {
	setupFlowControllerTestDB(t)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", 1)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/data/flow/self?start_timestamp=1000&end_timestamp=2000", nil)

	GetUserFlowQuotaDates(ctx)

	payload := decodeFlowQuotaResponse(t, recorder)
	require.Len(t, payload.Data, 1)
	require.Empty(t, payload.Data[0].Username)
	require.Equal(t, "primary", payload.Data[0].TokenName)
	require.Equal(t, "default", payload.Data[0].UseGroup)
	require.Empty(t, payload.Data[0].ChannelName)
}

func TestGetUserFlowQuotaDatesRejectsInvalidTimeRange(t *testing.T) {
	setupFlowControllerTestDB(t)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", 1)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/data/flow/self?start_timestamp=bad&end_timestamp=2000", nil)

	GetUserFlowQuotaDates(ctx)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload flowQuotaResponse
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
	require.False(t, payload.Success)
	require.Equal(t, "invalid start_timestamp", payload.Message)
}

// The users and the flow tab of all users are read once for a period, which
// "the last days" stays for up to an hour. A user's own flow is always read.
func TestUsagePagesOfAllUsersAreKeptForAWhile(t *testing.T) {
	setupFlowControllerTestDB(t)
	const hour = int64(1_800_000_000)
	add := func(quota int) {
		require.NoError(t, model.DB.Create(&model.QuotaData{UserID: 1, Username: "alice", TokenID: 11, UseGroup: "default", ChannelID: 1, ModelName: "chat", CreatedAt: hour, Count: 1, Quota: quota}).Error)
	}
	quota := func(handler gin.HandlerFunc, start int64, end int64) (total float64) {
		answer := callLogHandler(t, handler, 1, common.RoleRootUser, fmt.Sprintf("start_timestamp=%d&end_timestamp=%d", start, end))[0]
		require.Equal(t, true, answer["success"])
		for _, row := range answer["data"].([]any) {
			total += row.(map[string]any)["quota"].(float64)
		}
		return total
	}
	for name, page := range map[string]struct {
		handler gin.HandlerFunc
		kept    bool
	}{"users": {GetQuotaDatesByUser, true}, "flow": {GetAllFlowQuotaDates, true}, "own flow": {GetUserFlowQuotaDates, false}} {
		require.NoError(t, model.DB.Exec("DELETE FROM quota_data").Error)
		model.DB = model.DB.Session(&gorm.Session{})
		add(10)
		assert.EqualValues(t, 10, quota(page.handler, hour-7200, hour+600), name)
		add(5)
		want := 15
		if page.kept {
			want = 10
		}
		assert.EqualValues(t, want, quota(page.handler, hour-7200-1200, hour+3599), "%s: the same hours", name)
		assert.EqualValues(t, 15, quota(page.handler, hour-7200, hour+3600), "%s: one hour more", name)
		assert.EqualValues(t, 0, quota(page.handler, hour+1, hour+3599), "%s: no hour begins then", name)
	}
}

func TestRankingsBeingPreparedAreAskedForAgain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, test := range []struct {
		err        error
		status     int
		retryAfter string
	}{
		{service.ErrRankingsBeingPrepared, http.StatusServiceUnavailable, "3"},
		{model.ErrQuotaDataTooLong, http.StatusBadRequest, ""},
	} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		answerRankingsError(ctx, test.err)
		require.Equal(t, test.status, recorder.Code)
		require.Equal(t, test.retryAfter, recorder.Header().Get("Retry-After"))
		var body map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &body))
		require.Equal(t, test.err.Error(), body["message_key"])
	}
}
