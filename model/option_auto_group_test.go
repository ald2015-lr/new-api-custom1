package model

import (
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateOptionValueRejectsInvalidMaxTokenAutoGroups(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "1.5", "invalid"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue("MaxTokenAutoGroups", value))
		})
	}
	require.NoError(t, validateOptionValue("MaxTokenAutoGroups", "999999"))
}

func TestValidateOptionValueRejectsPingIntervalOutsideRange(t *testing.T) {
	const key = "general_setting.ping_interval_seconds"
	for _, value := range []string{"", "0", "-1", "3601", "1.5", "ten"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue(key, value))
		})
	}
	for _, value := range []string{"1", "10", "3600"} {
		require.NoError(t, validateOptionValue(key, value))
	}
}

// An interval that is no number of minutes would make the dashboard data
// updater save without a pause.
func TestValidateOptionValueRejectsDataExportIntervalOutsideRange(t *testing.T) {
	for _, value := range []string{"", "0", "-5", "1441", "200000000", "1.5", "ten"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue("DataExportInterval", value))
		})
	}
	for _, value := range []string{"1", "5", "1440"} {
		require.NoError(t, validateOptionValue("DataExportInterval", value))
	}
}

func TestValidateOptionValueGroupAccessRules(t *testing.T) {
	const key = "group_access_setting.rules"
	for name, value := range map[string]string{
		"not an array":     `{"group":"svip"}`,
		"empty group":      `[{"group":" ","min_topup":1}]`,
		"auto group":       `[{"group":"auto","min_topup":1}]`,
		"duplicate group":  `[{"group":"svip","min_topup":1},{"group":"svip","min_topup":2}]`,
		"negative minimum": `[{"group":"svip","min_topup":-1}]`,
		"minimum too high": `[{"group":"svip","min_topup":1000000001}]`,
		"unresolved user":  `[{"group":"svip","min_topup":1,"users":[{"username":"alice"}]}]`,
		"zero user id":     `[{"group":"svip","min_topup":1,"users":[{"id":0,"username":"alice"}]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, validateOptionValue(key, value))
		})
	}
	require.NoError(t, validateOptionValue(key, `[{"group":"svip","min_topup":0,"users":[{"id":3,"username":"alice"}]}]`))
	require.NoError(t, validateOptionValue(key, `[]`))
	assert.Error(t, validateOptionValue("group_access_setting.count_redemption", "yes"))
	require.NoError(t, validateOptionValue("group_access_setting.count_redemption", "false"))
}

func TestValidateOptionValueModelSquareSetting(t *testing.T) {
	const key = "model_square_setting.variant_rules"
	rules := make([]operation_setting.ModelVariantRule, 101)
	for i := range rules {
		rules[i] = operation_setting.ModelVariantRule{Suffix: fmt.Sprintf("-v%d", i), Label: "v"}
	}
	tooMany, err := common.Marshal(rules)
	require.NoError(t, err)
	maxRules, err := common.Marshal(rules[:100])
	require.NoError(t, err)

	for name, value := range map[string]string{
		"empty value":          "",
		"null":                 "null",
		"not an array":         `{"suffix":"-high","label":"high"}`,
		"rule not an object":   `["-high"]`,
		"empty suffix":         `[{"suffix":"","label":"high"}]`,
		"suffix with space":    `[{"suffix":"-thinking high","label":"high"}]`,
		"suffix too long":      `[{"suffix":"-` + strings.Repeat("a", 64) + `","label":"a"}]`,
		"duplicate suffix":     `[{"suffix":"-high","label":"high"},{"suffix":"-high","label":"高"}]`,
		"blank label":          `[{"suffix":"-high","label":"  "}]`,
		"label too long":       `[{"suffix":"-high","label":"` + strings.Repeat("高", 65) + `"}]`,
		"description too long": `[{"suffix":"-high","label":"high","description":"` + strings.Repeat("思", 201) + `"}]`,
		"too many rules":       string(tooMany),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, validateOptionValue(key, value))
		})
	}
	for _, value := range []string{
		`[]`,
		`[{"suffix":"-high","label":"high"}]`,
		`[{"suffix":"-` + strings.Repeat("a", 63) + `","label":"` + strings.Repeat("高", 64) + `","description":"` + strings.Repeat("思", 200) + `"}]`,
		string(maxRules),
		config.GlobalConfig.ExportAllConfigs()[key],
	} {
		require.NoError(t, validateOptionValue(key, value))
	}
	for _, switchKey := range []string{
		"model_square_setting.variant_grouping_enabled",
		"model_square_setting.version_spelling_fold_enabled",
		"model_square_setting.snapshot_fold_enabled",
		"model_square_setting.show_group_filter",
		"model_square_setting.show_vendor_filter",
		"model_square_setting.show_tag_filter",
		"model_square_setting.show_quota_type_filter",
		"model_square_setting.show_endpoint_type_filter",
	} {
		assert.Error(t, validateOptionValue(switchKey, "yes"), switchKey)
		assert.Error(t, validateOptionValue(switchKey, ""), switchKey)
		require.NoError(t, validateOptionValue(switchKey, "false"), switchKey)
		require.NoError(t, validateOptionValue(switchKey, "true"), switchKey)
		require.NoError(t, validateOptionValue(switchKey, config.GlobalConfig.ExportAllConfigs()[switchKey]), switchKey)
	}
	assert.EqualError(t, validateOptionValue(operation_setting.ModelSquareShowTagFilterOptionKey, "yes"), "是否显示模型标签筛选必须是 true 或 false")
}

func TestValidateOptionValueModelSquareFamilyBases(t *testing.T) {
	const key = operation_setting.ModelSquareFamilyBasesOptionKey
	bases := make([]string, 501)
	for i := range bases {
		bases[i] = fmt.Sprintf("model-%d", i)
	}
	tooMany, err := common.Marshal(bases)
	require.NoError(t, err)
	maxBases, err := common.Marshal(bases[:500])
	require.NoError(t, err)

	for name, value := range map[string]string{
		"empty value":     "",
		"null":            "null",
		"not an array":    `"gemini-4-argon"`,
		"not strings":     `[{"base":"gemini-4-argon"}]`,
		"empty base":      `[""]`,
		"base with space": `["gemini 4"]`,
		"line tag":        `["[按次]gemini-4-argon"]`,
		"trailing dash":   `["gemini-4-argon-"]`,
		"too long":        `["` + strings.Repeat("a", 129) + `"]`,
		"duplicate":       `["gemini-4-argon","gemini-4-argon"]`,
		"too many":        string(tooMany),
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, validateOptionValue(key, value))
		})
	}
	for _, value := range []string{
		`[]`,
		`["gemini-4-argon","gemini-4"]`,
		`["` + strings.Repeat("模", 128) + `"]`,
		string(maxBases),
		config.GlobalConfig.ExportAllConfigs()[key],
	} {
		require.NoError(t, validateOptionValue(key, value))
	}
}

func TestUpdateOptionMapAppliesModelSquareSetting(t *testing.T) {
	const enabledKey = operation_setting.ModelSquareVariantGroupingEnabledOptionKey
	const rulesKey = operation_setting.ModelSquareVariantRulesOptionKey
	const basesKey = operation_setting.ModelSquareFamilyBasesOptionKey
	const rules = `[{"suffix":"-fast","label":"fast"}]`
	const bases = `["gemini-4-argon"]`
	switches := map[string]string{
		enabledKey: "false",
		operation_setting.ModelSquareVersionSpellingFoldOptionKey:    "false",
		operation_setting.ModelSquareSnapshotFoldOptionKey:           "false",
		operation_setting.ModelSquareShowGroupFilterOptionKey:        "false",
		operation_setting.ModelSquareShowVendorFilterOptionKey:       "true",
		operation_setting.ModelSquareShowTagFilterOptionKey:          "true",
		operation_setting.ModelSquareShowQuotaTypeFilterOptionKey:    "false",
		operation_setting.ModelSquareShowEndpointTypeFilterOptionKey: "true",
	}
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	previousConfig := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		common.OptionMap = originalMap
		for key := range switches {
			operation_setting.LoadModelSquareOption(key, previousConfig[key])
		}
		operation_setting.LoadModelSquareOption(rulesKey, previousConfig[rulesKey])
		operation_setting.LoadModelSquareOption(basesKey, previousConfig[basesKey])
	})

	for key, value := range switches {
		require.NoError(t, updateOptionMap(key, value))
	}
	require.NoError(t, updateOptionMap(rulesKey, rules))
	require.NoError(t, updateOptionMap(basesKey, bases))

	assert.Equal(t, operation_setting.ModelSquareDisplay{
		VariantGroupingEnabled:     false,
		VersionSpellingFoldEnabled: false,
		SnapshotFoldEnabled:        false,
		VariantRules:               []operation_setting.ModelVariantRule{{Suffix: "-fast", Label: "fast"}},
		FamilyBases:                []string{"gemini-4-argon"},
		FilterSections:             operation_setting.ModelSquareFilterSections{Groups: false, Vendors: true, Tags: true, QuotaTypes: false, EndpointTypes: true},
	}, operation_setting.GetModelSquareDisplay())
	exported := config.GlobalConfig.ExportAllConfigs()
	assert.Equal(t, rules, exported[rulesKey])
	assert.Equal(t, bases, exported[basesKey])
	for key, value := range switches {
		assert.Equal(t, value, exported[key], key)
		assert.Equal(t, value, common.OptionMap[key], key)
	}
}

// PUT /api/option/ stores a model square switch as sent ("T", "False", "0"
// …). The option map, which GET /api/option/ returns and the settings page
// reads (only "true" and "1" are on), must hold the state the model square
// applies, so the card shows the switch as it works.
func TestUpdateOptionMapReadsModelSquareSwitchesBackAsTrueOrFalse(t *testing.T) {
	const tagKey = operation_setting.ModelSquareShowTagFilterOptionKey
	const groupingKey = operation_setting.ModelSquareVariantGroupingEnabledOptionKey
	applied := map[string]func(operation_setting.ModelSquareDisplay) bool{
		tagKey:      func(d operation_setting.ModelSquareDisplay) bool { return d.FilterSections.Tags },
		groupingKey: func(d operation_setting.ModelSquareDisplay) bool { return d.VariantGroupingEnabled },
	}
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	previousConfig := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		common.OptionMap = originalMap
		for key := range applied {
			operation_setting.LoadModelSquareOption(key, previousConfig[key])
		}
	})

	for _, tc := range []struct{ key, value, want string }{
		{tagKey, "T", "true"},
		{tagKey, "False", "false"},
		{tagKey, "1", "true"},
		{groupingKey, "f", "false"},
		{groupingKey, "TRUE", "true"},
		{groupingKey, "0", "false"},
		// A row the validator would refuse (stored by hand or by an older
		// release) reads back as the default the model square applies.
		{tagKey, "yes", "false"},
		{groupingKey, "on", "true"},
	} {
		require.NoError(t, updateOptionMap(tc.key, tc.value))
		assert.Equal(t, tc.want, common.OptionMap[tc.key], "%s=%q", tc.key, tc.value)
		assert.Equal(t, tc.want, config.GlobalConfig.ExportAllConfigs()[tc.key], "%s=%q", tc.key, tc.value)
		assert.Equal(t, tc.want == "true", applied[tc.key](operation_setting.GetModelSquareDisplay()), "%s=%q", tc.key, tc.value)
	}
}

// Every node reloads the stored rows (at start and in SyncOptions): a switch
// row stored as sent reads back as "true" or "false" there too.
func TestLoadOptionsFromDatabaseReadsModelSquareSwitchesBackAsTrueOrFalse(t *testing.T) {
	const key = operation_setting.ModelSquareShowEndpointTypeFilterOptionKey
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.Create(&Option{Key: key, Value: "T"}).Error)
	previousPolicy := CurrentRequestPolicy()
	common.OptionMapRWMutex.Lock()
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	common.OptionMapRWMutex.Unlock()
	previousConfig := config.GlobalConfig.ExportAllConfigs()
	t.Cleanup(func() {
		requestPolicySnapshot.Store(previousPolicy)
		common.OptionMapRWMutex.Lock()
		common.OptionMap = originalMap
		common.OptionMapRWMutex.Unlock()
		operation_setting.LoadModelSquareOption(key, previousConfig[key])
	})

	require.NoError(t, LoadOptionsFromDatabase())
	assert.Equal(t, "true", common.OptionMap[key])
	assert.True(t, operation_setting.GetModelSquareDisplay().FilterSections.EndpointTypes)
}

func TestValidateOptionValueBonusSettings(t *testing.T) {
	invalid := map[string][]string{
		"checkin_setting.paid_threshold_quota":    {"", "-1", "1.5", fmt.Sprint(int64(common.MaxWalletQuota) + 1)},
		"InviteRechargeThresholdQuota":            {"-1", "abc"},
		"checkin_setting.paid_multiplier":         {"", "0.5", "100.5", "NaN", "Inf", "two", "1.125", "1.001"},
		"checkin_setting.free_expire_days":        {"-1", "3651", "1.5"},
		"checkin_setting.paid_expire_days":        {"3651"},
		"InviteRewardExpireDays":                  {"-1", "x"},
		"checkin_setting.expire_only_when_unused": {"yes", "1", ""},
		"InviteRewardExpireOnlyWhenUnused":        {"TRUE"},
		"InviteAbuseBanEnabled":                   {"yes", "1", ""},
		"InviteAbuseBanThreshold":                 {"", "0", "100001", "1.5", "five"},
		"InviteAbuseBanMinRedeemQuota":            {"", "-1", "1.5", fmt.Sprint(int64(common.MaxWalletQuota) + 1)},
		"InviteAbuseBanExemptPaidInviter":         {"yes", "1", "", "TRUE"},
		"InviteCommissionPercent":                 {"", "-1", "100.01", "NaN", "Inf", "five", "5.125"},
		"InviteCommissionCapQuota":                {"", "-1", "1.5", fmt.Sprint(int64(common.MaxWalletQuota) + 1)},
		"InviteCommissionCapScope":                {"", "Recharge", "user"},
		"InviteCommissionSince":                   {"", "-1", "1.5", "2026-12-25", "253402300800"},
	}
	for key, values := range invalid {
		for _, value := range values {
			assert.Error(t, validateOptionValue(key, value), "%s=%q", key, value)
		}
	}
	valid := map[string][]string{
		"checkin_setting.paid_threshold_quota":    {"0", "1000000", fmt.Sprint(int64(common.MaxWalletQuota))},
		"InviteRechargeThresholdQuota":            {"0", "500000"},
		"checkin_setting.paid_multiplier":         {"1", "1.5", "1.25", "1.15", "100"},
		"checkin_setting.free_expire_days":        {"0", "30", "3650"},
		"InviteRewardExpireDays":                  {"0", "3650"},
		"checkin_setting.expire_only_when_unused": {"true", "false"},
		"InviteRewardExpireOnlyWhenUnused":        {"true", "false"},
		"InviteAbuseBanEnabled":                   {"true", "false"},
		"InviteAbuseBanThreshold":                 {"1", "5", "100000"},
		"InviteAbuseBanMinRedeemQuota":            {"0", "500000", fmt.Sprint(int64(common.MaxWalletQuota))},
		"InviteAbuseBanExemptPaidInviter":         {"true", "false"},
		"InviteCommissionPercent":                 {"0", "5", "7.25", "0.07", "100"},
		"InviteCommissionCapQuota":                {"0", "500000", fmt.Sprint(int64(common.MaxWalletQuota))},
		"InviteCommissionCapScope":                {"recharge", "invitee", "inviter"},
		"InviteCommissionSince":                   {"0", "1798195280", "253402300799"},
	}
	for key, values := range valid {
		for _, value := range values {
			assert.NoError(t, validateOptionValue(key, value), "%s=%q", key, value)
		}
	}
	assert.EqualError(t, validateOptionValue("InviteAbuseBanThreshold", "0"), "Invite count threshold must be an integer between 1 and 100000")
	assert.EqualError(t, validateOptionValue("InviteAbuseBanMinRedeemQuota", "-1"), "Minimum redeemed quota must be a non-negative integer")
	assert.EqualError(t, validateOptionValue("InviteAbuseBanExemptPaidInviter", "yes"), "Value must be true or false")
}

// The invite reward options are plain options and the check-in fields are
// read through the config manager, so a saved value takes effect at once.
func TestBonusOptionsApplyWhenSaved(t *testing.T) {
	threshold, days, sliding := common.InviteRechargeThresholdQuota, common.InviteRewardExpireDays, common.InviteRewardExpireOnlyWhenUnused
	abuseEnabled, abuseThreshold, abuseMinRedeem := common.InviteAbuseBanEnabled, common.InviteAbuseBanThreshold, common.InviteAbuseBanMinRedeemQuota
	abuseExemptPaid := common.InviteAbuseBanExemptPaidInviter
	commission := operation_setting.GetInviteCommissionSettings()
	checkin := *operation_setting.GetCheckinSetting()
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = originalMap
		common.InviteRechargeThresholdQuota, common.InviteRewardExpireDays, common.InviteRewardExpireOnlyWhenUnused = threshold, days, sliding
		common.InviteAbuseBanEnabled, common.InviteAbuseBanThreshold, common.InviteAbuseBanMinRedeemQuota = abuseEnabled, abuseThreshold, abuseMinRedeem
		common.InviteAbuseBanExemptPaidInviter = abuseExemptPaid
		operation_setting.SetInviteCommissionSettings(commission)
		*operation_setting.GetCheckinSetting() = checkin
	})

	for key, value := range map[string]string{
		"InviteRechargeThresholdQuota":            "500000",
		"InviteRewardExpireDays":                  "7",
		"InviteRewardExpireOnlyWhenUnused":        "true",
		"checkin_setting.paid_multiplier":         "1.5",
		"checkin_setting.paid_threshold_quota":    "0",
		"checkin_setting.paid_expire_days":        "14",
		"checkin_setting.expire_only_when_unused": "true",
		"InviteAbuseBanEnabled":                   "true",
		"InviteAbuseBanThreshold":                 "8",
		"InviteAbuseBanMinRedeemQuota":            "250000",
		"InviteAbuseBanExemptPaidInviter":         "false",
		"InviteCommissionPercent":                 "7.25",
		"InviteCommissionCapQuota":                "750000",
		"InviteCommissionCapScope":                "inviter",
		"InviteCommissionSince":                   "1798195280",
	} {
		require.NoError(t, updateOptionMap(key, value))
	}

	assert.Equal(t, 500000, common.InviteRechargeThresholdQuota)
	assert.Equal(t, 7, common.InviteRewardExpireDays)
	assert.True(t, common.InviteRewardExpireOnlyWhenUnused)
	assert.True(t, common.InviteAbuseBanEnabled)
	assert.Equal(t, InviteAbuseSettings{Threshold: 8, MinRedeemQuota: 250000, ExemptPaidInviter: false}, CurrentInviteAbuseSettings())
	wantCommission := operation_setting.InviteCommissionSettings{RateBp: 725, CapQuota: 750_000, CapScope: operation_setting.InviteCommissionCapPerInviter, Since: 1798195280}
	assert.Equal(t, wantCommission, operation_setting.GetInviteCommissionSettings())
	assert.Equal(t, 7.25, operation_setting.GetInviteCommissionSettings().Percent())
	require.NoError(t, updateOptionMap("InviteCommissionPercent", "500"))
	assert.Equal(t, wantCommission, operation_setting.GetInviteCommissionSettings(), "a hand-edited value out of range is ignored")
	setting := operation_setting.GetCheckinSetting()
	assert.Equal(t, 1.5, setting.PaidMultiplier)
	assert.Zero(t, setting.PaidThresholdQuota)
	assert.Equal(t, 14, operation_setting.CheckinExpireDays(true))
	assert.True(t, setting.ExpireOnlyWhenUnused)
	assert.True(t, operation_setting.IsPaidCheckinUser(1), "a threshold of 0 means any recharge")
	assert.False(t, operation_setting.IsPaidCheckinUser(0))
	exported := config.GlobalConfig.ExportAllConfigs()
	assert.Equal(t, "1.5", exported["checkin_setting.paid_multiplier"])
	assert.Equal(t, "true", exported["checkin_setting.expire_only_when_unused"])
}

// The registration anti-abuse options are plain options: they are validated
// before they are saved and take effect as soon as they are applied.
func TestRegisterProtectionOptionsValidateAndApply(t *testing.T) {
	assert.False(t, common.RegisterIPRateLimitEnabled, "the per-network limit stays off until an administrator turns it on")
	invalid := map[string][]string{
		"RegisterIPRateLimitNum":     {"", "0", "-1", "1001", "1.5", "five"},
		"RegisterIPRateLimitMinutes": {"", "0", "1441", "15m"},
		"RegisterIPRateLimitEnabled": {"", "yes"},
		"RegisterCaptchaEnabled":     {"1"},
		"EmailQQNumericOnlyEnabled":  {"TRUE"},
	}
	for key, values := range invalid {
		for _, value := range values {
			assert.Error(t, validateOptionValue(key, value), "%s=%q", key, value)
		}
	}
	assert.EqualError(t, validateOptionValue("RegisterIPRateLimitNum", "0"), "Registration rate limit count must be an integer between 1 and 1000")
	assert.EqualError(t, validateOptionValue("RegisterIPRateLimitMinutes", "1441"), "Registration rate limit window must be an integer between 1 and 1440 minutes")
	valid := map[string][]string{
		"RegisterIPRateLimitNum":     {"1", "5", "1000"},
		"RegisterIPRateLimitMinutes": {"1", "15", "1440"},
		"RegisterIPRateLimitEnabled": {"true", "false"},
		"RegisterCaptchaEnabled":     {"true", "false"},
		"EmailQQNumericOnlyEnabled":  {"true", "false"},
	}
	for key, values := range valid {
		for _, value := range values {
			assert.NoError(t, validateOptionValue(key, value), "%s=%q", key, value)
		}
	}

	captcha, qq, limitEnabled := common.RegisterCaptchaEnabled, common.EmailQQNumericOnlyEnabled, common.RegisterIPRateLimitEnabled
	limitNum, limitMinutes := common.RegisterIPRateLimitNum, common.RegisterIPRateLimitMinutes
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = originalMap
		common.RegisterCaptchaEnabled, common.EmailQQNumericOnlyEnabled, common.RegisterIPRateLimitEnabled = captcha, qq, limitEnabled
		common.RegisterIPRateLimitNum, common.RegisterIPRateLimitMinutes = limitNum, limitMinutes
	})
	for key, value := range map[string]string{
		"RegisterCaptchaEnabled":     "false",
		"EmailQQNumericOnlyEnabled":  "false",
		"RegisterIPRateLimitEnabled": "true",
		"RegisterIPRateLimitNum":     "8",
		"RegisterIPRateLimitMinutes": "30",
	} {
		require.NoError(t, updateOptionMap(key, value))
	}
	assert.False(t, common.RegisterCaptchaEnabled)
	assert.False(t, common.EmailQQNumericOnlyEnabled)
	assert.True(t, common.RegisterIPRateLimitEnabled)
	assert.Equal(t, 8, common.RegisterIPRateLimitNum)
	assert.Equal(t, 30, common.RegisterIPRateLimitMinutes)
	assert.Equal(t, "30", common.OptionMap["RegisterIPRateLimitMinutes"])
}

// The password reset and login protections are on by default, validated
// before they are saved and applied at once.
func TestPasswordResetAndLoginProtectionOptionsValidateAndApply(t *testing.T) {
	assert.True(t, common.PasswordResetCaptchaEnabled)
	assert.True(t, common.PasswordResetEmailLimitEnabled)
	assert.Equal(t, 120, common.PasswordResetEmailCooldownSeconds)
	assert.Equal(t, 5, common.PasswordResetEmailDailyMax)
	assert.Equal(t, 30, common.PasswordResetLinkValidMinutes)
	assert.True(t, common.LoginCaptchaEnabled)
	assert.True(t, common.LoginLockoutEnabled)
	assert.Equal(t, 10, common.LoginLockoutMaxFailures)
	assert.Equal(t, 15, common.LoginLockoutMinutes)

	const (
		boolMessage     = "Value must be true or false"
		cooldownMessage = "Password reset email cooldown must be an integer between 30 and 3600 seconds"
		dailyMessage    = "Password reset email limit must be an integer between 1 and 100 per day"
		validityMessage = "Password reset link validity must be an integer between 5 and 120 minutes"
		failureMessage  = "Login lockout failure count must be an integer between 3 and 100"
		minutesMessage  = "Login lockout duration must be an integer between 1 and 1440 minutes"
	)
	invalid := []struct{ key, value, message string }{
		{"PasswordResetCaptchaEnabled", "yes", boolMessage},
		{"PasswordResetEmailLimitEnabled", "", boolMessage},
		{"LoginCaptchaEnabled", "1", boolMessage},
		{"LoginLockoutEnabled", "TRUE", boolMessage},
		{"PasswordResetEmailCooldownSeconds", "29", cooldownMessage},
		{"PasswordResetEmailCooldownSeconds", "3601", cooldownMessage},
		{"PasswordResetEmailCooldownSeconds", "1.5", cooldownMessage},
		{"PasswordResetEmailDailyMax", "0", dailyMessage},
		{"PasswordResetEmailDailyMax", "101", dailyMessage},
		{"PasswordResetEmailDailyMax", "", dailyMessage},
		{"PasswordResetLinkValidMinutes", "4", validityMessage},
		{"PasswordResetLinkValidMinutes", "121", validityMessage},
		{"PasswordResetLinkValidMinutes", "1.5", validityMessage},
		{"LoginLockoutMaxFailures", "2", failureMessage},
		{"LoginLockoutMaxFailures", "101", failureMessage},
		{"LoginLockoutMaxFailures", "ten", failureMessage},
		{"LoginLockoutMinutes", "0", minutesMessage},
		{"LoginLockoutMinutes", "1441", minutesMessage},
		{"LoginLockoutMinutes", "15m", minutesMessage},
	}
	for _, tc := range invalid {
		assert.EqualError(t, validateOptionValue(tc.key, tc.value), tc.message, "%s=%q", tc.key, tc.value)
	}
	for key, values := range map[string][]string{
		"PasswordResetCaptchaEnabled":       {"true", "false"},
		"PasswordResetEmailLimitEnabled":    {"true", "false"},
		"LoginCaptchaEnabled":               {"true", "false"},
		"LoginLockoutEnabled":               {"true", "false"},
		"PasswordResetEmailCooldownSeconds": {"30", "120", "3600"},
		"PasswordResetEmailDailyMax":        {"1", "5", "100"},
		"PasswordResetLinkValidMinutes":     {"5", "30", "120"},
		"LoginLockoutMaxFailures":           {"3", "10", "100"},
		"LoginLockoutMinutes":               {"1", "15", "1440"},
	} {
		for _, value := range values {
			assert.NoError(t, validateOptionValue(key, value), "%s=%q", key, value)
		}
	}

	previous := []any{common.PasswordResetCaptchaEnabled, common.PasswordResetEmailLimitEnabled, common.PasswordResetEmailCooldownSeconds,
		common.PasswordResetEmailDailyMax, common.LoginCaptchaEnabled, common.LoginLockoutEnabled, common.LoginLockoutMaxFailures, common.LoginLockoutMinutes,
		common.PasswordResetLinkValidMinutes}
	originalMap := common.OptionMap
	common.OptionMap = map[string]string{}
	t.Cleanup(func() {
		common.OptionMap = originalMap
		common.PasswordResetCaptchaEnabled, common.PasswordResetEmailLimitEnabled = previous[0].(bool), previous[1].(bool)
		common.PasswordResetEmailCooldownSeconds, common.PasswordResetEmailDailyMax = previous[2].(int), previous[3].(int)
		common.LoginCaptchaEnabled, common.LoginLockoutEnabled = previous[4].(bool), previous[5].(bool)
		common.LoginLockoutMaxFailures, common.LoginLockoutMinutes = previous[6].(int), previous[7].(int)
		common.PasswordResetLinkValidMinutes = previous[8].(int)
	})
	saved := map[string]string{
		"PasswordResetCaptchaEnabled":       "false",
		"PasswordResetEmailLimitEnabled":    "false",
		"PasswordResetEmailCooldownSeconds": "300",
		"PasswordResetEmailDailyMax":        "3",
		"PasswordResetLinkValidMinutes":     "60",
		"LoginCaptchaEnabled":               "false",
		"LoginLockoutEnabled":               "false",
		"LoginLockoutMaxFailures":           "20",
		"LoginLockoutMinutes":               "60",
	}
	for key, value := range saved {
		require.NoError(t, updateOptionMap(key, value))
	}
	assert.False(t, common.PasswordResetCaptchaEnabled)
	assert.False(t, common.PasswordResetEmailLimitEnabled)
	assert.Equal(t, 300, common.PasswordResetEmailCooldownSeconds)
	assert.Equal(t, 3, common.PasswordResetEmailDailyMax)
	assert.Equal(t, 60, common.PasswordResetLinkValidMinutes)
	assert.False(t, common.LoginCaptchaEnabled)
	assert.False(t, common.LoginLockoutEnabled)
	assert.Equal(t, 20, common.LoginLockoutMaxFailures)
	assert.Equal(t, 60, common.LoginLockoutMinutes)
	for key, value := range saved {
		assert.Equal(t, value, common.OptionMap[key], key)
	}
}

func TestValidateOptionValueRejectsSystemTaskRetentionBelowOneDay(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "1.5", "invalid"} {
		t.Run(value, func(t *testing.T) {
			assert.Error(t, validateOptionValue("system_task_setting.retention_days", value))
		})
	}
	require.NoError(t, validateOptionValue("system_task_setting.retention_days", "1"))
	require.NoError(t, validateOptionValue("system_task_setting.retention_days", "30"))
}
