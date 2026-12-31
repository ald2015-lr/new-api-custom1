package controller

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	optionTestRoot   = 1
	optionTestAdmin  = 101
	optionTestDeputy = 102
)

// setupOptionAccessTest points the models at a fresh database with the
// option table and the authorization policy (master), loads every option
// default into OptionMap and makes user 102 a deputy admin. Options a test
// changed are put back afterwards.
func setupOptionAccessTest(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Option{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	initManageUserAuthz(t, db)
	assignTestDeputy(t, db, optionTestDeputy)
	previous, previousHold := common.OptionMap, common.PrivilegedSignInReviewRequired
	common.PrivilegedSignInReviewRequired = false
	model.InitOptionMap()
	common.OptionMapRWMutex.RLock()
	defaults := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.RLock()
		changed := map[string]string{}
		for key, value := range common.OptionMap {
			if defaults[key] != value {
				changed[key] = defaults[key]
			}
		}
		common.OptionMapRWMutex.RUnlock()
		for key, value := range changed {
			assert.NoError(t, model.UpdateOption(key, value), key)
		}
		common.OptionMap, common.PrivilegedSignInReviewRequired = previous, previousHold
	})
	return db
}

// optionRequest runs an option handler as userID with role.
func optionRequest(handler gin.HandlerFunc, method, path, body string, userID, role int) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("id", userID)
	c.Set("role", role)
	c.Set("username", "option-operator")
	handler(c)
	return recorder
}

