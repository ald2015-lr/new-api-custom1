package service

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func configureRequestAutoGroupsTest(t *testing.T) {
	t.Helper()
	originalMax := setting.GetMaxTokenAutoGroups()
	originalAutoGroups := setting.AutoGroups2JsonString()
	originalUsableGroups := setting.UserUsableGroups2JSONString()
	originalRatios := ratio_setting.GroupRatio2JSONString()
	require.NoError(t, setting.UpdateMaxTokenAutoGroups("2"))
	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["vip","default","svip"]`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","svip":"SVIP"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"svip":1}`))
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateMaxTokenAutoGroups(fmt.Sprintf("%d", originalMax)))
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(originalAutoGroups))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(originalUsableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(originalRatios))
	})
}

func newRequestAutoGroupsContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	return ctx
}

func TestGetRequestAutoGroupsInheritedListIsNotLimited(t *testing.T) {
	configureRequestAutoGroupsTest(t)
	ctx := newRequestAutoGroupsContext()

	groups := GetRequestAutoGroups(ctx, "default")

	assert.Equal(t, []string{"vip", "default", "svip"}, groups)
}

func TestGetRequestAutoGroupsFiltersBeforeApplyingCurrentLimit(t *testing.T) {
	configureRequestAutoGroupsTest(t)
	ctx := newRequestAutoGroupsContext()
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"revoked", "vip", "default", "svip"})
	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`[]`))

	groups := GetRequestAutoGroups(ctx, "default")

	assert.Equal(t, []string{"vip", "default"}, groups)
	require.NoError(t, setting.UpdateMaxTokenAutoGroups("1"))
	assert.Equal(t, []string{"vip"}, GetRequestAutoGroups(ctx, "default"))
}

func TestGetRequestAutoGroupsDoesNotFallBackAfterPermissionChange(t *testing.T) {
	configureRequestAutoGroupsTest(t)
	ctx := newRequestAutoGroupsContext()
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default"}`))

	groups := GetRequestAutoGroups(ctx, "default")

	assert.Empty(t, groups)
}

func TestGetRequestAutoGroupsDropsGatedGroupsBeforeApplyingLimit(t *testing.T) {
	configureRequestAutoGroupsTest(t)
	previousRules := operation_setting.GroupAccessRulesJSON()
	rules := `[{"group":"vip","min_topup":0,"users":[{"id":7,"username":"listed"}]}]`
	require.NoError(t, operation_setting.ValidateGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, rules))
	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, rules)
	t.Cleanup(func() {
		operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, previousRules)
	})

	ctx := newRequestAutoGroupsContext()
	common.SetContextKey(ctx, constant.ContextKeyGroupAccessSubject, GroupAccessSubject{UserId: 8, Group: "default"})
	assert.Equal(t, []string{"default", "svip"}, GetRequestAutoGroups(ctx, "default"))
	common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"vip", "default", "svip"})
	assert.Equal(t, []string{"default", "svip"}, GetRequestAutoGroups(ctx, "default"))

	listed := newRequestAutoGroupsContext()
	common.SetContextKey(listed, constant.ContextKeyGroupAccessSubject, GroupAccessSubject{UserId: 7, Group: "default"})
	assert.Equal(t, []string{"vip", "default", "svip"}, GetRequestAutoGroups(listed, "default"))
}

func TestSelectableGroupsLeavesOutGroupsNobodyCanChoose(t *testing.T) {
	configureRequestAutoGroupsTest(t)
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"vip":"VIP","default":"Default","auto":"Auto"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"svip":1,"retired":1,"partner":1}`))
	special := ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup
	original := special.ReadAll()
	t.Cleanup(func() {
		special.Clear()
		special.AddAll(original)
	})
	special.Clear()
	special.Set("vip", map[string]string{"+:partner": "Partners", "svip": "SVIP", "-:retired": "", "-:default": "", "+:unpriced": ""})

	assert.Equal(t, []string{"default", "partner", "svip", "vip"}, SelectableGroups())
}
