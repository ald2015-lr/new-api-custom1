package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupGroupAccessTest(t *testing.T, rules string) *gorm.DB {
	t.Helper()
	previousDB := model.DB
	previousQuotaPerUnit := common.QuotaPerUnit
	previousRedis := common.RedisEnabled
	previousRules := operation_setting.GroupAccessRulesJSON()
	previousCountRedemption := operation_setting.GroupAccessCountsRedemption()
	previousGroupRatios := ratio_setting.GroupRatio2JSONString()

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.Redemption{}))
	model.DB = db
	common.QuotaPerUnit = 500000
	common.RedisEnabled = false
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"svip":2,"vvip":3}`))
	require.NoError(t, operation_setting.ValidateGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, rules))
	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, rules)
	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessCountRedemptionOptionKey, "true")

	t.Cleanup(func() {
		model.DB = previousDB
		common.QuotaPerUnit = previousQuotaPerUnit
		common.RedisEnabled = previousRedis
		operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, previousRules)
		operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessCountRedemptionOptionKey, strconv.FormatBool(previousCountRedemption))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousGroupRatios))
		sqlDB, err := db.DB()
		if err == nil {
			require.NoError(t, sqlDB.Close())
		}
	})
	return db
}

func seedGroupAccessTopUp(t *testing.T, db *gorm.DB, userId int, amount int64, paymentMethod string, status string) {
	t.Helper()
	require.NoError(t, db.Create(&model.TopUp{
		UserId:        userId,
		Amount:        amount,
		TradeNo:       fmt.Sprintf("group-access-%d-%d-%s-%s-%d", userId, amount, paymentMethod, status, common.GetTimestamp()) + common.GetRandomString(6),
		PaymentMethod: paymentMethod,
		Status:        status,
	}).Error)
	model.InvalidateUserTopupTotalCache(userId)
}

func newGroupAccessContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	return ctx
}

func TestCheckGroupAccess(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupGroupAccessTest(t, `[
		{"group":"svip","min_topup":50,"users":[{"id":3,"username":"listed"}]},
		{"group":"vvip","min_topup":0,"users":[{"id":3,"username":"listed"}]}
	]`)
	// User 2 reaches exactly 50: pending, failed and subscription mirror rows do not count.
	seedGroupAccessTopUp(t, db, 2, 30, "alipay", common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 2, 20, model.PaymentMethodStripe, common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 2, 100, "alipay", common.TopUpStatusPending)
	seedGroupAccessTopUp(t, db, 2, 100, "alipay", common.TopUpStatusFailed)
	seedGroupAccessTopUp(t, db, 2, 0, model.PaymentMethodStripe, common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 4, 49, "wxpay", common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 5, 60, "alipay", common.TopUpStatusSuccess)
	// Creem stores raw quota: 12,500,000 / 500,000 = 25 units.
	seedGroupAccessTopUp(t, db, 6, 25, "alipay", common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 6, 12_500_000, model.PaymentMethodCreem, common.TopUpStatusSuccess)
	// A used redemption code counts even after it was deleted.
	redemption := &model.Redemption{Key: "group-access-redeemed-code-0007", Status: common.RedemptionCodeStatusUsed, Quota: 25_000_000, UsedUserId: 7}
	require.NoError(t, db.Create(redemption).Error)
	require.NoError(t, db.Delete(redemption).Error)
	require.NoError(t, db.Create(&model.Redemption{Key: "group-access-unused-code-00007", Status: common.RedemptionCodeStatusEnabled, Quota: 25_000_000, UsedUserId: 7}).Error)
	model.InvalidateUserTopupTotalCache(7)

	tests := []struct {
		name            string
		subject         GroupAccessSubject
		group           string
		countRedemption bool
		wantDenied      bool
		wantWhitelist   bool
		wantCurrent     string
	}{
		{name: "ungated group", subject: GroupAccessSubject{UserId: 1, Group: "default"}, group: "default"},
		{name: "admin exempt", subject: GroupAccessSubject{UserId: 1, Role: common.RoleAdminUser, Group: "default"}, group: "vvip"},
		{name: "own group exempt", subject: GroupAccessSubject{UserId: 1, Group: "vvip"}, group: "vvip"},
		{name: "whitelisted", subject: GroupAccessSubject{UserId: 3, Group: "default"}, group: "svip"},
		{name: "no top-up", subject: GroupAccessSubject{UserId: 1, Group: "default"}, group: "svip", wantDenied: true, wantCurrent: "0"},
		{name: "anonymous", subject: GroupAccessSubject{Group: ""}, group: "svip", wantDenied: true, wantCurrent: "0"},
		{name: "below threshold", subject: GroupAccessSubject{UserId: 4, Group: "default"}, group: "svip", wantDenied: true, wantCurrent: "49"},
		{name: "at threshold", subject: GroupAccessSubject{UserId: 2, Group: "default"}, group: "svip"},
		{name: "above threshold", subject: GroupAccessSubject{UserId: 5, Group: "default"}, group: "svip"},
		{name: "creem quota converted", subject: GroupAccessSubject{UserId: 6, Group: "default"}, group: "svip"},
		{name: "whitelist only denies top-up", subject: GroupAccessSubject{UserId: 5, Group: "default"}, group: "vvip", wantDenied: true, wantWhitelist: true},
		{name: "whitelist only allows listed", subject: GroupAccessSubject{UserId: 3, Group: "default"}, group: "vvip"},
		{name: "redemption counted", subject: GroupAccessSubject{UserId: 7, Group: "default"}, group: "svip", countRedemption: true},
		{name: "redemption not counted", subject: GroupAccessSubject{UserId: 7, Group: "default"}, group: "svip", wantDenied: true, wantCurrent: "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessCountRedemptionOptionKey, strconv.FormatBool(tt.countRedemption))

			denial, err := CheckGroupAccess(newGroupAccessContext(), tt.subject, tt.group)

			require.NoError(t, err)
			if !tt.wantDenied {
				assert.Nil(t, denial)
				return
			}
			require.NotNil(t, denial)
			assert.Equal(t, tt.wantWhitelist, denial.WhitelistOnly)
			if !tt.wantWhitelist {
				assert.Equal(t, tt.wantCurrent, denial.CurrentTopup.String())
			}
		})
	}

	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessCountRedemptionOptionKey, "true")
	ctx := newGroupAccessContext()
	denial, err := CheckGroupAccess(ctx, GroupAccessSubject{UserId: 4, Group: "default"}, "svip")
	require.NoError(t, err)
	require.NotNil(t, denial)
	assert.Equal(t, "Group svip requires a cumulative top-up of at least 50 (current: 49)", denial.Message(ctx))

	locked := GetLockedUsableGroups(ctx, GroupAccessSubject{UserId: 4, Group: "default"}, map[string]string{"default": "Default", "svip": "SVIP", "vvip": "VVIP", "auto": "Auto"})
	assert.Equal(t, map[string]LockedGroup{
		"svip": {Desc: "SVIP", Ratio: 2, MinTopup: 50, CurrentTopup: 49},
		"vvip": {Desc: "VVIP", Ratio: 3, MinTopup: 0, CurrentTopup: 49, WhitelistOnly: true},
	}, locked)
}

func TestNormalizeGroupAccessRulesInputResolvesWhitelistUsers(t *testing.T) {
	db := setupGroupAccessTest(t, `[]`)
	alice := &model.User{Username: "alice", Password: "password-placeholder", AffCode: "group-access-alice"}
	bob := &model.User{Username: "Bob", Password: "password-placeholder", AffCode: "group-access-bob"}
	require.NoError(t, db.Create(alice).Error)
	require.NoError(t, db.Create(bob).Error)

	stored, err := model.NormalizeGroupAccessRulesInput(fmt.Sprintf(
		`[{"group":" svip ","min_topup":50,"users":[{"id":%d},{"username":"alice"},{"id":%d,"username":"renamed"}]}]`,
		bob.Id, alice.Id,
	))
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(
		`[{"group":"svip","min_topup":50,"users":[{"id":%d,"username":"alice"},{"id":%d,"username":"Bob"}]}]`,
		alice.Id, bob.Id,
	), stored)
	require.NoError(t, operation_setting.ValidateGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, stored))

	_, err = model.NormalizeGroupAccessRulesInput(`[{"group":"svip","min_topup":50,"users":[{"username":"ghost"},{"id":9999}]}]`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ghost")
	assert.Contains(t, err.Error(), "9999")
}

func TestLoadGroupAccessRulesKeepsPreviousSnapshotOnInvalidValue(t *testing.T) {
	valid := `[{"group":"svip","min_topup":10,"users":[]}]`
	setupGroupAccessTest(t, valid)

	operation_setting.LoadGroupAccessOption(operation_setting.GroupAccessRulesOptionKey, `[{"group":"svip","min_topup":-1}]`)

	assert.Equal(t, valid, operation_setting.GroupAccessRulesJSON())
	assert.Equal(t, map[string]operation_setting.GroupAccessRequirement{"svip": {MinTopup: 10}}, operation_setting.GetGroupAccessRequirements())
}

func TestCheckPinnedChannelAccess(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupGroupAccessTest(t, `[{"group":"svip","min_topup":50,"users":[]},{"group":"vvip","min_topup":0,"users":[]}]`)
	seedGroupAccessTopUp(t, db, 2, 10, "alipay", common.TopUpStatusSuccess)
	seedGroupAccessTopUp(t, db, 4, 60, "alipay", common.TopUpStatusSuccess)

	cases := []struct {
		name         string
		userId       int
		channelGroup string
		allowed      bool
	}{
		{name: "only gated groups, not qualified", userId: 2, channelGroup: "svip,vvip", allowed: false},
		{name: "a gated group the user qualifies for", userId: 4, channelGroup: "svip,vvip", allowed: true},
		{name: "channel also serves an open group", userId: 2, channelGroup: "default,svip", allowed: true},
		{name: "channel without groups", userId: 2, channelGroup: "", allowed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newGroupAccessContext()
			common.SetContextKey(ctx, constant.ContextKeyGroupAccessSubject, GroupAccessSubject{UserId: tc.userId, Role: common.RoleCommonUser, Group: "default"})
			channel := &model.Channel{Id: 9, Group: tc.channelGroup}

			denial, err := CheckPinnedChannelAccess(ctx, channel)
			require.NoError(t, err)
			message := PinnedChannelAccessMessage(ctx, channel)
			if tc.allowed {
				assert.Nil(t, denial)
				assert.Empty(t, message)
				return
			}
			require.NotNil(t, denial)
			assert.Equal(t, "svip", denial.Group)
			assert.Contains(t, message, "svip")
		})
	}
}

// Groups an administrator denied a user are refused before the recharge gate,
// for every role, and never shown as locked; the own group stays allowed.
func TestCheckGroupAccessRefusesGroupsDeniedToTheUser(t *testing.T) {
	require.NoError(t, i18n.Init())
	setupGroupAccessTest(t, `[{"group":"svip","min_topup":50,"users":[]}]`)
	model.InvalidateUserTopupTotalCache(41)
	stored := model.UserBase{Id: 41, Group: "vvip", AccessRestrictions: `{"denied_groups":["svip","vvip","default"],"denied_models":[]}`}
	deniedGroups := stored.GetAccessRestrictions().DeniedGroups
	member := GroupAccessSubject{UserId: 41, Role: common.RoleCommonUser, Group: "vvip", DeniedGroups: deniedGroups}
	admin := GroupAccessSubject{UserId: 41, Role: common.RoleAdminUser, Group: "vvip", DeniedGroups: deniedGroups}

	for _, tc := range []struct {
		name    string
		subject GroupAccessSubject
		group   string
		denied  bool
	}{
		{"denied ungated group", member, "default", true},
		{"denied gated group", member, "svip", true},
		{"administrators included", admin, "default", true},
		{"own group listed in the stored value", member, "vvip", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newGroupAccessContext()
			denial, err := CheckGroupAccess(ctx, tc.subject, tc.group)
			require.NoError(t, err)
			if !tc.denied {
				assert.Nil(t, denial)
				return
			}
			require.NotNil(t, denial)
			assert.True(t, denial.UserDenied)
			assert.Equal(t, "Your account is not allowed to use group "+tc.group+". Contact the administrator if you need it.", denial.Message(ctx))
		})
	}

	ctx := newGroupAccessContext()
	assert.Equal(t, []string{"vvip"}, FilterGroupsByAccess(ctx, member, []string{"default", "svip", "vvip"}))
	assert.Empty(t, GetLockedUsableGroups(ctx, member, map[string]string{"default": "Default", "svip": "SVIP", "vvip": "VVIP"}))

	// Without per-user restrictions the gate behaves as before.
	unrestricted := GroupAccessSubject{UserId: 41, Role: common.RoleCommonUser, Group: "default"}
	assert.Equal(t, []string{"default", "vvip"}, FilterGroupsByAccess(ctx, unrestricted, []string{"default", "svip", "vvip"}))
	denial, err := CheckGroupAccess(ctx, unrestricted, "svip")
	require.NoError(t, err)
	require.NotNil(t, denial)
	assert.False(t, denial.UserDenied)
	assert.Equal(t, map[string]LockedGroup{"svip": {Desc: "SVIP", Ratio: 2, MinTopup: 50}},
		GetLockedUsableGroups(ctx, unrestricted, map[string]string{"default": "Default", "svip": "SVIP"}))

	// The dashboard subject (playground, token pages) reads the restrictions
	// UserBase.WriteContext stored.
	stored.WriteContext(ctx)
	ctx.Set("id", 41)
	assert.Equal(t, deniedGroups, GroupAccessSubjectFromContext(ctx, "").DeniedGroups)
}

// Channel selection also accepts a name without its reasoning suffix, so a
// rule that matches only that routing name still denies the request.
func TestUserDeniedModelRuleChecksRoutingNames(t *testing.T) {
	require.Equal(t, "o3-mini", ratio_setting.RoutingMatchModelName("o3-mini-high"))
	restrictions := model.UserAccessRestrictions{DeniedModels: []string{"*-mini"}}

	_, direct := model.MatchDeniedModel(restrictions.DeniedModels, "o3-mini-high")
	assert.False(t, direct)
	rule, denied := UserDeniedModelRule(restrictions, "o3-mini-high")
	assert.True(t, denied)
	assert.Equal(t, "*-mini", rule)
	_, denied = UserDeniedModelRule(restrictions, "o3")
	assert.False(t, denied)
	assert.Equal(t, []string{"o3", "gpt-4o"}, FilterUserDeniedModels(restrictions, []string{"o3", "o3-mini", "gpt-4o", "o3-mini-high"}))
}

func TestNormalizeUserAccessRestrictions(t *testing.T) {
	previousGroupRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(previousGroupRatios)) })
	groupRatios := map[string]float64{"default": 1, "vip": 1, "VIP": 1}
	manyGroups := make([]string, 0, 51)
	for i := range 51 {
		name := fmt.Sprintf("g%02d", i)
		groupRatios[name] = 1
		manyGroups = append(manyGroups, name)
	}
	encodedRatios, err := common.Marshal(groupRatios)
	require.NoError(t, err)
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(string(encodedRatios)))
	manyRules := make([]string, 0, 101)
	for i := range 101 {
		manyRules = append(manyRules, fmt.Sprintf("model-%d", i))
	}

	for _, tc := range []struct {
		name        string
		input       model.UserAccessRestrictions
		wantStored  string
		wantMessage string
		wantParams  map[string]any
	}{
		{name: "rules trimmed and deduplicated", input: model.UserAccessRestrictions{DeniedModels: []string{"  claude  ", "Claude", "", "gpt-4*"}},
			wantStored: `{"denied_groups":[],"denied_models":["claude","gpt-4*"]}`},
		{name: "group names are case-sensitive", input: model.UserAccessRestrictions{DeniedGroups: []string{" vip ", "vip", "VIP"}},
			wantStored: `{"denied_groups":["vip","VIP"],"denied_models":[]}`},
		{name: "only blanks", input: model.UserAccessRestrictions{DeniedGroups: []string{" "}, DeniedModels: []string{"", "\t"}}, wantStored: ""},
		{name: "nothing", input: model.UserAccessRestrictions{}, wantStored: ""},
		{name: "auto", input: model.UserAccessRestrictions{DeniedGroups: []string{"auto"}}, wantMessage: "The auto group cannot be denied"},
		{name: "own group", input: model.UserAccessRestrictions{DeniedGroups: []string{"default"}}, wantMessage: "Group {{group}} is the user's own group and cannot be denied. Remove it from the denied groups, or give the user another group", wantParams: map[string]any{"group": "default"}},
		{name: "unknown group", input: model.UserAccessRestrictions{DeniedGroups: []string{"nope"}}, wantMessage: "Group {{group}} does not exist", wantParams: map[string]any{"group": "nope"}},
		{name: "long group name", input: model.UserAccessRestrictions{DeniedGroups: []string{strings.Repeat("g", 65)}},
			wantMessage: "A denied group name can be at most {{max}} characters", wantParams: map[string]any{"max": 64}},
		{name: "invisible character", input: model.UserAccessRestrictions{DeniedModels: []string{"clau\u200bde"}}, wantMessage: "Denied model rules cannot contain control or invisible characters"},
		{name: "control character", input: model.UserAccessRestrictions{DeniedModels: []string{"clau\nde"}}, wantMessage: "Denied model rules cannot contain control or invisible characters"},
		{name: "too many groups", input: model.UserAccessRestrictions{DeniedGroups: manyGroups}, wantMessage: "At most {{max}} denied groups are allowed", wantParams: map[string]any{"max": 50}},
		{name: "too many rules", input: model.UserAccessRestrictions{DeniedModels: manyRules}, wantMessage: "At most {{max}} denied model rules are allowed", wantParams: map[string]any{"max": 100}},
		{name: "long rule", input: model.UserAccessRestrictions{DeniedModels: []string{strings.Repeat("模", 129)}},
			wantMessage: "A denied model rule can be at most {{max}} characters", wantParams: map[string]any{"max": 128}},
		{name: "rule of 128 characters", input: model.UserAccessRestrictions{DeniedModels: []string{strings.Repeat("模", 128)}},
			wantStored: `{"denied_groups":[],"denied_models":["` + strings.Repeat("模", 128) + `"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stored, err := NormalizeUserAccessRestrictions(tc.input, "default")
			if tc.wantMessage == "" {
				require.NoError(t, err)
				assert.Equal(t, tc.wantStored, stored)
				return
			}
			var message *common.Message
			require.ErrorAs(t, err, &message)
			assert.Equal(t, tc.wantMessage, message.Key)
			assert.Equal(t, tc.wantParams, message.Params)
		})
	}

	// The stored JSON must fit a MySQL TEXT column even though the encoder
	// escapes <, > and &.
	escaped := make([]string, 0, 100)
	for i := range 100 {
		escaped = append(escaped, fmt.Sprintf("%03d", i)+strings.Repeat("<", 125))
	}
	_, _, err = NormalizeUserAccessRestrictions(model.UserAccessRestrictions{DeniedModels: escaped}, "default")
	var message *common.Message
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "The usage restrictions are too long", message.Key)
}