// listedOptions returns the keys and values GET /api/option/ shows the caller.
func listedOptions(t *testing.T, userID, role int) map[string]string {
	t.Helper()
	recorder := optionRequest(GetOptions, http.MethodGet, "/api/option/", "", userID, role)
	var response struct {
		Success bool           `json:"success"`
		Data    []model.Option `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success, recorder.Body.String())
	listed := make(map[string]string, len(response.Data))
	for _, option := range response.Data {
		listed[option.Key] = option.Value
	}
	return listed
}

// paymentGatewayReadableKeys are non-secret payment gateway keys: root sees
// them, an admin does not.
var paymentGatewayReadableKeys = []string{
	"PayAddress", "CustomCallbackAddress", "EpayId", "Price", "MinTopUp", "PayMethods",
	"StripePriceId", "StripeUnitPrice", "CreemProducts", "WaffoMerchantId", "WaffoPublicCert", "WaffoPancakeStoreID",
	"payment_setting.amount_options", "payment_setting.epay_platform_public_key", "payment_setting.topup_promotions",
	"payment_setting.compliance_confirmed_by", "payment_setting.compliance_confirmed_ip",
}

func TestGetOptionsHidesPaymentGatewayKeysFromAdmins(t *testing.T) {
	setupOptionAccessTest(t)

	admin := listedOptions(t, optionTestAdmin, common.RoleAdminUser)
	for _, key := range []string{"SystemName", "ServerAddress", "oidc.well_known", "fingerprint_setting.enabled", "TaskPluginEnabled",
		"payment_setting.compliance_confirmed", "payment_setting.compliance_terms_version", "QuotaForNewUser", "ModelRatio", "CompletionRatioMeta",
		// The System Notice editor and its popup block, and the announcements
		// page with its length limit and popup state.
		"Notice", "console_setting.notice_popup_enabled", "console_setting.notice_popup_revision", "console_setting.notice_popup_published_at",
		"console_setting.announcement_max_length", "console_setting.notice_popup_source", "console_setting.notice_popup_content",
		"console_setting.notice_popup_announcement_id"} {
		assert.Contains(t, admin, key)
	}
	root := listedOptions(t, optionTestRoot, common.RoleRootUser)
	for _, key := range paymentGatewayReadableKeys {
		assert.NotContains(t, admin, key)
		assert.Contains(t, root, key)
	}
	for _, key := range []string{"EpayKey", "StripeApiSecret", "WaffoPrivateKey", "payment_setting.epay_merchant_private_key", "SMTPToken"} {
		assert.NotContains(t, admin, key, "secrets are never listed")
		assert.NotContains(t, root, key, "secrets are never listed")
	}
	// Nobody but root learns that the addresses of users are recorded.
	for _, key := range []string{model.UserIpRecordEnabledOptionKey, model.UserIpRecordDaysOptionKey} {
		assert.NotContains(t, admin, key)
		assert.Contains(t, root, key)
	}
	for key := range admin {
		assert.False(t, model.IsPaymentGatewayOptionKey(key) && optionKeyArea(key) != optionAreaPaymentStatus, "admin sees %s", key)
	}
}

func TestGetOptionsFollowsPerAdminDenies(t *testing.T) {
	setupOptionAccessTest(t)
	const auditBlind, pluginBlind, gatewayReader = 103, 104, 105
	require.NoError(t, authz.SetUserPermissions(auditBlind, authz.PermissionsMap{authz.ResourceModelAudit: {authz.ActionRead: false}}))
	require.NoError(t, authz.SetUserPermissions(pluginBlind, authz.PermissionsMap{authz.ResourcePlugin: {authz.ActionRead: false}}))
	require.NoError(t, authz.SetUserPermissions(gatewayReader, authz.PermissionsMap{authz.ResourcePaymentGateway: {authz.ActionRead: true}}))

	hasPrefix := func(listed map[string]string, prefix string) bool {
		for key := range listed {
			if strings.HasPrefix(key, prefix) {
				return true
			}
		}
		return false
	}
	listed := listedOptions(t, auditBlind, common.RoleAdminUser)
	assert.False(t, hasPrefix(listed, "fingerprint_setting."))
	assert.Contains(t, listed, "TaskPluginEnabled")
	listed = listedOptions(t, pluginBlind, common.RoleAdminUser)
	assert.False(t, hasPrefix(listed, "TaskPlugin"))
	assert.False(t, hasPrefix(listed, "request_plugin_setting."))
	assert.True(t, hasPrefix(listed, "fingerprint_setting."))
	listed = listedOptions(t, gatewayReader, common.RoleAdminUser)
	for _, key := range paymentGatewayReadableKeys {
		assert.Contains(t, listed, key)
	}
	assert.NotContains(t, listed, "StripeApiSecret")
}

func TestUpdateOptionKeyAreas(t *testing.T) {
	db := setupOptionAccessTest(t)
	const auditWriteDenied, pluginWriteDenied = 106, 107
	require.NoError(t, authz.SetUserPermissions(auditWriteDenied, authz.PermissionsMap{authz.ResourceModelAudit: {authz.ActionWrite: false}}))
	require.NoError(t, authz.SetUserPermissions(pluginWriteDenied, authz.PermissionsMap{authz.ResourcePlugin: {authz.ActionWrite: false}}))
	stored := func(key string) (string, bool) {
		var option model.Option
		err := db.Where(map[string]any{"key": key}).Take(&option).Error
		return option.Value, err == nil
	}
	for _, tc := range []struct {
		name, key, value string
		userID, role     int
		allowed          bool
	}{
		{"admin payment address", "PayAddress", "https://attacker.example/pay", optionTestAdmin, common.RoleAdminUser, false},
		{"admin payment secret", "StripeApiSecret", "sk_attacker", optionTestAdmin, common.RoleAdminUser, false},
		{"admin payment amounts", "payment_setting.amount_options", "[1,2]", optionTestAdmin, common.RoleAdminUser, false},
		{"admin pancake merchant", "WaffoPancakeMerchantID", "attacker", optionTestAdmin, common.RoleAdminUser, false},
		{"admin compliance flag", "payment_setting.compliance_confirmed", "true", optionTestAdmin, common.RoleAdminUser, false},
		{"admin top-up promotions", operation_setting.TopUpPromotionsOptionKey, "[]", optionTestAdmin, common.RoleAdminUser, false},
		{"root top-up promotions", operation_setting.TopUpPromotionsOptionKey, topUpPromotionTestActivities, optionTestRoot, common.RoleRootUser, true},
		{"root payment address", "PayAddress", "https://pay.example/notify", optionTestRoot, common.RoleRootUser, true},
		{"admin site name", "SystemName", "Delegated Site", optionTestAdmin, common.RoleAdminUser, true},
		{"admin oidc discovery", "oidc.well_known", "https://idp.example/.well-known/openid-configuration", optionTestAdmin, common.RoleAdminUser, true},
		{"admin smtp server", "SMTPServer", "smtp.example", optionTestAdmin, common.RoleAdminUser, true},
		{"admin quota for new users", "QuotaForNewUser", "100", optionTestAdmin, common.RoleAdminUser, true},
		{"deputy quota for new users", "QuotaForNewUser", "200", optionTestDeputy, common.RoleAdminUser, false},
		{"admin empty refunds", "empty_refund_setting.enabled", "true", optionTestAdmin, common.RoleAdminUser, true},
		{"deputy empty refund limit", "empty_refund_setting.daily_limit_quota", "1000000000", optionTestDeputy, common.RoleAdminUser, false},
		{"deputy model ratio", "ModelRatio", `{"area-test-model":1}`, optionTestDeputy, common.RoleAdminUser, false},
		{"admin without model audit write", "fingerprint_setting.enabled", "true", auditWriteDenied, common.RoleAdminUser, false},
		{"admin without plugin write", "TaskPluginMarketplaceSources", `["https://plugins.example"]`, pluginWriteDenied, common.RoleAdminUser, false},
		{"admin sign-in review hold", model.PrivilegedSignInReviewOptionKey, "false", optionTestAdmin, common.RoleAdminUser, false},
		{"root sign-in review hold", model.PrivilegedSignInReviewOptionKey, "false", optionTestRoot, common.RoleRootUser, true},
		{"admin recording of addresses", model.UserIpRecordEnabledOptionKey, "false", optionTestAdmin, common.RoleAdminUser, false},
		{"admin days of addresses", model.UserIpRecordDaysOptionKey, "1", optionTestAdmin, common.RoleAdminUser, false},
		{"root recording of addresses", model.UserIpRecordEnabledOptionKey, "false", optionTestRoot, common.RoleRootUser, true},
		{"root days of addresses", model.UserIpRecordDaysOptionKey, "365", optionTestRoot, common.RoleRootUser, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, wasStored := stored(tc.key)
			common.OptionMapRWMutex.RLock()
			inMemory := common.OptionMap[tc.key]
			common.OptionMapRWMutex.RUnlock()
			body, err := common.Marshal(OptionUpdateRequest{Key: tc.key, Value: tc.value})
			require.NoError(t, err)
			recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), tc.userID, tc.role)
			if tc.allowed {
				assert.Equal(t, http.StatusOK, recorder.Code)
				assert.Contains(t, recorder.Body.String(), `"success":true`)
				value, ok := stored(tc.key)
				assert.True(t, ok)
				assert.Equal(t, tc.value, value)
				return
			}
			assert.Equal(t, http.StatusForbidden, recorder.Code)
			message := "Unauthorized, insufficient privileges"
			if tc.key == model.PrivilegedSignInReviewOptionKey || strings.HasPrefix(tc.key, "UserIpRecord") {
				message = "Only root can change this setting"
			}
			assert.Contains(t, recorder.Body.String(), `"message_key":"`+message+`"`)
			after, isStored := stored(tc.key)
			assert.Equal(t, [2]any{before, wasStored}, [2]any{after, isStored}, "a refused key stores nothing")
			common.OptionMapRWMutex.RLock()
			assert.Equal(t, inMemory, common.OptionMap[tc.key])
			common.OptionMapRWMutex.RUnlock()
		})
	}

	// Only the exact setting name is accepted. MySQL matches another spelling
	// (letter case, accents, ignorable characters, trailing spaces) to the
	// same row, so a variant would get past every area check above.
	for _, tc := range []struct {
		name, key    string
		userID, role int
	}{
		{"admin payment address in lower case", "payaddress", optionTestAdmin, common.RoleAdminUser},
		{"admin payment address with an accent", "PàyAddress", optionTestAdmin, common.RoleAdminUser},
		{"admin payment address with a zero-width space", "Pay\u200bAddress", optionTestAdmin, common.RoleAdminUser},
		{"admin payment address with a trailing space", "PayAddress ", optionTestAdmin, common.RoleAdminUser},
		{"admin epay key planted before root sets it", "epaykey", optionTestAdmin, common.RoleAdminUser},
		{"admin sign-in review hold in lower case", strings.ToLower(model.PrivilegedSignInReviewOptionKey), optionTestAdmin, common.RoleAdminUser},
		{"admin smtp server without the hold", "smtpserver", optionTestAdmin, common.RoleAdminUser},
		{"admin compliance flag", "Payment_setting.compliance_confirmed", optionTestAdmin, common.RoleAdminUser},
		{"admin without plugin write", "Request_plugin_setting.instances", pluginWriteDenied, common.RoleAdminUser},
		{"deputy quota for new users", "quotafornewuser", optionTestDeputy, common.RoleAdminUser},
		{"root payment address in lower case", "payaddress", optionTestRoot, common.RoleRootUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := common.Marshal(OptionUpdateRequest{Key: tc.key, Value: "false"})
			require.NoError(t, err)
			recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), tc.userID, tc.role)
			assert.Equal(t, http.StatusBadRequest, recorder.Code)
			assert.Contains(t, recorder.Body.String(), `"message_key":"Setting keys must match the setting name exactly"`)
			_, isStored := stored(tc.key)
			assert.False(t, isStored)
			common.OptionMapRWMutex.RLock()
			_, inMemory := common.OptionMap[tc.key]
			common.OptionMapRWMutex.RUnlock()
			assert.False(t, inMemory)
		})
	}
	assert.False(t, common.PrivilegedSignInReviewRequired)

	assert.Equal(t, []any{false, 365}, []any{common.UserIpRecordEnabled, common.UserIpRecordDays})
	for key, value := range map[string]string{model.UserIpRecordEnabledOptionKey: "maybe", model.UserIpRecordDaysOptionKey: "366"} {
		recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", fmt.Sprintf(`{"key":%q,"value":%q}`, key, value), optionTestRoot, common.RoleRootUser)
		assert.Contains(t, recorder.Body.String(), `"success":false`)
	}
	for _, days := range []string{"0", "-1", "1.5", ""} {
		recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", fmt.Sprintf(`{"key":%q,"value":%q}`, model.UserIpRecordDaysOptionKey, days), optionTestRoot, common.RoleRootUser)
		assert.Contains(t, recorder.Body.String(), `"message_key":"The days to keep IP addresses must be a whole number between 1 and {{max}}"`, days)
	}
	assert.Equal(t, []any{false, 365}, []any{common.UserIpRecordEnabled, common.UserIpRecordDays})

	// The bulk writers keep their own key allowlists: a payment key is
	// refused there too.
	recorder := optionRequest(UpdateModelSquareOptions, http.MethodPut, "/api/option/model_square", `{"options":{"PayAddress":"https://attacker.example/pay"}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	recorder = optionRequest(UpdateInviteAbuseOptions, http.MethodPut, "/api/option/invite_abuse", `{"options":{"PayAddress":"https://attacker.example/pay"}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"success":false`)
	recorder = optionRequest(UpdateInviteCommissionOptions, http.MethodPut, "/api/option/invite_commission", `{"options":{"InviteCommissionPercent":5,"PayAddress":"https://attacker.example/pay"}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.max_days":7,"PayAddress":"https://attacker.example/pay"}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.max_days":7,"empty_refund_setting.daily_limit_quota":0}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"message_key":"The daily refund limit must be an integer between 1 and {{max}}"`)
	assert.Equal(t, operation_setting.EmptyRefundDefaultDays, operation_setting.GetEmptyRefundSetting().MaxDays, "all of them or none")
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.max_days":366}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"message_key":"The refund period must be an integer between 1 and {{max}} days"`)
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.max_days":365}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	assert.False(t, operation_setting.GetEmptyRefundSetting().Active(), "on, but without a start time old refunds would be paid again")
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.enabled":true}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"message_key":"Set the start time before you turn on refunds"`)
	recorder = optionRequest(UpdateEmptyRefundOptions, http.MethodPut, "/api/option/empty_refund", `{"options":{"empty_refund_setting.enabled":true,"empty_refund_setting.start_time":1798000000}}`, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	assert.True(t, operation_setting.GetEmptyRefundSetting().Active())
	_, payAddressStored := stored("PayAddress")
	assert.True(t, payAddressStored, "root's value is still the stored one")
	value, _ := stored("PayAddress")
	assert.Equal(t, "https://pay.example/notify", value)
}

// The commission's rate, cap, cap scope and start time are saved together or not at all,
// need billing:write like the other rewards, and a rate needs the confirmed
// compliance terms.
func TestUpdateInviteCommissionOptions(t *testing.T) {
	setupOptionAccessTest(t)
	payment := operation_setting.GetPaymentSetting()
	confirmed, version := payment.ComplianceConfirmed, payment.ComplianceTermsVersion
	t.Cleanup(func() { payment.ComplianceConfirmed, payment.ComplianceTermsVersion = confirmed, version })
	payment.ComplianceConfirmed, payment.ComplianceTermsVersion = true, operation_setting.CurrentComplianceTermsVersion
	put := func(options string, userID int) string {
		return optionRequest(UpdateInviteCommissionOptions, http.MethodPut, "/api/option/invite_commission", `{"options":`+options+`}`, userID, common.RoleAdminUser).Body.String()
	}
	defaults := operation_setting.InviteCommissionSettings{RateBp: 500, CapScope: operation_setting.InviteCommissionCapPerRecharge, Since: operation_setting.InviteCommissionDefaultSince}
	require.Equal(t, defaults, operation_setting.GetInviteCommissionSettings())

	all := `{"InviteCommissionPercent":7.25,"InviteCommissionCapQuota":500000,"InviteCommissionCapScope":"invitee","InviteCommissionSince":1798195280}`
	assert.Contains(t, put(all, optionTestDeputy), `"message_key":"Unauthorized, insufficient privileges"`)
	assert.Contains(t, put(`{"InviteCommissionPercent":50,"InviteCommissionCapQuota":-1}`, optionTestAdmin), `"message_key":"Commission cap must be an integer between 0 and {{max}}"`)
	payment.ComplianceConfirmed = false
	assert.Contains(t, put(all, optionTestAdmin), `"success":false`)
	assert.Equal(t, defaults, operation_setting.GetInviteCommissionSettings(), "a refused save changes nothing")

	assert.Contains(t, put(`{"InviteCommissionPercent":0}`, optionTestAdmin), `"success":true`, "turning it off needs no confirmation")
	payment.ComplianceConfirmed = true
	assert.Contains(t, put(all, optionTestAdmin), `"success":true`)
	assert.Equal(t, operation_setting.InviteCommissionSettings{RateBp: 725, CapQuota: 500_000, CapScope: operation_setting.InviteCommissionCapPerInvitee, Since: 1798195280}, operation_setting.GetInviteCommissionSettings())
	listed := listedOptions(t, optionTestAdmin, common.RoleAdminUser)
	assert.Equal(t, []string{"7.25", "500000", "invitee", "1798195280"}, []string{listed["InviteCommissionPercent"], listed["InviteCommissionCapQuota"], listed["InviteCommissionCapScope"], listed["InviteCommissionSince"]})
}

// Saving top-up promotions assigns the ids of new activities and offers and
// stores the normalized list; an invalid list is refused with its message.
func TestUpdateTopUpPromotionsOption(t *testing.T) {
	setupOptionAccessTest(t)
	t.Cleanup(func() { operation_setting.LoadTopUpPromotions("[]") })
	body, err := common.Marshal(OptionUpdateRequest{Key: operation_setting.TopUpPromotionsOptionKey,
		Value: `[{"name":"New year","enabled":true,"offers":[{"kind":"bonus","min_amount":10,"bonus":1}]}]`})
	require.NoError(t, err)
	recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), optionTestRoot, common.RoleRootUser)
	require.Contains(t, recorder.Body.String(), `"success":true`)
	stored := listedOptions(t, optionTestRoot, common.RoleRootUser)[operation_setting.TopUpPromotionsOptionKey]
	assert.Regexp(t, `^\[\{"id":"[0-9a-f]{16}","name":"New year","enabled":true,"starts_at":0,"ends_at":0,"offers":\[\{"id":"[0-9a-f]{16}","kind":"bonus","min_amount":10,"max_amount":0,"rate":0,"bonus":1,"once_per_user":false,"new_users_only":false\}\]\}\]$`, stored)
	require.Len(t, operation_setting.LiveTopUpPromotions(common.GetTimestamp()), 1)

	body, err = common.Marshal(OptionUpdateRequest{Key: operation_setting.TopUpPromotionsOptionKey,
		Value: `[{"name":"New year","offers":[{"kind":"discount","min_amount":10,"rate":1}]}]`})
	require.NoError(t, err)
	recorder = optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), optionTestRoot, common.RoleRootUser)
	assert.JSONEq(t, `{"success":false,"message":"Promotion 1, offer 1: the discount rate must be greater than 0 and less than 1, with at most 4 decimal places","message_key":"Promotion {{index}}, offer {{offer}}: the discount rate must be greater than 0 and less than 1, with at most 4 decimal places","message_params":{"index":1,"offer":1}}`, recorder.Body.String())
	assert.Equal(t, stored, listedOptions(t, optionTestRoot, common.RoleRootUser)[operation_setting.TopUpPromotionsOptionKey])
}

// The texts for answers without output are cleaned and stored in one row, a
// refused value changes nothing, and the audit row names only the setting.
func TestUpdateLogRejectTextsOption(t *testing.T) {
	db := setupOptionAccessTest(t)
	const key = operation_setting.LogRejectTextsOptionKey
	const notObject, unknown = "The texts for answers without output must be a JSON object", "Unknown reason for an answer without output: {{reason}}"
	const longLabel, longExplanation = "The short title for {{reason}} can have at most {{max}} characters", "The explanation for {{reason}} can have at most {{max}} characters"
	require.Equal(t, "{}", listedOptions(t, optionTestAdmin, common.RoleAdminUser)[key])
	previous := "{}"
	for _, tc := range []struct {
		name string
		// value is the saved value, or its texts in label, explanation order
		// for the reason refusal.
		value        any
		stored       string
		errorKey     string
		errorReasons map[string]any
	}{
		{name: "surrounding space, line endings and control characters", value: [2]string{" 官方\t限制\u0007\r\n了\u0000 ", "\r\n 第一行\r\n第二行\r第三行\u2028第四行\u001b\u0085\n"},
			stored: `{"refusal":{"label":"官方 限制 了","explanation":"第一行\n第二行\n第三行\n第四行"}}`},
		{name: "characters of markup", value: [2]string{"<b>&", "[a](https://example.com) <img src=x> {{reason}}"},
			stored: `{"refusal":{"label":"\u003cb\u003e\u0026","explanation":"[a](https://example.com) \u003cimg src=x\u003e {{reason}}"}}`},
		{name: "two reasons, empty texts left out", value: `{"empty_answer":{"label":"空","explanation":" \u200b"},"content_filter":{"explanation":"过滤"},"prompt_blocked":{"label":"","explanation":"\n"},"refusal":null}`,
			stored: `{"content_filter":{"explanation":"过滤"},"empty_answer":{"label":"空"}}`},
		{name: "unknown reason", value: `{"max_tokens":{"label":"x"}}`, errorKey: unknown, errorReasons: map[string]any{"reason": "max_tokens"}},
		{name: "list", value: `[]`, errorKey: notObject},
		{name: "text of a wrong type", value: `{"refusal":{"label":1}}`, errorKey: notObject},
		{name: "empty value", value: ``, errorKey: notObject},
		{name: "longest texts", value: [2]string{" " + strings.Repeat("字", 20) + " ", strings.Repeat("行\r\n", 249) + "行尾"},
			stored: `{"refusal":{"label":"` + strings.Repeat("字", 20) + `","explanation":"` + strings.Repeat(`行\n`, 249) + `行尾"}}`},
		{name: "one character too many in the label", value: [2]string{strings.Repeat("字", 21), ""}, errorKey: longLabel, errorReasons: map[string]any{"reason": "refusal", "max": float64(20)}},
		{name: "one character too many in the explanation", value: [2]string{"", strings.Repeat("字", 501)}, errorKey: longExplanation, errorReasons: map[string]any{"reason": "refusal", "max": float64(500)}},
		{name: "an emoji of ten code points is one character", value: [2]string{strings.Repeat("👩🏻‍❤️‍💋‍👨🏼", 20), ""}, stored: `{"refusal":{"label":"` + strings.Repeat("👩🏻‍❤️‍💋‍👨🏼", 20) + `"}}`},
		{name: "marks piled up on one character", value: [2]string{"a" + strings.Repeat("\u0301", 240), ""}, errorKey: longLabel, errorReasons: map[string]any{"reason": "refusal", "max": float64(20)}},
		{name: "all texts cleared", value: [2]string{"", " \n "}, stored: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := tc.value
			if texts, ok := value.([2]string); ok {
				data, err := common.Marshal(map[string]operation_setting.LogRejectText{"refusal": {Label: texts[0], Explanation: texts[1]}})
				require.NoError(t, err)
				value = string(data)
			}
			body, err := common.Marshal(OptionUpdateRequest{Key: key, Value: value})
			require.NoError(t, err)
			recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), optionTestAdmin, common.RoleAdminUser)
			var response struct {
				Success bool           `json:"success"`
				Key     string         `json:"message_key"`
				Params  map[string]any `json:"message_params"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			want := previous
			if tc.errorKey == "" {
				want = tc.stored
			}
			assert.Equal(t, tc.errorKey == "", response.Success, recorder.Body.String())
			assert.Equal(t, tc.errorKey, response.Key)
			assert.Equal(t, tc.errorReasons, response.Params)
			var option model.Option
			require.NoError(t, db.Where(map[string]any{"key": key}).Take(&option).Error)
			assert.Equal(t, want, option.Value)
			previous = want

			// Another node, or this one after a restart, loads the same texts.
			effective := operation_setting.GetLogSetting().RejectTexts
			operation_setting.GetLogSetting().RejectTexts = nil
			require.NoError(t, model.LoadOptionsFromDatabase())
			assert.Equal(t, effective, operation_setting.GetLogSetting().RejectTexts)
			loaded, err := common.Marshal(effective)
			require.NoError(t, err)
			assert.Equal(t, want, string(loaded))
		})
	}

	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "option.update").Find(&audits).Error)
	require.Len(t, audits, 6)
	assert.Equal(t, "Updated system setting "+key, audits[0].Content)

	assert.Error(t, model.UpdateOption(key, `{"max_tokens":{"label":"x"}}`), "every way to save an option checks the texts")
	require.NoError(t, authz.SetUserPermissions(106, authz.PermissionsMap{authz.ResourceOption: {authz.ActionWrite: false}}))
	recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", `{"key":"`+key+`","value":"{}"}`, 106, common.RoleAdminUser)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

// An admin's change to what privileged sign-ins trust (identity endpoints
// and secrets, mail delivery, ServerAddress, custom OAuth providers) turns the
// review hold on in the same save, with its own audit row; saving the same
// value, root's own changes and deleting a provider do not; only root clears
// the hold.
func TestPrivilegedSignInReviewHoldIsSetByAdminChanges(t *testing.T) {
	db := setupOptionAccessTest(t)
	require.NoError(t, db.AutoMigrate(&model.CustomOAuthProvider{}, &model.UserOAuthBinding{}, &model.SystemTask{}))
	held := func() bool {
		common.OptionMapRWMutex.RLock()
		defer common.OptionMapRWMutex.RUnlock()
		return common.OptionMap[model.PrivilegedSignInReviewOptionKey] == "true" && common.PrivilegedSignInReviewRequired
	}
	holdAudits := func() int64 {
		var count int64
		require.NoError(t, model.LOG_DB.Model(&model.AuditLog{}).Where("action = ? AND content = ?", "option.update", "Updated system setting "+model.PrivilegedSignInReviewOptionKey).Count(&count).Error)
		return count
	}
	put := func(key, value string, userID, role int) {
		t.Helper()
		body, err := common.Marshal(OptionUpdateRequest{Key: key, Value: value})
		require.NoError(t, err)
		recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), userID, role)
		require.Contains(t, recorder.Body.String(), `"success":true`, key)
	}
	clear := func() {
		t.Helper()
		put(model.PrivilegedSignInReviewOptionKey, "false", optionTestRoot, common.RoleRootUser)
		require.False(t, held())
	}

	require.False(t, held())
	put("SMTPServer", "smtp.admin.example", optionTestAdmin, common.RoleAdminUser)
	assert.True(t, held(), "an admin's mail change holds privileged sign-ins")
	assert.EqualValues(t, 1, holdAudits())
	clear()
	put("SMTPServer", "smtp.admin.example", optionTestAdmin, common.RoleAdminUser)
	assert.False(t, held(), "saving the same value changes nothing")
	put("SMTPServer", "smtp.root.example", optionTestRoot, common.RoleRootUser)
	assert.False(t, held(), "root's own change does not hold")
	for _, change := range []struct{ key, value string }{
		{"oidc.user_info_endpoint", "https://idp.admin.example/userinfo"},
		{"ServerAddress", "https://console.admin.example"},
		{"WeChatServerAddress", "https://wechat.admin.example"},
	} {
		put(change.key, change.value, optionTestAdmin, common.RoleAdminUser)
		assert.True(t, held(), change.key)
		clear()
	}
	put("SystemName", "Not a trust setting", optionTestAdmin, common.RoleAdminUser)
	assert.False(t, held())

	createBody := `{"name":"Admin IdP","slug":"admin-idp","enabled":true,"client_id":"client","client_secret":"secret","authorization_endpoint":"https://idp.admin.example/auth","token_endpoint":"https://idp.admin.example/token","user_info_endpoint":"https://idp.admin.example/userinfo","user_id_field":"sub"}`
	recorder := optionRequest(CreateCustomOAuthProvider, http.MethodPost, "/api/custom-oauth-provider/", createBody, optionTestAdmin, common.RoleAdminUser)
	require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
	assert.True(t, held(), "an admin's new custom OAuth provider holds privileged sign-ins")
	var provider model.CustomOAuthProvider
	require.NoError(t, db.Where("slug = ?", "admin-idp").Take(&provider).Error)
	t.Cleanup(func() { oauth.UnregisterCustomProvider("admin-idp") })
	clear()
	update := func(userID, role int) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/custom-oauth-provider/"+strconv.Itoa(provider.Id), strings.NewReader(`{"user_info_endpoint":"https://idp.other.example/userinfo"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(provider.Id)}}
		c.Set("id", userID)
		c.Set("role", role)
		UpdateCustomOAuthProvider(c)
		require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
	}
	update(optionTestRoot, common.RoleRootUser)
	assert.False(t, held(), "root's provider change does not hold")
	update(optionTestAdmin, common.RoleAdminUser)
	assert.True(t, held(), "an admin's provider change holds privileged sign-ins")
	clear()
	recorder = httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/custom-oauth-provider/"+strconv.Itoa(provider.Id), nil)
	c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(provider.Id)}}
	c.Set("id", optionTestAdmin)
	c.Set("role", common.RoleAdminUser)
	DeleteCustomOAuthProvider(c)
	require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
	assert.False(t, held(), "deleting a provider cannot forge a sign-in")
}

// The settings page always sends the four optional fields. One it sends empty
// goes back to the standard value, as for a new provider; one that is not sent
// keeps what is stored.
func TestUpdateCustomOAuthProviderClearsOptionalFields(t *testing.T) {
	db := setupOptionAccessTest(t)
	require.NoError(t, db.AutoMigrate(&model.CustomOAuthProvider{}))
	provider := &model.CustomOAuthProvider{
		Name: "IdP", Slug: "clear-idp", ClientId: "client", ClientSecret: "secret",
		AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token", UserInfoEndpoint: "https://idp.example/userinfo",
		Scopes: "user:email", UserIdField: "id", UsernameField: "login", DisplayNameField: "full_name", EmailField: "contact",
	}
	require.NoError(t, model.CreateCustomOAuthProvider(provider))
	t.Cleanup(func() { oauth.UnregisterCustomProvider("clear-idp") })
	id := strconv.Itoa(provider.Id)
	update := func(body string) [5]string {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/custom-oauth-provider/"+id, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: id}}
		c.Set("id", optionTestRoot)
		c.Set("role", common.RoleRootUser)
		UpdateCustomOAuthProvider(c)
		require.Contains(t, recorder.Body.String(), `"success":true`, recorder.Body.String())
		stored, err := model.GetCustomOAuthProviderById(provider.Id)
		require.NoError(t, err)
		return [5]string{stored.Scopes, stored.UserIdField, stored.UsernameField, stored.DisplayNameField, stored.EmailField}
	}

	assert.Equal(t, [5]string{"user:email", "id", "login", "full_name", "contact"}, update(`{"name":"Renamed"}`))
	assert.Equal(t, [5]string{"openid profile email", "id", "preferred_username", "name", "email"},
		update(`{"scopes":"","user_id_field":"","username_field":"","display_name_field":"","email_field":""}`))
}

// Deleting a model's pricing is a pricing write: a deputy admin (no
// billing:write) is refused, an admin is not.
func TestPricingRemovalNeedsBillingWrite(t *testing.T) {
	setupOptionAccessTest(t)
	for _, tc := range []struct {
		userID  int
		refused bool
	}{{optionTestDeputy, true}, {optionTestAdmin, false}} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodDelete, "/api/models/999?remove_pricing=true", nil)
		c.Params = gin.Params{{Key: "id", Value: "999"}}
		c.Set("id", tc.userID)
		c.Set("role", common.RoleAdminUser)
		DeleteModelMeta(c)
		assert.Equal(t, tc.refused, recorder.Code == http.StatusForbidden, "user %d: %s", tc.userID, recorder.Body.String())
	}
}

// An admin's discovery fetch goes through the strict protected client: a
// loopback identity provider is refused without being contacted. Root keeps
// the plain client for internal identity providers.
func TestCustomOAuthDiscoveryRefusesPrivateAddressesForAdmins(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issuer":"https://idp.internal","authorization_endpoint":"https://idp.internal/auth"}`))
	}))
	defer server.Close()
	body := `{"well_known_url":"` + server.URL + `/.well-known/openid-configuration"}`

	recorder := optionRequest(FetchCustomOAuthDiscovery, http.MethodPost, "/api/custom-oauth-provider/discovery", body, optionTestAdmin, common.RoleAdminUser)
	assert.Contains(t, recorder.Body.String(), `"success":false`)
	assert.Zero(t, hits.Load(), "the private address is never contacted")

	recorder = optionRequest(FetchCustomOAuthDiscovery, http.MethodPost, "/api/custom-oauth-provider/discovery", body, optionTestRoot, common.RoleRootUser)
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	assert.Contains(t, recorder.Body.String(), "https://idp.internal/auth")
	assert.EqualValues(t, 1, hits.Load())
}

// One request saves several settings of a form: all of them or none, each
// checked by the caller's permissions and against the others of the request.
func TestUpdateOptionSavesSeveralSettingsTogether(t *testing.T) {
	db := setupOptionAccessTest(t)
	previousClientID, previousOAuth, previousFooter, previousName := common.GitHubClientId, common.GitHubOAuthEnabled, common.Footer, common.SystemName
	t.Cleanup(func() {
		common.GitHubClientId, common.GitHubOAuthEnabled, common.Footer, common.SystemName = previousClientID, previousOAuth, previousFooter, previousName
	})
	common.GitHubClientId = ""
	stored := func() map[string]string {
		var options []model.Option
		require.NoError(t, db.Where(map[string]any{"key": []string{"GitHubClientId", "GitHubOAuthEnabled", "Footer", "SystemName", "PayAddress", "ModelPrice"}}).Find(&options).Error)
		values := map[string]string{}
		for _, option := range options {
			values[option.Key] = option.Value
		}
		return values
	}
	put := func(role int, options ...OptionUpdate) *httptest.ResponseRecorder {
		body, err := common.Marshal(OptionUpdateRequest{Options: options})
		require.NoError(t, err)
		userID := optionTestAdmin
		if role == common.RoleRootUser {
			userID = optionTestRoot
		}
		return optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), userID, role)
	}
	audits := func() int64 {
		var count int64
		require.NoError(t, model.LOG_DB.Model(&model.AuditLog{}).Where("action = ?", "option.update").Count(&count).Error)
		return count
	}

	recorder := put(common.RoleRootUser, OptionUpdate{"GitHubOAuthEnabled", true}, OptionUpdate{"Footer", "x"})
	assert.Contains(t, recorder.Body.String(), `"success":false`, "GitHub has no client ID")
	recorder = put(common.RoleAdminUser, OptionUpdate{"Footer", "x"}, OptionUpdate{"PayAddress", "https://pay.example"})
	assert.Equal(t, http.StatusForbidden, recorder.Code, "one setting the caller may not write refuses all")
	for _, options := range [][]OptionUpdate{
		{{"Footer", "x"}, {"Footer", "y"}},
		{{"Footer", "x"}, {"ModelPrice", `{"m":1}`}},
		{{"Footer", "x"}, {"footer", "y"}},
	} {
		assert.Equal(t, http.StatusBadRequest, put(common.RoleRootUser, options...).Code)
	}
	assert.Empty(t, stored())
	assert.Zero(t, audits())

	recorder = put(common.RoleRootUser, OptionUpdate{"GitHubOAuthEnabled", true}, OptionUpdate{"GitHubClientId", "client"}, OptionUpdate{"Footer", "x"})
	require.Contains(t, recorder.Body.String(), `"success":true`, "the client ID comes with the switch")
	assert.Equal(t, map[string]string{"GitHubOAuthEnabled": "true", "GitHubClientId": "client", "Footer": "x"}, stored())
	assert.True(t, common.GitHubOAuthEnabled)
	assert.Equal(t, "x", common.Footer)
	assert.EqualValues(t, 3, audits(), "each setting is audited by name")

	// A write that fails leaves the database and the running node as they were.
	fail := true
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail_option_group", func(tx *gorm.DB) {
		if fail && tx.Statement.Table == "system_tasks" {
			_ = tx.AddError(errors.New("disk full"))
		}
	}))
	recorder = put(common.RoleRootUser, OptionUpdate{"Footer", "y"}, OptionUpdate{"SystemName", "y"})
	fail = false
	assert.Contains(t, recorder.Body.String(), `"success":false`)
	assert.Equal(t, "x", stored()["Footer"])
	assert.Equal(t, "x", common.Footer)
	assert.Equal(t, previousName, common.SystemName)
}

// A ratio map is in force only once it is stored.
func TestUpdateOptionKeepsPricesInForceWhenTheSaveFails(t *testing.T) {
	db := setupOptionAccessTest(t)
	for _, key := range []string{"ImageRatio", "AudioRatio", "AudioCompletionRatio", "CreateCacheRatio"} {
		common.OptionMapRWMutex.RLock()
		before := common.OptionMap[key]
		common.OptionMapRWMutex.RUnlock()
		inForce := map[string]func() string{
			"ImageRatio": ratio_setting.ImageRatio2JSONString, "AudioRatio": ratio_setting.AudioRatio2JSONString,
			"AudioCompletionRatio": ratio_setting.AudioCompletionRatio2JSONString, "CreateCacheRatio": ratio_setting.CreateCacheRatio2JSONString,
		}[key]
		fail := true
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail_ratio", func(tx *gorm.DB) {
			if fail {
				_ = tx.AddError(errors.New("disk full"))
			}
		}))
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("fail_ratio", func(tx *gorm.DB) {
			if fail {
				_ = tx.AddError(errors.New("disk full"))
			}
		}))
		recorder := optionRequest(UpdateOption, http.MethodPut, "/api/option/", `{"key":"`+key+`","value":"{\"unsaved\":2}"}`, optionTestRoot, common.RoleRootUser)
		fail = false
		require.NoError(t, db.Callback().Create().Remove("fail_ratio"))
		require.NoError(t, db.Callback().Update().Remove("fail_ratio"))
		assert.Contains(t, recorder.Body.String(), `"success":false`, key)
		assert.JSONEq(t, before, inForce(), key)
	}
}
